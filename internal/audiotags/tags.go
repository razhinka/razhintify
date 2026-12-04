package audiotags

import (
	"os"
	"strings"

	"github.com/dhowden/tag"
)

// Tags holds normalized metadata and optional cover artwork extracted from an audio file.
type Tags struct {
	Title       string
	Artist      string
	AlbumArtist string
	Album       string
	Genre       string
	Year        int
	TrackNumber int
	Picture     []byte
}

// IsValidImageHeader reports whether b begins with a supported image magic header
// (JPEG, PNG, WebP, or GIF).
func IsValidImageHeader(b []byte) bool {
	if len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		return true // JPEG
	}
	if len(b) >= 4 && b[0] == 0x89 && b[1] == 0x50 && b[2] == 0x4E && b[3] == 0x47 {
		return true // PNG
	}
	if len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		return true // WebP
	}
	if len(b) >= 4 && string(b[0:4]) == "GIF8" {
		return true // GIF
	}
	return false
}

// ExtractFile reads embedded audio tags and cover artwork from path.
// If the file has no tags or uses an unsupported/untagged format, it returns
// a zero Tags struct and a nil error so callers do not fail imports.
func ExtractFile(path string) (Tags, error) {
	f, err := os.Open(path)
	if err != nil {
		return Tags{}, err
	}
	defer f.Close()

	m, err := tag.ReadFrom(f)
	if err != nil {
		// Treat missing tags, non-tagged formats (e.g. WAV/Opus), and unrecognized
		// payloads as untagged so audio imports never fail on metadata parsing.
		return Tags{}, nil
	}

	tr, _ := m.Track()
	if tr < 0 {
		tr = 0
	}
	yr := m.Year()
	if yr < 0 {
		yr = 0
	}

	out := Tags{
		Title:       strings.TrimSpace(m.Title()),
		Artist:      strings.TrimSpace(m.Artist()),
		AlbumArtist: strings.TrimSpace(m.AlbumArtist()),
		Album:       strings.TrimSpace(m.Album()),
		Genre:       strings.TrimSpace(m.Genre()),
		Year:        yr,
		TrackNumber: tr,
	}

	if pic := m.Picture(); pic != nil && IsValidImageHeader(pic.Data) {
		out.Picture = make([]byte, len(pic.Data))
		copy(out.Picture, pic.Data)
	}

	return out, nil
}
