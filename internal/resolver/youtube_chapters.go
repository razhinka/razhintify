package resolver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"razhintify/internal/domain"
)

// YouTubeChapter represents a single timestamped track inside a full-album YouTube video.
type YouTubeChapter struct {
	TrackNumber int     `json:"track_number"`
	Title       string  `json:"title"`
	StartSec    float64 `json:"start_sec"`
	EndSec      float64 `json:"end_sec"`
	DurationSec int     `json:"duration_sec"`
}

// YouTubeAlbumInfo holds parsed metadata and chapters for a full-album YouTube video.
type YouTubeAlbumInfo struct {
	URL          string           `json:"url"`
	Title        string           `json:"title"`
	Uploader     string           `json:"uploader"`
	DurationSec  int              `json:"duration_sec"`
	ThumbnailURL string           `json:"thumbnail_url,omitempty"`
	Chapters     []YouTubeChapter `json:"chapters"`
}

var timestampLineRe = regexp.MustCompile(`(?m)^\s*(?:\d+[\.\)]\s*)?[\[\(]?((?:\d{1,2}:)?\d{1,2}:\d{2})[\]\)]?\s*(?:[-–—|:]\s*)?(.+?)\s*$`)

// InspectYouTubeAlbum fetches metadata and chapters (or description timestamps) from a YouTube video URL.
func InspectYouTubeAlbum(ctx context.Context, rawURL string) (YouTubeAlbumInfo, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return YouTubeAlbumInfo{}, fmt.Errorf("url is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(inspectCtx, "yt-dlp", "--dump-single-json", "--no-playlist", "--no-warnings", "--skip-download", rawURL)
	out, err := cmd.Output()
	if err != nil {
		return YouTubeAlbumInfo{}, fmt.Errorf("yt-dlp inspect failed: %w", err)
	}

	var meta struct {
		Title       string  `json:"title"`
		Uploader    string  `json:"uploader"`
		Channel     string  `json:"channel"`
		Duration    float64 `json:"duration"`
		Thumbnail   string  `json:"thumbnail"`
		Description string  `json:"description"`
		Chapters    []struct {
			Title     string  `json:"title"`
			StartTime float64 `json:"start_time"`
			EndTime   float64 `json:"end_time"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &meta); err != nil {
		return YouTubeAlbumInfo{}, fmt.Errorf("parse yt-dlp metadata: %w", err)
	}

	uploader := strings.TrimSpace(meta.Uploader)
	if uploader == "" {
		uploader = strings.TrimSpace(meta.Channel)
	}
	totalDur := int(meta.Duration + 0.5)

	var chapters []YouTubeChapter
	if len(meta.Chapters) > 0 {
		chapters = make([]YouTubeChapter, 0, len(meta.Chapters))
		for i, ch := range meta.Chapters {
			title := strings.TrimSpace(ch.Title)
			if title == "" {
				title = fmt.Sprintf("Track %d", i+1)
			}
			end := ch.EndTime
			if end <= ch.StartTime && i+1 < len(meta.Chapters) {
				end = meta.Chapters[i+1].StartTime
			}
			if end <= ch.StartTime && meta.Duration > ch.StartTime {
				end = meta.Duration
			}
			dur := int(end - ch.StartTime + 0.5)
			if dur < 0 {
				dur = 0
			}
			chapters = append(chapters, YouTubeChapter{
				TrackNumber: i + 1,
				Title:       title,
				StartSec:    ch.StartTime,
				EndSec:      end,
				DurationSec: dur,
			})
		}
	} else {
		chapters = ParseChaptersFromDescription(meta.Description, totalDur)
	}

	return YouTubeAlbumInfo{
		URL:          rawURL,
		Title:        strings.TrimSpace(meta.Title),
		Uploader:     uploader,
		DurationSec:  totalDur,
		ThumbnailURL: strings.TrimSpace(meta.Thumbnail),
		Chapters:     chapters,
	}, nil
}

// ParseChaptersFromDescription extracts timestamped tracklists from a video description.
func ParseChaptersFromDescription(desc string, totalDurationSec int) []YouTubeChapter {
	matches := timestampLineRe.FindAllStringSubmatch(desc, -1)
	if len(matches) == 0 {
		return nil
	}

	type rawCh struct {
		start float64
		title string
	}
	parsed := make([]rawCh, 0, len(matches))
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		sec, ok := parseTimestampSec(m[1])
		if !ok {
			continue
		}
		title := strings.TrimSpace(m[2])
		title = strings.TrimLeft(title, "-–—|: ")
		if title == "" {
			continue
		}
		if len(parsed) > 0 && sec < parsed[len(parsed)-1].start {
			continue
		}
		parsed = append(parsed, rawCh{start: sec, title: title})
	}
	if len(parsed) == 0 {
		return nil
	}

	out := make([]YouTubeChapter, 0, len(parsed))
	for i, item := range parsed {
		end := 0.0
		if i+1 < len(parsed) {
			end = parsed[i+1].start
		} else if totalDurationSec > int(item.start) {
			end = float64(totalDurationSec)
		}
		dur := 0
		if end > item.start {
			dur = int(end - item.start + 0.5)
		}
		out = append(out, YouTubeChapter{
			TrackNumber: i + 1,
			Title:       item.title,
			StartSec:    item.start,
			EndSec:      end,
			DurationSec: dur,
		})
	}
	return out
}

func parseTimestampSec(raw string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	total := 0
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return 0, false
		}
		total = total*60 + n
	}
	return float64(total), true
}

// DownloadAndSplitYouTubeAlbum downloads a single YouTube audio stream into tempDir and
// splits it into per-chapter files in outDir using ffmpeg stream copy.
func DownloadAndSplitYouTubeAlbum(ctx context.Context, rawURL, tempDir, outDir string, chapters []YouTubeChapter) ([]string, domain.FileExt, error) {
	if len(chapters) == 0 {
		return nil, "", fmt.Errorf("at least one chapter is required")
	}
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, "", err
	}

	dlTmpl := filepath.Join(tempDir, "album_src.%(ext)s")
	dlCmd := exec.CommandContext(ctx, "yt-dlp", "--no-playlist", "--no-warnings", "-f", "bestaudio/best", "-o", dlTmpl, rawURL)
	if out, err := dlCmd.CombinedOutput(); err != nil {
		return nil, "", fmt.Errorf("yt-dlp download failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	matches, err := filepath.Glob(filepath.Join(tempDir, "album_src.*"))
	if err != nil || len(matches) == 0 {
		return nil, "", fmt.Errorf("downloaded audio file not found in %s", tempDir)
	}
	srcPath := matches[0]
	defer func() { _ = os.Remove(srcPath) }()

	srcExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(srcPath), "."))
	outExt := domain.NormalizeExt(srcExt)
	if srcExt == "webm" {
		outExt = domain.ExtOPUS
	}
	if outExt == "" {
		outExt = domain.ExtM4A
	}

	splitPaths := make([]string, len(chapters))
	for i, ch := range chapters {
		dstPath := filepath.Join(outDir, fmt.Sprintf("track_%03d.%s", i+1, outExt))
		args := []string{"-y", "-v", "error", "-ss", fmt.Sprintf("%.3f", ch.StartSec)}
		if ch.EndSec > ch.StartSec {
			args = append(args, "-to", fmt.Sprintf("%.3f", ch.EndSec))
		}
		args = append(args, "-i", srcPath, "-vn", "-c:a", "copy", "-avoid_negative_ts", "make_zero", dstPath)

		ffCmd := exec.CommandContext(ctx, "ffmpeg", args...)
		if out, ffErr := ffCmd.CombinedOutput(); ffErr != nil {
			return nil, "", fmt.Errorf("ffmpeg split track %d (%s): %w (%s)", i+1, ch.Title, ffErr, strings.TrimSpace(string(out)))
		}
		splitPaths[i] = dstPath
	}

	return splitPaths, outExt, nil
}
