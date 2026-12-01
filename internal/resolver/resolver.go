package resolver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"razhintify/internal/domain"
)

// SearchProvider searches a single external music source for audio candidates.
type SearchProvider interface {
	Search(ctx context.Context, query string) ([]domain.AudioCandidate, error)
}

// Aggregator queries multiple SearchProvider sources concurrently and fetches original audio files.
type Aggregator struct {
	Providers  []SearchProvider
	HTTPClient *http.Client
	BinYTDLP   string
	Timeout    time.Duration
}

var _ domain.MediaResolver = (*Aggregator)(nil)

// NewAggregator constructs a MediaResolver aggregator from search provider implementations.
func NewAggregator(providers ...SearchProvider) *Aggregator {
	return &Aggregator{
		Providers:  providers,
		HTTPClient: &http.Client{Timeout: 60 * time.Second},
		BinYTDLP:   "yt-dlp",
		Timeout:    25 * time.Second,
	}
}

// Search fans out the query to all providers concurrently; errors from individual providers do not fail the batch.
func (a *Aggregator) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" || len(a.Providers) == 0 {
		return nil, nil
	}

	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	searchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type result struct {
		items []domain.AudioCandidate
	}

	ch := make(chan result, len(a.Providers))
	var wg sync.WaitGroup

	for _, prov := range a.Providers {
		if prov == nil {
			continue
		}
		wg.Add(1)
		go func(p SearchProvider) {
			defer wg.Done()
			items, err := p.Search(searchCtx, q)
			if err != nil {
				return
			}
			ch <- result{items: items}
		}(prov)
	}

	wg.Wait()
	close(ch)

	seen := make(map[string]struct{})
	var merged []domain.AudioCandidate

	for res := range ch {
		for _, c := range res.items {
			if isImageURL(c.DownloadURL) || isImageURL(c.WebpageURL) {
				c.DownloadURL = ""
			}
			key := strings.ToLower(strings.TrimSpace(c.Artist)) + "::" +
				strings.ToLower(strings.TrimSpace(c.Title)) + "::" +
				string(c.Provider)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, c)
		}
	}

	return merged, nil
}

// FetchOriginal downloads the candidate audio in its original container format without re-encoding.
func (a *Aggregator) FetchOriginal(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
	if strings.TrimSpace(destDir) == "" {
		return "", "", errors.New("resolver: destDir is empty")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", "", fmt.Errorf("resolver: mkdir destDir: %w", err)
	}

	dlURL := strings.TrimSpace(cand.DownloadURL)
	if dlURL == "" || isImageURL(dlURL) {
		dlURL = strings.TrimSpace(cand.WebpageURL)
	}
	if dlURL == "" || isImageURL(dlURL) {
		return "", "", errors.New("resolver: missing valid audio source URL")
	}

	if cand.Provider == domain.SourceHitmos || hasDirectAudioExt(dlURL) {
		return a.downloadDirect(ctx, dlURL, destDir)
	}

	return a.downloadViaYTDLP(ctx, dlURL, destDir)
}

func (a *Aggregator) downloadDirect(ctx context.Context, rawURL, destDir string) (string, domain.FileExt, error) {
	client := a.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "*/*")
	if strings.Contains(strings.ToLower(rawURL), "hitmo") {
		req.Header.Set("Referer", "https://rus.hitmotop.com/")
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("resolver: direct download: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("resolver: direct download status %d", resp.StatusCode)
	}

	ext := detectExtFromURLOrHeader(rawURL, resp.Header.Get("Content-Type"))
	if ext == "" {
		ext = domain.ExtMP3
	}

	tmpPath := filepath.Join(destDir, fmt.Sprintf("ingest_%d.%s", time.Now().UnixNano(), ext))
	f, err := os.Create(tmpPath)
	if err != nil {
		return "", "", err
	}

	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, 250*1024*1024))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", closeErr
	}
	if n == 0 {
		_ = os.Remove(tmpPath)
		return "", "", errors.New("resolver: downloaded empty audio file")
	}

	return tmpPath, ext, nil
}

func (a *Aggregator) downloadViaYTDLP(ctx context.Context, targetURL, destDir string) (string, domain.FileExt, error) {
	bin := a.BinYTDLP
	if bin == "" {
		bin = "yt-dlp"
	}

	stageDir, err := os.MkdirTemp(destDir, "ytdl_*")
	if err != nil {
		return "", "", fmt.Errorf("resolver: create temp stage: %w", err)
	}
	defer func() {
		entries, _ := os.ReadDir(stageDir)
		for _, e := range entries {
			src := filepath.Join(stageDir, e.Name())
			dst := filepath.Join(destDir, e.Name())
			_ = os.Rename(src, dst)
		}
		_ = os.RemoveAll(stageDir)
	}()

	outTemplate := filepath.Join(stageDir, "track_%(id)s.%(ext)s")
	args := []string{
		"-f", "bestaudio/best",
		"--no-playlist",
		"--ignore-errors",
		"--no-warnings",
		"--js-runtimes", "deno,node",
		"-o", outTemplate,
	}

	if fileExists("cookies.txt") {
		args = append(args, "--cookies", "cookies.txt")
	} else if envCookies := strings.TrimSpace(os.Getenv("YTDLP_COOKIES")); envCookies != "" && fileExists(envCookies) {
		args = append(args, "--cookies", envCookies)
	}

	args = append(args, targetURL)

	cmd := exec.CommandContext(ctx, bin, args...)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", "", fmt.Errorf("resolver: yt-dlp fetch failed: %s", msg)
	}

	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return "", "", err
	}

	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".part") || strings.HasSuffix(e.Name(), ".ytdl") {
			continue
		}
		ext := domain.NormalizeExt(filepath.Ext(e.Name()))
		if ext == "" {
			ext = domain.ExtM4A
		}
		src := filepath.Join(stageDir, e.Name())
		finalPath := filepath.Join(destDir, fmt.Sprintf("ingest_%d.%s", time.Now().UnixNano(), ext))
		if err := os.Rename(src, finalPath); err != nil {
			return "", "", err
		}
		return finalPath, ext, nil
	}

	return "", "", errors.New("resolver: yt-dlp produced no audio file")
}

// InspectURL extracts metadata (title, artist, album, duration, thumbnail) for a direct media URL via yt-dlp.
func (a *Aggregator) InspectURL(ctx context.Context, rawURL string) (domain.AudioCandidate, error) {
	targetURL := strings.TrimSpace(rawURL)
	if targetURL == "" {
		return domain.AudioCandidate{}, errors.New("resolver: url is required")
	}

	bin := a.BinYTDLP
	if bin == "" {
		bin = "yt-dlp"
	}

	inspectCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	args := []string{
		"--no-playlist",
		"--dump-single-json",
		"--no-warnings",
		"--js-runtimes", "deno,node",
	}
	if fileExists("cookies.txt") {
		args = append(args, "--cookies", "cookies.txt")
	} else if envCookies := strings.TrimSpace(os.Getenv("YTDLP_COOKIES")); envCookies != "" && fileExists(envCookies) {
		args = append(args, "--cookies", envCookies)
	}
	args = append(args, targetURL)

	cmd := exec.CommandContext(inspectCtx, bin, args...)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return domain.AudioCandidate{}, fmt.Errorf("resolver: yt-dlp inspect failed: %s", msg)
	}

	var e ytdlpEntry
	if err := json.Unmarshal(bytes.TrimSpace(stdoutBuf.Bytes()), &e); err != nil {
		return domain.AudioCandidate{}, fmt.Errorf("resolver: parse yt-dlp metadata: %w", err)
	}

	sourceType := domain.SourceYouTube
	lowerURL := strings.ToLower(targetURL)
	if strings.Contains(lowerURL, "soundcloud.com") {
		sourceType = domain.SourceSoundCloud
	}

	cand, ok := parseYTDLPEntry(e, sourceType)
	if !ok {
		return domain.AudioCandidate{}, errors.New("resolver: yt-dlp returned empty title")
	}
	if cand.WebpageURL == "" {
		cand.WebpageURL = targetURL
	}
	return cand, nil
}
