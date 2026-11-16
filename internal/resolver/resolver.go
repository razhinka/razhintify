package resolver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"razhintify/internal/domain"
)

var _ domain.UncensoredResolver = (*Resolver)(nil)

// TranscoderFunc defines the signature for converting raw audio into Ogg Opus.
type TranscoderFunc func(ctx context.Context, inputPath, outputPath string) error

// Resolver implements domain.UncensoredResolver by querying registered audio sources,
// scoring candidates with anti-censorship heuristics, and transcoding the best candidate to Opus.
type Resolver struct {
	providers  []domain.AudioSourceProvider
	ffmpegPath string
	transcoder TranscoderFunc
	threshold  float64
}

// NewResolver creates a new Resolver with the provided audio source providers.
func NewResolver(providers ...domain.AudioSourceProvider) *Resolver {
	r := &Resolver{
		providers:  providers,
		ffmpegPath: "ffmpeg",
		threshold:  0.50,
	}
	r.transcoder = r.defaultTranscode
	return r
}

// WithFFmpegPath configures the executable path for ffmpeg.
func (r *Resolver) WithFFmpegPath(path string) *Resolver {
	if path != "" {
		r.ffmpegPath = path
	}
	return r
}

// WithTranscoder configures a custom transcoder function (e.g. for mock unit testing).
func (r *Resolver) WithTranscoder(fn TranscoderFunc) *Resolver {
	if fn != nil {
		r.transcoder = fn
	}
	return r
}

// WithThreshold configures the minimum uncensored confidence threshold (default 0.50).
func (r *Resolver) WithThreshold(t float64) *Resolver {
	r.threshold = t
	return r
}

// defaultTranscode runs ffmpeg according to Section 2.2 of CONTRACTS.md:
// ffmpeg -nostdin -y -i input.ext -map 0:a:0 -c:a libopus -b:a 160k -vbr on -compression_level 10 output.opus
func (r *Resolver) defaultTranscode(ctx context.Context, inputPath, outputPath string) error {
	cmd := exec.CommandContext(ctx, r.ffmpegPath,
		"-nostdin",
		"-y",
		"-i", inputPath,
		"-map", "0:a:0",
		"-c:a", "libopus",
		"-b:a", "160k",
		"-vbr", "on",
		"-compression_level", "10",
		outputPath,
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg transcoding failed (%w): %s", err, string(out))
	}
	return nil
}

// ResolveAndTranscode discovers candidate audio files from all providers,
// selects the highest scoring candidate matching the uncensored criteria (score >= 0.50),
// downloads it, and transcodes it to <workDir>/<track_id>.opus.
func (r *Resolver) ResolveAndTranscode(ctx context.Context, meta domain.CatalogMetadata, workDir string) (string, domain.AudioCandidate, error) {
	if len(r.providers) == 0 {
		return "", domain.AudioCandidate{}, domain.ErrNoUncensoredSource
	}

	if err := os.MkdirAll(workDir, 0755); err != nil {
		return "", domain.AudioCandidate{}, fmt.Errorf("resolver: failed to create work directory: %w", err)
	}

	trackID := domain.GenerateTrackID(meta.Artist, meta.Title)
	opusFilePath := filepath.Join(workDir, fmt.Sprintf("%s.opus", trackID))
	rawFilePath := filepath.Join(workDir, fmt.Sprintf("%s_raw.tmp", trackID))

	var bestCandidate domain.AudioCandidate
	var bestProvider domain.AudioSourceProvider
	var highestScore = -1.0

	// Aggregate and score candidates across all registered providers
	for _, provider := range r.providers {
		candidates, err := provider.SearchAudioCandidates(ctx, meta)
		if err != nil {
			// Continue querying remaining providers if one encounters an error
			continue
		}

		for _, cand := range candidates {
			score := ScoreCandidate(meta, cand)
			cand.UncensoredConfidence = score

			if score > highestScore {
				highestScore = score
				bestCandidate = cand
				bestProvider = provider
			}
		}
	}

	// Verify threshold
	if highestScore < r.threshold || bestProvider == nil {
		return "", domain.AudioCandidate{}, domain.ErrNoUncensoredSource
	}

	bestCandidate.UncensoredConfidence = highestScore

	// Download the selected raw audio file
	if err := bestProvider.DownloadAudio(ctx, bestCandidate, rawFilePath); err != nil {
		return "", bestCandidate, fmt.Errorf("resolver: failed to download audio candidate %q: %w", bestCandidate.Title, err)
	}
	defer os.Remove(rawFilePath) // Clean up intermediate raw file

	// Transcode to Ogg Opus
	transcoder := r.transcoder
	if transcoder == nil {
		transcoder = r.defaultTranscode
	}

	if err := transcoder(ctx, rawFilePath, opusFilePath); err != nil {
		return "", bestCandidate, fmt.Errorf("resolver: transcoding error: %w", err)
	}

	// Verify that output file exists and is not empty
	fi, err := os.Stat(opusFilePath)
	if err != nil || fi.Size() == 0 {
		return "", bestCandidate, fmt.Errorf("resolver: transcoded opus file is missing or empty at %s", opusFilePath)
	}

	return opusFilePath, bestCandidate, nil
}
