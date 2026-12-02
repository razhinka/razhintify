package audiotags

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestIsALACAndConvertALACToFLAC(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	tmp := t.TempDir()
	m4aPath := filepath.Join(tmp, "sample.m4a")
	flacPath := filepath.Join(tmp, "sample.flac")

	cmd := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.3", "-c:a", "alac", m4aPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate alac sample: %v (%s)", err, string(out))
	}

	ctx := context.Background()
	if !IsALAC(ctx, m4aPath) {
		t.Fatalf("expected IsALAC=true for %s", m4aPath)
	}

	if err := ConvertALACToFLAC(ctx, m4aPath, flacPath); err != nil {
		t.Fatalf("ConvertALACToFLAC: %v", err)
	}
	if IsALAC(ctx, flacPath) {
		t.Fatalf("expected IsALAC=false for converted flac %s", flacPath)
	}

	data, err := os.ReadFile(flacPath)
	if err != nil {
		t.Fatalf("read converted flac: %v", err)
	}
	if len(data) < 4 || !bytes.Equal(data[:4], []byte("fLaC")) {
		t.Fatalf("expected fLaC header, got %q", data[:min(4, len(data))])
	}
}
