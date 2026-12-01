package audiotags

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildMinimalFLAC(sampleRate uint32, totalSamples uint64) []byte {
	var buf bytes.Buffer
	buf.WriteString("fLaC")
	// Metadata block header: last-block=1 (0x80), type=0 (STREAMINFO), length=34
	buf.Write([]byte{0x80, 0x00, 0x00, 34})

	var streamInfo [34]byte
	// Pack 20-bit sampleRate | 3-bit (channels-1=1) | 5-bit (bps-1=15) | 36-bit totalSamples
	packed := (uint64(sampleRate) << 44) | (uint64(1) << 41) | (uint64(15) << 36) | (totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(streamInfo[10:18], packed)
	buf.Write(streamInfo[:])
	return buf.Bytes()
}

func buildMinimalWAV(byteRate, dataSize uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")

	// fmt  chunk (16 bytes)
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))        // PCM
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))        // channels
	_ = binary.Write(&buf, binary.LittleEndian, uint32(44100))    // sampleRate
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)         // byteRate
	_ = binary.Write(&buf, binary.LittleEndian, uint16(4))        // blockAlign
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))       // bitsPerSample

	// data chunk header (we don't need actual audio payload bytes for header-only probing,
	// though we write the chunk header with dataSize)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	return buf.Bytes()
}

func TestProbeDurationSec_FLAC(t *testing.T) {
	dir := t.TempDir()
	// 44100 Hz, 195.6s -> 8,625,960 samples -> rounds to 196
	flacPath := filepath.Join(dir, "track.flac")
	data := buildMinimalFLAC(44100, 8625960)
	if err := os.WriteFile(flacPath, data, 0o600); err != nil {
		t.Fatalf("write flac: %v", err)
	}

	got := ProbeDurationSec(context.Background(), flacPath)
	if got != 196 {
		t.Fatalf("ProbeDurationSec(flac) = %d, want 196", got)
	}
}

func TestProbeDurationSec_WAV(t *testing.T) {
	dir := t.TempDir()
	// byteRate = 176400 (44100 * 2 * 2), 123.4s -> 21,767,760 bytes -> rounds to 123
	wavPath := filepath.Join(dir, "track.wav")
	data := buildMinimalWAV(176400, 21767760)
	if err := os.WriteFile(wavPath, data, 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}

	got := ProbeDurationSec(context.Background(), wavPath)
	if got != 123 {
		t.Fatalf("ProbeDurationSec(wav) = %d, want 123", got)
	}
}

func TestProbeDurationSec_InvalidOrMissing(t *testing.T) {
	dir := t.TempDir()
	badPath := filepath.Join(dir, "garbage.bin")
	if err := os.WriteFile(badPath, []byte("not-audio"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}

	if got := ProbeDurationSec(context.Background(), badPath); got != 0 {
		t.Fatalf("ProbeDurationSec(garbage) = %d, want 0", got)
	}
	if got := ProbeDurationSec(context.Background(), filepath.Join(dir, "missing.flac")); got != 0 {
		t.Fatalf("ProbeDurationSec(missing) = %d, want 0", got)
	}
	if got := ProbeDurationSec(context.Background(), ""); got != 0 {
		t.Fatalf("ProbeDurationSec(empty) = %d, want 0", got)
	}
}
