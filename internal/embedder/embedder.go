package embedder

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"razhintify/internal/domain"
)

var (
	ErrEmptyAudio        = errors.New("embedder: audio input is empty")
	ErrSilentAudio       = errors.New("embedder: audio input is completely silent")
	ErrInvalidAudioData  = errors.New("embedder: invalid audio data")
	ErrSubprocessFailed  = errors.New("embedder: subprocess execution failed")
	ErrEndpointFailed    = errors.New("embedder: endpoint inference failed")
	ErrInvalidVectorSize = errors.New("embedder: inferred vector dimension mismatch")
)

// ValidateEmbedding verifies that the embedding contains no NaN or Inf values
// and that its L2 norm is 1.0 within a tolerance of ±1e-5.
func ValidateEmbedding(emb domain.Embedding) error {
	var sumSq float64
	for i, v := range emb {
		vf := float64(v)
		if math.IsNaN(vf) || math.IsInf(vf, 0) {
			return fmt.Errorf("%w: element %d is NaN or Inf", domain.ErrInvalidEmbedding, i)
		}
		sumSq += vf * vf
	}
	norm := math.Sqrt(sumSq)
	if math.Abs(norm-1.0) > 1e-5 {
		return fmt.Errorf("%w: L2 norm %f differs from 1.0 by more than 1e-5", domain.ErrInvalidEmbedding, norm)
	}
	return nil
}

// downloadPreviewToTemp downloads an audio preview from a URL to a temporary file using the given http.Client.
// It returns the temp file path and a cleanup closure to remove the file once finished.
func downloadPreviewToTemp(ctx context.Context, client *http.Client, previewURL string) (string, func(), error) {
	if strings.TrimSpace(previewURL) == "" {
		return "", nil, errors.New("embedder: empty preview URL")
	}
	if client == nil {
		client = http.DefaultClient
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, previewURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("embedder: failed to create download request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("embedder: failed to download preview: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, fmt.Errorf("embedder: preview server returned status %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp("", "razhintify-preview-*.tmp")
	if err != nil {
		return "", nil, fmt.Errorf("embedder: failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return "", nil, fmt.Errorf("embedder: failed to save preview: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("embedder: failed to close temp file: %w", err)
	}

	return tmpPath, cleanup, nil
}

// ============================================================================
// DeterministicAudioEmbedder (Fallback & Local DSP Extractor)
// ============================================================================

// DeterministicAudioEmbedder extracts a 512-bin spectral/energy distribution
// across audio windows using a pure-Go DSP pipeline. It implements domain.VectorEmbedder.
type DeterministicAudioEmbedder struct {
	httpClient   *http.Client
	modelVersion string
}

type DeterministicOption func(*DeterministicAudioEmbedder)

func WithDeterministicHTTPClient(client *http.Client) DeterministicOption {
	return func(d *DeterministicAudioEmbedder) {
		d.httpClient = client
	}
}

func WithDeterministicModelVersion(version string) DeterministicOption {
	return func(d *DeterministicAudioEmbedder) {
		d.modelVersion = version
	}
}

func NewDeterministicAudioEmbedder(opts ...DeterministicOption) *DeterministicAudioEmbedder {
	d := &DeterministicAudioEmbedder{
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		modelVersion: "deterministic-dsp-512-v1",
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

func (d *DeterministicAudioEmbedder) ModelVersion() string {
	if d.modelVersion != "" {
		return d.modelVersion
	}
	return "deterministic-dsp-512-v1"
}

func (d *DeterministicAudioEmbedder) EmbedPreviewURL(ctx context.Context, previewURL string) (domain.Embedding, error) {
	tmpPath, cleanup, err := downloadPreviewToTemp(ctx, d.httpClient, previewURL)
	if err != nil {
		return domain.Embedding{}, err
	}
	defer cleanup()
	return d.EmbedAudioFile(ctx, tmpPath)
}

func (d *DeterministicAudioEmbedder) EmbedAudioFile(ctx context.Context, audioPath string) (domain.Embedding, error) {
	if err := ctx.Err(); err != nil {
		return domain.Embedding{}, err
	}

	data, err := os.ReadFile(audioPath)
	if err != nil {
		return domain.Embedding{}, fmt.Errorf("embedder: failed to read audio file: %w", err)
	}

	return computeDeterministicEmbedding(ctx, data)
}

// computeDeterministicEmbedding processes raw audio or WAV bytes into a normalized 512-d vector.
func computeDeterministicEmbedding(ctx context.Context, data []byte) (domain.Embedding, error) {
	if len(data) == 0 {
		return domain.Embedding{}, ErrEmptyAudio
	}

	samples, err := extractAudioSamples(data)
	if err != nil {
		return domain.Embedding{}, err
	}

	const (
		windowSize = 1024
		hopSize    = 512
		binCount   = domain.EmbeddingDim // 512
	)

	// Determine number of overlapping windows
	var numWindows int
	if len(samples) <= windowSize {
		numWindows = 1
	} else {
		numWindows = 1 + (len(samples)-windowSize)/hopSize
		if (len(samples)-windowSize)%hopSize != 0 {
			numWindows++
		}
	}

	var energy [binCount]float64

	for wIdx := 0; wIdx < numWindows; wIdx++ {
		if err := ctx.Err(); err != nil {
			return domain.Embedding{}, err
		}

		x := make([]complex128, windowSize)
		if len(samples) <= windowSize {
			// Center short audio in window to avoid attenuation by Hann boundaries
			offset := (windowSize - len(samples)) / 2
			for i, s := range samples {
				n := offset + i
				hann := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(n)/float64(windowSize-1)))
				x[n] = complex(s*hann, 0)
			}
		} else {
			start := wIdx * hopSize
			for n := 0; n < windowSize; n++ {
				idx := start + n
				var s float64
				if idx < len(samples) {
					s = samples[idx]
				}
				hann := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(n)/float64(windowSize-1)))
				x[n] = complex(s*hann, 0)
			}
		}

		fft1024(x)

		for k := 0; k < binCount; k++ {
			re := real(x[k])
			im := imag(x[k])
			energy[k] += re*re + im*im
		}
	}

	var emb domain.Embedding
	var totalEnergy float64
	for k := 0; k < binCount; k++ {
		emb[k] = float32(math.Log1p(energy[k]))
		totalEnergy += energy[k]
	}

	if totalEnergy < 1e-12 {
		return domain.Embedding{}, ErrSilentAudio
	}

	emb.Normalize()

	if err := ValidateEmbedding(emb); err != nil {
		return domain.Embedding{}, err
	}

	return emb, nil
}

// extractAudioSamples extracts float64 PCM samples from WAV files or raw 16-bit PCM bytes.
func extractAudioSamples(data []byte) ([]float64, error) {
	if len(data) == 0 {
		return nil, ErrEmptyAudio
	}

	pcmBytes := data
	// If it has a RIFF/WAVE header, locate the "data" subchunk
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		pcmBytes = parseWAVData(data)
	}

	if len(pcmBytes) < 2 {
		return nil, ErrInvalidAudioData
	}

	numSamples := len(pcmBytes) / 2
	samples := make([]float64, numSamples)
	var hasNonZero bool
	for i := 0; i < numSamples; i++ {
		val := int16(binary.LittleEndian.Uint16(pcmBytes[i*2 : (i+1)*2]))
		if val != 0 {
			hasNonZero = true
		}
		samples[i] = float64(val) / 32768.0
	}

	if !hasNonZero {
		return nil, ErrSilentAudio
	}

	return samples, nil
}

// parseWAVData finds the audio PCM payload inside a RIFF WAVE file.
func parseWAVData(data []byte) []byte {
	offset := 12
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if chunkID == "data" {
			end := offset + chunkSize
			if end > len(data) {
				end = len(data)
			}
			return data[offset:end]
		}
		offset += chunkSize
		if chunkSize%2 != 0 {
			offset++
		}
	}
	if len(data) > 44 {
		return data[44:]
	}
	return data
}

// fft1024 performs an in-place radix-2 Cooley-Tukey decimation-in-time FFT on 1024 complex points.
func fft1024(x []complex128) {
	n := len(x)
	// Bit-reversal permutation
	j := 0
	for i := 0; i < n; i++ {
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
		m := n >> 1
		for m >= 1 && j >= m {
			j -= m
			m >>= 1
		}
		j += m
	}

	// Cooley-Tukey butterflies
	for length := 2; length <= n; length <<= 1 {
		angle := -2.0 * math.Pi / float64(length)
		half := length >> 1
		for i := 0; i < n; i += length {
			for k := 0; k < half; k++ {
				kAngle := angle * float64(k)
				w := complex(math.Cos(kAngle), math.Sin(kAngle))
				u := x[i+k]
				v := x[i+k+half] * w
				x[i+k] = u + v
				x[i+k+half] = u - v
			}
		}
	}
}

// ============================================================================
// SubprocessONNXEmbedder (ONNX CLI / HTTP Endpoint / Spectral Fallback)
// ============================================================================

// SubprocessConfig provides configuration settings for SubprocessONNXEmbedder.
type SubprocessConfig struct {
	Command      string
	Args         []string
	EndpointURL  string
	HTTPClient   *http.Client
	ModelVersion string
}

// SubprocessONNXEmbedder wraps a local ONNX model binary, external HTTP inference endpoint,
// or internal spectral feature extractor. It implements domain.VectorEmbedder.
type SubprocessONNXEmbedder struct {
	command      string
	args         []string
	endpointURL  string
	httpClient   *http.Client
	modelVersion string
	dspFallback  *DeterministicAudioEmbedder
}

type SubprocessOption func(*SubprocessONNXEmbedder)

func WithCommand(cmd string, args ...string) SubprocessOption {
	return func(s *SubprocessONNXEmbedder) {
		s.command = cmd
		s.args = args
	}
}

func WithEndpointURL(endpointURL string) SubprocessOption {
	return func(s *SubprocessONNXEmbedder) {
		s.endpointURL = endpointURL
	}
}

func WithHTTPClient(client *http.Client) SubprocessOption {
	return func(s *SubprocessONNXEmbedder) {
		s.httpClient = client
	}
}

func WithModelVersion(version string) SubprocessOption {
	return func(s *SubprocessONNXEmbedder) {
		s.modelVersion = version
	}
}

func WithConfig(cfg SubprocessConfig) SubprocessOption {
	return func(s *SubprocessONNXEmbedder) {
		if cfg.Command != "" {
			s.command = cfg.Command
			s.args = cfg.Args
		}
		if cfg.EndpointURL != "" {
			s.endpointURL = cfg.EndpointURL
		}
		if cfg.HTTPClient != nil {
			s.httpClient = cfg.HTTPClient
		}
		if cfg.ModelVersion != "" {
			s.modelVersion = cfg.ModelVersion
		}
	}
}

func NewSubprocessONNXEmbedder(opts ...SubprocessOption) *SubprocessONNXEmbedder {
	s := &SubprocessONNXEmbedder{
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		modelVersion: "clap-laion-512-v1",
		dspFallback:  NewDeterministicAudioEmbedder(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *SubprocessONNXEmbedder) ModelVersion() string {
	if s.modelVersion != "" {
		return s.modelVersion
	}
	return "clap-laion-512-v1"
}

func (s *SubprocessONNXEmbedder) EmbedPreviewURL(ctx context.Context, previewURL string) (domain.Embedding, error) {
	tmpPath, cleanup, err := downloadPreviewToTemp(ctx, s.httpClient, previewURL)
	if err != nil {
		return domain.Embedding{}, err
	}
	defer cleanup()
	return s.EmbedAudioFile(ctx, tmpPath)
}

func (s *SubprocessONNXEmbedder) EmbedAudioFile(ctx context.Context, audioPath string) (domain.Embedding, error) {
	if err := ctx.Err(); err != nil {
		return domain.Embedding{}, err
	}

	// 1. If an HTTP inference endpoint is configured, POST to it
	if s.endpointURL != "" {
		return s.embedViaEndpoint(ctx, audioPath)
	}

	// 2. If a local command is configured, invoke the subprocess
	if s.command != "" {
		return s.embedViaCommand(ctx, audioPath)
	}

	// 3. Fallback: invoke the internal PCM spectral feature extractor
	return s.dspFallback.EmbedAudioFile(ctx, audioPath)
}

func (s *SubprocessONNXEmbedder) embedViaEndpoint(ctx context.Context, audioPath string) (domain.Embedding, error) {
	data, err := os.ReadFile(audioPath)
	if err != nil {
		return domain.Embedding{}, fmt.Errorf("embedder: failed to read audio file: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpointURL, bytes.NewReader(data))
	if err != nil {
		return domain.Embedding{}, fmt.Errorf("embedder: failed to create inference request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	client := s.httpClient
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		return domain.Embedding{}, fmt.Errorf("%w: request failed: %v", ErrEndpointFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return domain.Embedding{}, fmt.Errorf("%w: server returned status %d", ErrEndpointFailed, resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return domain.Embedding{}, fmt.Errorf("embedder: failed to read endpoint response: %w", err)
	}

	emb, err := parseEmbeddingOutput(body)
	if err != nil {
		return domain.Embedding{}, err
	}

	emb.Normalize()
	if err := ValidateEmbedding(emb); err != nil {
		return domain.Embedding{}, err
	}

	return emb, nil
}

func (s *SubprocessONNXEmbedder) embedViaCommand(ctx context.Context, audioPath string) (domain.Embedding, error) {
	cmdArgs := append(s.args, audioPath)
	cmd := exec.CommandContext(ctx, s.command, cmdArgs...)
	output, err := cmd.Output()
	if err != nil {
		return domain.Embedding{}, fmt.Errorf("%w: %v", ErrSubprocessFailed, err)
	}

	emb, err := parseEmbeddingOutput(output)
	if err != nil {
		return domain.Embedding{}, err
	}

	emb.Normalize()
	if err := ValidateEmbedding(emb); err != nil {
		return domain.Embedding{}, err
	}

	return emb, nil
}

// parseEmbeddingOutput converts binary LittleEndian BLOBs, JSON arrays/objects,
// or whitespace-separated numbers into a domain.Embedding.
func parseEmbeddingOutput(raw []byte) (domain.Embedding, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == domain.EmbeddingByteSize {
		return domain.EmbeddingFromBytes(trimmed)
	}

	// Try JSON array: [0.1, 0.2, ...]
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var floats []float32
		if err := json.Unmarshal(trimmed, &floats); err == nil {
			if len(floats) != domain.EmbeddingDim {
				return domain.Embedding{}, fmt.Errorf("%w: expected %d floats, got %d", ErrInvalidVectorSize, domain.EmbeddingDim, len(floats))
			}
			var emb domain.Embedding
			copy(emb[:], floats)
			return emb, nil
		}
	}

	// Try JSON object: {"embedding": [...]} or {"vector": [...]}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var obj struct {
			Embedding []float32 `json:"embedding"`
			Vector    []float32 `json:"vector"`
		}
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			vals := obj.Embedding
			if len(vals) == 0 {
				vals = obj.Vector
			}
			if len(vals) == domain.EmbeddingDim {
				var emb domain.Embedding
				copy(emb[:], vals)
				return emb, nil
			}
		}
	}

	// Try whitespace-delimited floats
	fields := strings.Fields(string(trimmed))
	if len(fields) == domain.EmbeddingDim {
		var emb domain.Embedding
		for i, f := range fields {
			val, err := strconv.ParseFloat(f, 32)
			if err != nil {
				return domain.Embedding{}, fmt.Errorf("%w: failed to parse float '%s': %v", ErrInvalidAudioData, f, err)
			}
			emb[i] = float32(val)
		}
		return emb, nil
	}

	return domain.Embedding{}, fmt.Errorf("%w: unrecognized output format (len=%d bytes, fields=%d)", ErrInvalidVectorSize, len(trimmed), len(fields))
}

// Compile-time interface satisfaction checks
var (
	_ domain.VectorEmbedder = (*SubprocessONNXEmbedder)(nil)
	_ domain.VectorEmbedder = (*DeterministicAudioEmbedder)(nil)
)
