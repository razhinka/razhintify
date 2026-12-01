package resolver

import (
	"slices"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"razhintify/internal/domain"
)

const defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// ── Deezer Provider ──────────────────────────────────────────────────────────

type DeezerProvider struct {
	Client *http.Client
}

func NewDeezerProvider(client *http.Client) *DeezerProvider {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &DeezerProvider{Client: client}
}

type deezerSearchResponse struct {
	Data []struct {
		Title    string `json:"title"`
		Link     string `json:"link"`
		Duration int    `json:"duration"`
		Artist   struct {
			Name string `json:"name"`
		} `json:"artist"`
		Album struct {
			Title    string `json:"title"`
			CoverBig string `json:"cover_big"`
			CoverMed string `json:"cover_medium"`
			Cover    string `json:"cover"`
		} `json:"album"`
	} `json:"data"`
}

func (p *DeezerProvider) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	u := fmt.Sprintf("https://api.deezer.com/search?q=%s&limit=15", url.QueryEscape(q))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deezer search: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("deezer search status %d", resp.StatusCode)
	}

	var parsed deezerSearchResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("deezer decode: %w", err)
	}

	out := make([]domain.AudioCandidate, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		title := strings.TrimSpace(item.Title)
		artist := strings.TrimSpace(item.Artist.Name)
		if title == "" || artist == "" {
			continue
		}
		thumb := firstNonEmpty(item.Album.CoverBig, item.Album.CoverMed, item.Album.Cover)
		out = append(out, domain.AudioCandidate{
			Provider:     domain.SourceDeezer,
			Title:        title,
			Artist:       artist,
			Album:        strings.TrimSpace(item.Album.Title),
			DurationSec:  item.Duration,
			WebpageURL:   item.Link,
			ThumbnailURL: thumb,
		})
	}
	return out, nil
}

// ── Hitmos Provider ──────────────────────────────────────────────────────────

type HitmosProvider struct {
	BaseURL string
	Client  *http.Client
}

func NewHitmosProvider(baseURL string, client *http.Client) *HitmosProvider {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://rus.hitmotop.com"
	}
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	return &HitmosProvider{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Client:  client,
	}
}

var (
	reHitmosTrackBlock = regexp.MustCompile(`(?s)<li[^>]*class="[^"]*tracks__item[^"]*"[^>]*>(.*?)</li>`)
	reHitmosAudioLink  = regexp.MustCompile(`href="([^"]+\.mp3[^"]*)"`)
	reHitmosTitle      = regexp.MustCompile(`(?s)class="[^"]*track__title[^"]*"[^>]*>(.*?)<`)
	reHitmosArtist     = regexp.MustCompile(`(?s)class="[^"]*track__desc[^"]*"[^>]*>(.*?)<`)
	reHitmosCoverBG    = regexp.MustCompile(`background-image:\s*url\(['"]?([^'")]+)['"]?\)`)
	reHitmosDuration   = regexp.MustCompile(`\b(\d{1,2}):(\d{2})\b`)
	reHTMLTags         = regexp.MustCompile(`<[^>]+>`)
)

func (p *HitmosProvider) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	u := fmt.Sprintf("%s/search?q=%s", p.BaseURL, url.QueryEscape(q))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "ru-RU,ru;q=0.9,en-US;q=0.8,en;q=0.7")
	req.Header.Set("Referer", p.BaseURL+"/")

	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hitmos search: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hitmos status %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("hitmos read: %w", err)
	}

	blocks := reHitmosTrackBlock.FindAllStringSubmatch(string(bodyBytes), 25)
	out := make([]domain.AudioCandidate, 0, len(blocks))

	for _, b := range blocks {
		block := b[1]
		dlMatch := reHitmosAudioLink.FindStringSubmatch(block)
		if len(dlMatch) < 2 {
			continue
		}
		dlURL := p.resolveURL(dlMatch[1])
		if !isHTTPURL(dlURL) || isImageURL(dlURL) {
			continue
		}

		title := cleanHTMLText(reHitmosTitle.FindStringSubmatch(block))
		artist := cleanHTMLText(reHitmosArtist.FindStringSubmatch(block))
		if title == "" {
			continue
		}
		if artist == "" {
			artist = "Unknown"
		}

		var thumb string
		if covMatch := reHitmosCoverBG.FindStringSubmatch(block); len(covMatch) >= 2 {
			c := p.resolveURL(covMatch[1])
			if isHTTPURL(c) {
				thumb = c
			}
		}

		var durSec int
		if durMatch := reHitmosDuration.FindStringSubmatch(block); len(durMatch) == 3 {
			var m, s int
			fmt.Sscanf(durMatch[1], "%d", &m)
			fmt.Sscanf(durMatch[2], "%d", &s)
			durSec = m*60 + s
		}

		out = append(out, domain.AudioCandidate{
			Provider:     domain.SourceHitmos,
			Title:        title,
			Artist:       artist,
			DurationSec:  durSec,
			WebpageURL:   u,
			DownloadURL:  dlURL,
			ThumbnailURL: thumb,
		})
	}

	return out, nil
}

func (p *HitmosProvider) resolveURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	if strings.HasPrefix(raw, "/") {
		return p.BaseURL + raw
	}
	return raw
}

func cleanHTMLText(match []string) string {
	if len(match) < 2 {
		return ""
	}
	txt := reHTMLTags.ReplaceAllString(match[1], "")
	return strings.TrimSpace(txt)
}

// ── yt-dlp Provider (YouTube & SoundCloud) ───────────────────────────────────

type YTDLPProvider struct {
	SourceType domain.SourceType
	Prefix     string
	BinPath    string
	CookiesVal string
	Limit      int
}

func NewYouTubeProvider() *YTDLPProvider {
	return &YTDLPProvider{
		SourceType: domain.SourceYouTube,
		Prefix:     "ytsearch10:",
		BinPath:    "yt-dlp",
		Limit:      10,
	}
}

func NewSoundCloudProvider() *YTDLPProvider {
	return &YTDLPProvider{
		SourceType: domain.SourceSoundCloud,
		Prefix:     "scsearch10:",
		BinPath:    "yt-dlp",
		Limit:      10,
	}
}

type ytdlpEntry struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Uploader   string `json:"uploader"`
	Artist     string `json:"artist"`
	Track      string `json:"track"`
	Album      string `json:"album"`
	Duration   any    `json:"duration"`
	WebpageURL string `json:"webpage_url"`
	URL        string `json:"url"`
	Thumbnail  string `json:"thumbnail"`
	Thumbnails []struct {
		URL string `json:"url"`
	} `json:"thumbnails"`
}

func (p *YTDLPProvider) baseArgs() []string {
	args := []string{
		"--no-playlist",
		"--ignore-errors",
		"--no-warnings",
		"--js-runtimes", "deno,node",
	}
	cookieFile := p.resolveCookiesFile()
	if cookieFile != "" {
		args = append(args, "--cookies", cookieFile)
	}
	return args
}

func (p *YTDLPProvider) resolveCookiesFile() string {
	if p.CookiesVal != "" {
		if fileExists(p.CookiesVal) {
			return p.CookiesVal
		}
	}
	if envPath := strings.TrimSpace(os.Getenv("YTDLP_COOKIES")); envPath != "" && fileExists(envPath) {
		return envPath
	}
	if fileExists("cookies.txt") {
		return "cookies.txt"
	}
	return ""
}

func (p *YTDLPProvider) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	searchCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	args := append(p.baseArgs(), "--flat-playlist", "--dump-json", p.Prefix+q)
	cmd := exec.CommandContext(searchCtx, p.BinPath, args...)

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()

	var candidates []domain.AudioCandidate
	scanner := bufio.NewScanner(&stdoutBuf)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var e ytdlpEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}

		cand, ok := parseYTDLPEntry(e, p.SourceType)
		if !ok {
			continue
		}
		candidates = append(candidates, cand)

		if p.Limit > 0 && len(candidates) >= p.Limit {
			break
		}
	}

	// Partial success is valid when yt-dlp skips DRM/restricted items but returns valid entries.
	if len(candidates) > 0 {
		return candidates, nil
	}
	if runErr != nil {
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg == "" {
			errMsg = runErr.Error()
		}
		return nil, fmt.Errorf("yt-dlp (%s) search failed: %s", p.SourceType, errMsg)
	}
	return nil, nil
}

func parseYTDLPEntry(e ytdlpEntry, sourceType domain.SourceType) (domain.AudioCandidate, bool) {
	rawTitle := firstNonEmpty(e.Track, e.Title)
	artist, title := splitArtistTitle(firstNonEmpty(e.Artist, e.Uploader), rawTitle)
	if title == "" {
		return domain.AudioCandidate{}, false
	}

	pageURL := e.WebpageURL
	if pageURL == "" && isHTTPURL(e.URL) && !isImageURL(e.URL) {
		pageURL = e.URL
	}
	if pageURL == "" && sourceType == domain.SourceYouTube && e.ID != "" {
		pageURL = "https://www.youtube.com/watch?v=" + e.ID
	}

	thumb := e.Thumbnail
	if thumb == "" && len(e.Thumbnails) > 0 {
		for _, v := range slices.Backward(e.Thumbnails) {
			if isHTTPURL(v.URL) {
				thumb = v.URL
				break
			}
		}
	}

	return domain.AudioCandidate{
		Provider:     sourceType,
		Title:        title,
		Artist:       artist,
		Album:        strings.TrimSpace(e.Album),
		DurationSec:  parseDurationSec(e.Duration),
		WebpageURL:   pageURL,
		DownloadURL:  pageURL,
		ThumbnailURL: thumb,
	}, true
}
