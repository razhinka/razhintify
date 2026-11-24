package resolver

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"razhintify/internal/domain"
)

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func isImageURL(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	if u, err := url.Parse(s); err == nil {
		s = u.Path
	}
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".svg"} {
		if strings.HasSuffix(s, ext) {
			return true
		}
	}
	return strings.Contains(strings.ToLower(raw), "i.ytimg.com/")
}

func hasDirectAudioExt(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	p := strings.ToLower(raw)
	if err == nil && u.Path != "" {
		p = strings.ToLower(u.Path)
	}
	for _, ext := range []string{".mp3", ".flac", ".m4a", ".opus", ".ogg", ".wav"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return false
}

func detectExtFromURLOrHeader(rawURL, contentType string) domain.FileExt {
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Path != "" {
		if ext := domain.NormalizeExt(filepath.Ext(u.Path)); ext != "" && !isImageURL(u.Path) {
			return ext
		}
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch ct {
	case "audio/flac":
		return domain.ExtFLAC
	case "audio/mpeg", "audio/mp3":
		return domain.ExtMP3
	case "audio/mp4", "audio/aac", "audio/m4a":
		return domain.ExtM4A
	case "audio/opus":
		return domain.ExtOPUS
	case "audio/ogg":
		return domain.ExtOGG
	case "audio/wav", "audio/x-wav":
		return domain.ExtWAV
	default:
		return ""
	}
}

func splitArtistTitle(fallbackArtist, rawTitle string) (artist, title string) {
	rawTitle = strings.TrimSpace(rawTitle)
	fallbackArtist = strings.TrimSpace(fallbackArtist)
	if fallbackArtist == "" {
		fallbackArtist = "Unknown"
	}

	for _, sep := range []string{" - ", " – ", " — "} {
		if parts := strings.SplitN(rawTitle, sep, 2); len(parts) == 2 {
			a := strings.TrimSpace(parts[0])
			t := strings.TrimSpace(parts[1])
			if a != "" && t != "" {
				return a, t
			}
		}
	}
	return fallbackArtist, rawTitle
}

func parseDurationSec(val any) int {
	switch v := val.(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}
