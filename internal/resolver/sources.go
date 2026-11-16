package resolver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"razhintify/internal/domain"
)

var (
	_ domain.AudioSourceProvider = (*YTDLPSourceProvider)(nil)
	_ domain.AudioSourceProvider = (*HitmosSourceProvider)(nil)

	dateRegexYMD = regexp.MustCompile(`/(20\d{2})[/-]?([01]\d)[/-]?([0-3]\d)`)
	dateRegexYM  = regexp.MustCompile(`/(20\d{2})[/-]?([01]\d)`)
	dateRegexY   = regexp.MustCompile(`/(20\d{2})`)

	liTrackRegex   = regexp.MustCompile(`(?is)<li[^>]*class="[^"]*tracks?__item[^"]*"[^>]*>(.*?)</li>`)
	divTrackRegex  = regexp.MustCompile(`(?is)<div[^>]*class="[^"]*tracks?__item[^"]*"[^>]*>(.*?)</div>`)
	titleRegex     = regexp.MustCompile(`(?is)<(?:div|a|span)[^>]*class="[^"]*track__title[^"]*"[^>]*>(.*?)</(?:div|a|span)>`)
	artistRegex    = regexp.MustCompile(`(?is)<(?:div|a|span)[^>]*class="[^"]*track__(?:desc|artist)[^"]*"[^>]*>(.*?)</(?:div|a|span)>`)
	durationRegex  = regexp.MustCompile(`(?is)<(?:div|span)[^>]*class="[^"]*track__(?:fulltime|time)[^"]*"[^>]*>(.*?)</(?:div|span)>`)
	downloadRegex  = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*track__download-btn[^"]*"[^>]*href="([^"]+)"`)
	genericMP3Link = regexp.MustCompile(`(?is)<a[^>]*href="([^"]+\.mp3[^"]*)"`)
	dataTitleRegex = regexp.MustCompile(`(?is)data-title="([^"]+)"`)
	dataArtistRegex = regexp.MustCompile(`(?is)data-artist="([^"]+)"`)
	dataDurationRegex = regexp.MustCompile(`(?is)data-duration="([^"]+)"`)
	dataURLRegex = regexp.MustCompile(`(?is)data-url="([^"]+)"`)
	stripTagsRegex = regexp.MustCompile(`<[^>]+>`)
)

// CommandRunner defines the signature for running external CLI commands like yt-dlp.
type CommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func defaultCommandRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

// ============================================================================
// YTDLPSourceProvider (YouTube & SoundCloud via yt-dlp)
// ============================================================================

// YTDLPSourceProvider implements domain.AudioSourceProvider via yt-dlp.
type YTDLPSourceProvider struct {
	providerType domain.SourceProviderType
	binPath      string
	runner       CommandRunner
	searchCount  int
}

// NewYTDLPSourceProvider creates a new YTDLPSourceProvider.
func NewYTDLPSourceProvider(providerType domain.SourceProviderType) *YTDLPSourceProvider {
	if providerType == "" {
		providerType = domain.ProviderYouTube
	}
	return &YTDLPSourceProvider{
		providerType: providerType,
		binPath:      "yt-dlp",
		runner:       defaultCommandRunner,
		searchCount:  5,
	}
}

// NewYouTubeSourceProvider creates a provider configured for YouTube search.
func NewYouTubeSourceProvider() *YTDLPSourceProvider {
	return NewYTDLPSourceProvider(domain.ProviderYouTube)
}

// NewSoundCloudSourceProvider creates a provider configured for SoundCloud search.
func NewSoundCloudSourceProvider() *YTDLPSourceProvider {
	return NewYTDLPSourceProvider(domain.ProviderSoundCloud)
}

// WithCommandRunner configures a custom CommandRunner (useful for unit tests).
func (y *YTDLPSourceProvider) WithCommandRunner(runner CommandRunner) *YTDLPSourceProvider {
	y.runner = runner
	return y
}

// WithBinaryPath sets the path to the yt-dlp binary.
func (y *YTDLPSourceProvider) WithBinaryPath(binPath string) *YTDLPSourceProvider {
	if binPath != "" {
		y.binPath = binPath
	}
	return y
}

// WithSearchCount sets the number of candidates to request.
func (y *YTDLPSourceProvider) WithSearchCount(count int) *YTDLPSourceProvider {
	if count > 0 {
		y.searchCount = count
	}
	return y
}

// Name returns the provider type identifier.
func (y *YTDLPSourceProvider) Name() domain.SourceProviderType {
	return y.providerType
}

type ytdlpItem struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Uploader   string  `json:"uploader"`
	Channel    string  `json:"channel"`
	Artist     string  `json:"artist"`
	Track      string  `json:"track"`
	Duration   float64 `json:"duration"`
	UploadDate string  `json:"upload_date"` // YYYYMMDD
	WebpageURL string  `json:"webpage_url"`
	URL        string  `json:"url"`
}

// SearchAudioCandidates executes yt-dlp --dump-json to discover audio candidates.
func (y *YTDLPSourceProvider) SearchAudioCandidates(ctx context.Context, meta domain.CatalogMetadata) ([]domain.AudioCandidate, error) {
	searchPrefix := "ytsearch"
	if y.providerType == domain.ProviderSoundCloud {
		searchPrefix = "scsearch"
	}
	query := fmt.Sprintf("%s%d:%s - %s", searchPrefix, y.searchCount, meta.Artist, meta.Title)

	args := []string{
		"--dump-json",
		"--no-playlist",
		"--default-search", searchPrefix,
		query,
	}

	out, err := y.runner(ctx, y.binPath, args...)
	if err != nil {
		return nil, fmt.Errorf("yt-dlp search error (%w): %s", err, string(out))
	}

	var candidates []domain.AudioCandidate
	scanner := bufio.NewScanner(bytes.NewReader(out))
	// yt-dlp JSON lines can occasionally be large
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}

		var item ytdlpItem
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			continue
		}

		var uploadedAt *time.Time
		if len(item.UploadDate) == 8 {
			if t, err := time.Parse("20060102", item.UploadDate); err == nil {
				utc := t.UTC()
				uploadedAt = &utc
			}
		}

		artist := item.Artist
		if artist == "" {
			if item.Uploader != "" {
				artist = item.Uploader
			} else if item.Channel != "" {
				artist = item.Channel
			} else {
				artist = meta.Artist
			}
		}

		title := item.Title
		if title == "" {
			title = item.Track
		}
		if title == "" {
			title = meta.Title
		}

		targetURL := item.WebpageURL
		if targetURL == "" {
			targetURL = item.URL
		}

		cand := domain.AudioCandidate{
			Provider:             y.providerType,
			Title:                title,
			Artist:               artist,
			DownloadURL:          targetURL,
			WebpageURL:           item.WebpageURL,
			DurationSec:          int(math.Round(item.Duration)),
			UploadedAt:           uploadedAt,
			HasExplicitMarker:    HasUncensoredMarker(title),
			HasUncensoredKeyword: HasUncensoredMarker(title),
			HasCensoredKeyword:   HasCensoredMarker(title),
		}
		candidates = append(candidates, cand)
	}

	return candidates, nil
}

// DownloadAudio downloads audio using yt-dlp -x into destPath.
func (y *YTDLPSourceProvider) DownloadAudio(ctx context.Context, candidate domain.AudioCandidate, destPath string) error {
	targetURL := candidate.DownloadURL
	if targetURL == "" {
		targetURL = candidate.WebpageURL
	}
	if targetURL == "" {
		return fmt.Errorf("ytdlp: missing download URL for candidate %q", candidate.Title)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return fmt.Errorf("ytdlp: failed to create dest dir: %w", err)
	}

	args := []string{
		"-x",
		"--no-playlist",
		"-o", destPath,
		targetURL,
	}

	out, err := y.runner(ctx, y.binPath, args...)
	if err != nil {
		return fmt.Errorf("yt-dlp download error (%w): %s", err, string(out))
	}

	// Verify if destPath exists; yt-dlp might have written to destPath.<ext>
	if fi, err := os.Stat(destPath); err == nil && fi.Size() > 0 {
		return nil
	}

	matches, _ := filepath.Glob(destPath + ".*")
	for _, match := range matches {
		if fi, err := os.Stat(match); err == nil && fi.Size() > 0 {
			if err := os.Rename(match, destPath); err == nil {
				return nil
			}
		}
	}

	return fmt.Errorf("ytdlp: downloaded file not found at %s or matching extensions", destPath)
}

// ============================================================================
// HitmosSourceProvider (hitmotop.com / rus.hitmotop.com)
// ============================================================================

// HitmosSourceProvider implements domain.AudioSourceProvider for Hitmos/Hitmotop MP3 repositories.
type HitmosSourceProvider struct {
	baseURL    string
	httpClient *http.Client
}

// NewHitmosSourceProvider creates a new HitmosSourceProvider.
func NewHitmosSourceProvider(baseURL string, client *http.Client) *HitmosSourceProvider {
	if baseURL == "" {
		baseURL = "https://rus.hitmotop.com"
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &HitmosSourceProvider{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: client,
	}
}

// Name returns domain.ProviderHitmos.
func (h *HitmosSourceProvider) Name() domain.SourceProviderType {
	return domain.ProviderHitmos
}

// ExtractDateFromPath attempts to extract upload/dump dates from MP3 paths like:
// /get/tracks/2024/05/12/track.mp3 or /audio/2023-11-20/... or /2022/...
func ExtractDateFromPath(rawURL string) *time.Time {
	// 1. Full YMD (e.g. 2024/05/12, 2024-05-12, 20240512)
	if m := dateRegexYMD.FindStringSubmatch(rawURL); len(m) == 4 {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		if year >= 2000 && month >= 1 && month <= 12 && day >= 1 && day <= 31 {
			t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
			return &t
		}
	}

	// 2. Year and Month (e.g. 2024/05, 2024-05)
	if m := dateRegexYM.FindStringSubmatch(rawURL); len(m) == 3 {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		if year >= 2000 && month >= 1 && month <= 12 {
			t := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
			return &t
		}
	}

	// 3. Year only (e.g. /2024/)
	if m := dateRegexY.FindStringSubmatch(rawURL); len(m) == 2 {
		year, _ := strconv.Atoi(m[1])
		if year >= 2000 && year <= 2099 {
			t := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
			return &t
		}
	}

	return nil
}

// parseDurationString converts "MM:SS" or raw seconds string to int seconds.
func parseDurationString(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if strings.Contains(raw, ":") {
		parts := strings.Split(raw, ":")
		if len(parts) == 2 {
			m, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
			s, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
			return m*60 + s
		}
		if len(parts) == 3 {
			h, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
			m, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
			s, _ := strconv.Atoi(strings.TrimSpace(parts[2]))
			return h*3600 + m*60 + s
		}
	}
	sec, _ := strconv.Atoi(raw)
	return sec
}

func cleanHTMLText(s string) string {
	s = stripTagsRegex.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

// SearchAudioCandidates searches Hitmos for matching tracks.
func (h *HitmosSourceProvider) SearchAudioCandidates(ctx context.Context, meta domain.CatalogMetadata) ([]domain.AudioCandidate, error) {
	searchQuery := fmt.Sprintf("%s %s", meta.Artist, meta.Title)
	searchURL := fmt.Sprintf("%s/search?q=%s", h.baseURL, url.QueryEscape(searchQuery))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return nil, fmt.Errorf("hitmos request creation failed: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hitmos search request error: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("hitmos search returned status %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 5*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("hitmos reading response body error: %w", err)
	}

	htmlContent := string(bodyBytes)
	return h.parseHitmosHTML(htmlContent, searchURL, meta), nil
}

func (h *HitmosSourceProvider) parseHitmosHTML(content, searchURL string, meta domain.CatalogMetadata) []domain.AudioCandidate {
	var candidates []domain.AudioCandidate

	itemMatches := liTrackRegex.FindAllStringSubmatch(content, -1)
	if len(itemMatches) == 0 {
		itemMatches = divTrackRegex.FindAllStringSubmatch(content, -1)
	}
	if len(itemMatches) == 0 {
		// Fallback: search for any download links with data attributes
		links := downloadRegex.FindAllStringSubmatch(content, -1)
		for _, linkMatch := range links {
			if len(linkMatch) >= 2 {
				downloadURL := h.resolveURL(linkMatch[1])
				uploadedAt := ExtractDateFromPath(downloadURL)
				cand := domain.AudioCandidate{
					Provider:             domain.ProviderHitmos,
					Title:                meta.Title,
					Artist:               meta.Artist,
					DownloadURL:          downloadURL,
					WebpageURL:           searchURL,
					DurationSec:          meta.DurationSec,
					UploadedAt:           uploadedAt,
					HasExplicitMarker:    HasUncensoredMarker(meta.Title),
					HasUncensoredKeyword: HasUncensoredMarker(meta.Title),
					HasCensoredKeyword:   HasCensoredMarker(meta.Title),
				}
				candidates = append(candidates, cand)
			}
		}
		return candidates
	}

	for _, match := range itemMatches {
		itemHTML := match[0]
		innerHTML := match[1]

		// Title
		var title string
		if tm := titleRegex.FindStringSubmatch(innerHTML); len(tm) >= 2 {
			title = cleanHTMLText(tm[1])
		} else if dm := dataTitleRegex.FindStringSubmatch(itemHTML); len(dm) >= 2 {
			title = cleanHTMLText(dm[1])
		}
		if title == "" {
			title = meta.Title
		}

		// Artist
		var artist string
		if am := artistRegex.FindStringSubmatch(innerHTML); len(am) >= 2 {
			artist = cleanHTMLText(am[1])
		} else if dm := dataArtistRegex.FindStringSubmatch(itemHTML); len(dm) >= 2 {
			artist = cleanHTMLText(dm[1])
		}
		if artist == "" {
			artist = meta.Artist
		}

		// Duration
		var durationSec int
		if dm := durationRegex.FindStringSubmatch(innerHTML); len(dm) >= 2 {
			durationSec = parseDurationString(cleanHTMLText(dm[1]))
		} else if dm := dataDurationRegex.FindStringSubmatch(itemHTML); len(dm) >= 2 {
			durationSec = parseDurationString(dm[1])
		}

		// Download link
		var downloadPath string
		if dm := downloadRegex.FindStringSubmatch(itemHTML); len(dm) >= 2 {
			downloadPath = dm[1]
		} else if dm := dataURLRegex.FindStringSubmatch(itemHTML); len(dm) >= 2 {
			downloadPath = dm[1]
		} else if gm := genericMP3Link.FindStringSubmatch(itemHTML); len(gm) >= 2 {
			downloadPath = gm[1]
		}

		if downloadPath == "" {
			continue
		}

		downloadURL := h.resolveURL(downloadPath)
		uploadedAt := ExtractDateFromPath(downloadURL)

		hasUncensored := HasUncensoredMarker(title)
		hasCensored := HasCensoredMarker(title)

		cand := domain.AudioCandidate{
			Provider:             domain.ProviderHitmos,
			Title:                title,
			Artist:               artist,
			DownloadURL:          downloadURL,
			WebpageURL:           searchURL,
			DurationSec:          durationSec,
			UploadedAt:           uploadedAt,
			HasExplicitMarker:    hasUncensored,
			HasUncensoredKeyword: hasUncensored,
			HasCensoredKeyword:   hasCensored,
		}
		candidates = append(candidates, cand)
	}

	return candidates
}

func (h *HitmosSourceProvider) resolveURL(ref string) string {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return ref
	}
	if strings.HasPrefix(ref, "//") {
		return "https:" + ref
	}
	return h.baseURL + "/" + strings.TrimLeft(ref, "/")
}

// DownloadAudio streams the candidate MP3 file to destPath.
func (h *HitmosSourceProvider) DownloadAudio(ctx context.Context, candidate domain.AudioCandidate, destPath string) error {
	if candidate.DownloadURL == "" {
		return fmt.Errorf("hitmos: candidate download URL is empty for %q", candidate.Title)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return fmt.Errorf("hitmos: failed to create dest dir: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, candidate.DownloadURL, nil)
	if err != nil {
		return fmt.Errorf("hitmos: failed to create download request: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "*/*")

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("hitmos: download request error: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hitmos: download returned status %d", resp.StatusCode)
	}

	outFile, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("hitmos: failed to create output file %s: %w", destPath, err)
	}
	defer outFile.Close()

	if _, err := io.Copy(outFile, resp.Body); err != nil {
		return fmt.Errorf("hitmos: failed to stream audio content: %w", err)
	}

	return nil
}
