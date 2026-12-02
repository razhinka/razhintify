package audiotags

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const ffmpegTranscodeTimeout = 60 * time.Second

// IsALAC reports whether the audio file at path uses the Apple Lossless (alac) codec.
// Returns false if ffprobe is unavailable or the file cannot be probed.
func IsALAC(ctx context.Context, path string) bool {
	if path == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, ffprobeTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		probeCtx,
		"ffprobe",
		"-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "stream=codec_name",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "alac")
}

// ConvertALACToFLAC losslessly converts an ALAC audio file at srcPath to a FLAC file at dstPath.
// It writes to a temporary file first and atomically renames it to dstPath.
func ConvertALACToFLAC(ctx context.Context, srcPath, dstPath string) error {
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("audiotags: srcPath and dstPath are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	convCtx, cancel := context.WithTimeout(ctx, ffmpegTranscodeTimeout)
	defer cancel()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("audiotags: mkdir %s: %w", filepath.Dir(dstPath), err)
	}

	tmpPath := dstPath + ".tmp.flac"
	_ = os.Remove(tmpPath)

	cmd := exec.CommandContext(
		convCtx,
		"ffmpeg",
		"-y",
		"-v", "error",
		"-i", srcPath,
		"-map", "0:a:0",
		"-map_metadata", "0",
		"-c:a", "flac",
		tmpPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("audiotags: ffmpeg alac->flac: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("audiotags: rename flac output: %w", err)
	}
	return nil
}
