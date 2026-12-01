package audiotags

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const ffprobeTimeout = 3 * time.Second

// ProbeDurationSec returns the rounded duration of the audio file at path in seconds.
// It uses fast native Go parsers for FLAC and WAV, and falls back to ffprobe for other
// formats. Returns 0 if the duration cannot be determined or ffprobe is unavailable.
func ProbeDurationSec(ctx context.Context, path string) int {
	if path == "" {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return 0
	}

	if f, err := os.Open(path); err == nil {
		var magic [12]byte
		n, readErr := io.ReadFull(f, magic[:])
		if readErr == nil || readErr == io.ErrUnexpectedEOF {
			if n >= 4 && string(magic[:4]) == "fLaC" {
				if sec, ok := probeFLACDuration(f); ok {
					_ = f.Close()
					return sec
				}
			} else if n == 12 && string(magic[:4]) == "RIFF" && string(magic[8:12]) == "WAVE" {
				if sec, ok := probeWAVDuration(f); ok {
					_ = f.Close()
					return sec
				}
			}
		}
		_ = f.Close()
	}

	return probeFFprobeDuration(ctx, path)
}

func probeFLACDuration(r io.ReadSeeker) (int, bool) {
	if _, err := r.Seek(4, io.SeekStart); err != nil {
		return 0, false
	}

	var blockHdr [4]byte
	if _, err := io.ReadFull(r, blockHdr[:]); err != nil {
		return 0, false
	}

	blockType := blockHdr[0] & 0x7F
	if blockType != 0 { // 0 = STREAMINFO
		return 0, false
	}

	blockLen := int(blockHdr[1])<<16 | int(blockHdr[2])<<8 | int(blockHdr[3])
	if blockLen < 18 {
		return 0, false
	}

	var streamInfo [18]byte
	if _, err := io.ReadFull(r, streamInfo[:]); err != nil {
		return 0, false
	}

	v := binary.BigEndian.Uint64(streamInfo[10:18])
	sampleRate := v >> 44
	totalSamples := v & 0xFFFFFFFFF
	if sampleRate == 0 || totalSamples == 0 {
		return 0, false
	}

	sec := int(math.Round(float64(totalSamples) / float64(sampleRate)))
	if sec <= 0 {
		return 0, false
	}
	return sec, true
}

func probeWAVDuration(r io.ReadSeeker) (int, bool) {
	if _, err := r.Seek(12, io.SeekStart); err != nil {
		return 0, false
	}

	var byteRate uint32
	var dataSize uint32
	var hasData bool

	const maxChunks = 1024
	for i := 0; i < maxChunks; i++ {
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			break
		}

		chunkID := string(hdr[:4])
		chunkSize := binary.LittleEndian.Uint32(hdr[4:8])

		switch chunkID {
		case "fmt ":
			if chunkSize >= 12 {
				var fmtBuf [12]byte
				if _, err := io.ReadFull(r, fmtBuf[:]); err != nil {
					return 0, false
				}
				byteRate = binary.LittleEndian.Uint32(fmtBuf[8:12])
				if rem := int64(chunkSize) - 12; rem > 0 {
					if _, err := r.Seek(rem, io.SeekCurrent); err != nil {
						return 0, false
					}
				}
			} else if chunkSize > 0 {
				if _, err := r.Seek(int64(chunkSize), io.SeekCurrent); err != nil {
					return 0, false
				}
			}
		case "data":
			dataSize = chunkSize
			hasData = true
			if byteRate > 0 {
				goto done
			}
			if chunkSize > 0 {
				if _, err := r.Seek(int64(chunkSize), io.SeekCurrent); err != nil {
					break
				}
			}
		default:
			if chunkSize > 0 {
				if _, err := r.Seek(int64(chunkSize), io.SeekCurrent); err != nil {
					return 0, false
				}
			}
		}

		if chunkSize%2 == 1 {
			if _, err := r.Seek(1, io.SeekCurrent); err != nil {
				break
			}
		}
	}

done:
	if byteRate == 0 || !hasData || dataSize == 0 {
		return 0, false
	}

	sec := int(math.Round(float64(dataSize) / float64(byteRate)))
	if sec <= 0 {
		return 0, false
	}
	return sec, true
}

func probeFFprobeDuration(ctx context.Context, path string) int {
	probeCtx, cancel := context.WithTimeout(ctx, ffprobeTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		probeCtx,
		"ffprobe",
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}

	sec, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return 0
	}
	return int(math.Round(sec))
}
