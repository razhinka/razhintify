package audiotags

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildID3v23Frame(id string, body []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(id)
	var sizeBuf [4]byte
	binary.BigEndian.PutUint32(sizeBuf[:], uint32(len(body)))
	buf.Write(sizeBuf[:])
	buf.Write([]byte{0x00, 0x00}) // flags
	buf.Write(body)
	return buf.Bytes()
}

func buildTextFrame(id, value string) []byte {
	body := make([]byte, 1+len(value))
	body[0] = 0x00 // ISO-8859-1
	copy(body[1:], value)
	return buildID3v23Frame(id, body)
}

func buildAPICFrame(mime string, imgData []byte) []byte {
	var body bytes.Buffer
	body.WriteByte(0x00) // ISO-8859-1
	body.WriteString(mime)
	body.WriteByte(0x00) // null-terminated MIME type
	body.WriteByte(0x03) // Cover (front)
	body.WriteByte(0x00) // empty description, null-terminated
	body.Write(imgData)
	return buildID3v23Frame("APIC", body.Bytes())
}

func encodeSynchsafe(n int) [4]byte {
	return [4]byte{
		byte((n >> 21) & 0x7F),
		byte((n >> 14) & 0x7F),
		byte((n >> 7) & 0x7F),
		byte(n & 0x7F),
	}
}

func buildTestID3v23MP3(title, artist, album, track string, coverMIME string, cover []byte) []byte {
	var frames bytes.Buffer
	if title != "" {
		frames.Write(buildTextFrame("TIT2", title))
	}
	if artist != "" {
		frames.Write(buildTextFrame("TPE1", artist))
	}
	if album != "" {
		frames.Write(buildTextFrame("TALB", album))
	}
	if track != "" {
		frames.Write(buildTextFrame("TRCK", track))
	}
	if len(cover) > 0 {
		frames.Write(buildAPICFrame(coverMIME, cover))
	}

	var out bytes.Buffer
	out.WriteString("ID3")
	out.Write([]byte{0x03, 0x00, 0x00}) // ID3v2.3.0, no flags
	sz := encodeSynchsafe(frames.Len())
	out.Write(sz[:])
	out.Write(frames.Bytes())
	// Append dummy MP3 frame sync bytes after tag payload.
	out.Write([]byte{0xFF, 0xFB, 0x90, 0x00})
	return out.Bytes()
}

func TestIsValidImageHeader(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, true},
		{"png", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, true},
		{"webp", []byte("RIFF\x12\x00\x00\x00WEBP"), true},
		{"gif87", []byte("GIF87a"), true},
		{"gif89", []byte("GIF89a"), true},
		{"html", []byte("<html>nope</html>"), false},
		{"short", []byte{0x89, 0x50}, false},
		{"empty", nil, false},
	}

	for _, tc := range cases {
		if got := IsValidImageHeader(tc.data); got != tc.want {
			t.Errorf("%s: IsValidImageHeader()=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExtractFile_ID3v23(t *testing.T) {
	pngCover := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R',
	}
	mp3Data := buildTestID3v23MP3(
		"  Neon Skyline  ",
		"  Synth Runner ",
		" Night Drive ",
		"4/12",
		"image/png",
		pngCover,
	)

	tmpPath := filepath.Join(t.TempDir(), "track.mp3")
	if err := os.WriteFile(tmpPath, mp3Data, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := ExtractFile(tmpPath)
	if err != nil {
		t.Fatalf("ExtractFile: %v", err)
	}
	if got.Title != "Neon Skyline" {
		t.Fatalf("Title=%q, want %q", got.Title, "Neon Skyline")
	}
	if got.Artist != "Synth Runner" {
		t.Fatalf("Artist=%q, want %q", got.Artist, "Synth Runner")
	}
	if got.Album != "Night Drive" {
		t.Fatalf("Album=%q, want %q", got.Album, "Night Drive")
	}
	if got.TrackNumber != 4 {
		t.Fatalf("TrackNumber=%d, want 4", got.TrackNumber)
	}
	if !bytes.Equal(got.Picture, pngCover) {
		t.Fatalf("Picture mismatch: got %x, want %x", got.Picture, pngCover)
	}
}

func TestExtractFile_InvalidPictureIgnored(t *testing.T) {
	mp3Data := buildTestID3v23MP3(
		"Track With Bad Art",
		"Artist",
		"Album",
		"1",
		"image/png",
		[]byte("not-a-valid-image-payload"),
	)

	tmpPath := filepath.Join(t.TempDir(), "bad_art.mp3")
	if err := os.WriteFile(tmpPath, mp3Data, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := ExtractFile(tmpPath)
	if err != nil {
		t.Fatalf("ExtractFile: %v", err)
	}
	if got.Title != "Track With Bad Art" {
		t.Fatalf("Title=%q, want %q", got.Title, "Track With Bad Art")
	}
	if len(got.Picture) != 0 {
		t.Fatalf("expected invalid picture to be ignored, got %d bytes", len(got.Picture))
	}
}

func TestExtractFile_NoTags(t *testing.T) {
	// Untaggged raw payload >= 128 bytes triggers tag.ErrNoTagsFound.
	raw := bytes.Repeat([]byte{0x00, 0xAA, 0x55, 0xFF}, 64)
	untaggedPath := filepath.Join(t.TempDir(), "untagged.wav")
	if err := os.WriteFile(untaggedPath, raw, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := ExtractFile(untaggedPath)
	if err != nil {
		t.Fatalf("ExtractFile(untagged): unexpected error %v", err)
	}
	if got.Title != "" || got.Artist != "" || got.Album != "" || got.Genre != "" || got.Year != 0 || got.TrackNumber != 0 || len(got.Picture) != 0 {
		t.Fatalf("expected zero Tags for untagged file, got %+v", got)
	}

	// Short mock payload (< 128 bytes) should also return zero Tags and nil error.
	shortPath := filepath.Join(t.TempDir(), "short.mp3")
	if err := os.WriteFile(shortPath, []byte("mock-mp3"), 0o644); err != nil {
		t.Fatalf("WriteFile short: %v", err)
	}
	gotShort, err := ExtractFile(shortPath)
	if err != nil {
		t.Fatalf("ExtractFile(short): unexpected error %v", err)
	}
	if gotShort.Title != "" || gotShort.Artist != "" || gotShort.Album != "" || gotShort.Genre != "" || gotShort.Year != 0 || gotShort.TrackNumber != 0 || len(gotShort.Picture) != 0 {
		t.Fatalf("expected zero Tags for short file, got %+v", gotShort)
	}
}

func TestExtractFile_GenreAndYear(t *testing.T) {
	var frames bytes.Buffer
	frames.Write(buildTextFrame("TIT2", "Midnight City"))
	frames.Write(buildTextFrame("TPE1", "M83"))
	frames.Write(buildTextFrame("TCON", "  Synthpop  "))
	frames.Write(buildTextFrame("TYER", "2011"))

	var mp3Data bytes.Buffer
	mp3Data.WriteString("ID3")
	mp3Data.Write([]byte{0x03, 0x00, 0x00})
	sz := encodeSynchsafe(frames.Len())
	mp3Data.Write(sz[:])
	mp3Data.Write(frames.Bytes())
	mp3Data.Write([]byte{0xFF, 0xFB, 0x90, 0x00})

	tmpPath := filepath.Join(t.TempDir(), "genre_year.mp3")
	if err := os.WriteFile(tmpPath, mp3Data.Bytes(), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := ExtractFile(tmpPath)
	if err != nil {
		t.Fatalf("ExtractFile: %v", err)
	}
	if got.Genre != "Synthpop" {
		t.Fatalf("Genre=%q, want %q", got.Genre, "Synthpop")
	}
	if got.Year != 2011 {
		t.Fatalf("Year=%d, want 2011", got.Year)
	}
}
