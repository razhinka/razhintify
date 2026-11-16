package embedder

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"razhintify/internal/domain"
)

// helper: createSyntheticWAV generates a mono 16-bit PCM WAV file with a sine wave of the given frequency.
func createSyntheticWAV(t *testing.T, freqHz float64, durationSec float64, sampleRate int) string {
	t.Helper()
	numSamples := int(float64(sampleRate) * durationSec)
	dataSize := numSamples * 2 // 16-bit mono = 2 bytes per sample
	fileSize := 36 + dataSize

	var buf bytes.Buffer
	// RIFF header
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(fileSize))
	buf.WriteString("WAVE")

	// fmt subchunk
	buf.WriteString("fmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16)) // subchunk size = 16 for PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1))  // AudioFormat = 1 (PCM)
	binary.Write(&buf, binary.LittleEndian, uint16(1))  // NumChannels = 1 (Mono)
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	byteRate := uint32(sampleRate * 2)
	binary.Write(&buf, binary.LittleEndian, byteRate)
	binary.Write(&buf, binary.LittleEndian, uint16(2))  // BlockAlign = 2
	binary.Write(&buf, binary.LittleEndian, uint16(16)) // BitsPerSample = 16

	// data subchunk
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataSize))

	for i := 0; i < numSamples; i++ {
		tSec := float64(i) / float64(sampleRate)
		sample := math.Sin(2.0 * math.Pi * freqHz * tSec)
		intVal := int16(sample * 28000.0) // amplitude
		binary.Write(&buf, binary.LittleEndian, intVal)
	}

	tmpFile, err := os.CreateTemp("", "razhintify-test-*.wav")
	if err != nil {
		t.Fatalf("failed to create temp wav file: %v", err)
	}
	tmpPath := tmpFile.Name()
	t.Cleanup(func() { _ = os.Remove(tmpPath) })

	if _, err := tmpFile.Write(buf.Bytes()); err != nil {
		_ = tmpFile.Close()
		t.Fatalf("failed to write wav data: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		t.Fatalf("failed to close wav file: %v", err)
	}

	return tmpPath
}

// helper: createRawPCM creates a raw 16-bit PCM file without WAV headers.
func createRawPCM(t *testing.T, numSamples int) string {
	t.Helper()
	var buf bytes.Buffer
	for i := 0; i < numSamples; i++ {
		val := int16(math.Sin(float64(i)*0.1) * 20000.0)
		binary.Write(&buf, binary.LittleEndian, val)
	}

	tmpFile, err := os.CreateTemp("", "razhintify-test-*.pcm")
	if err != nil {
		t.Fatalf("failed to create temp pcm file: %v", err)
	}
	tmpPath := tmpFile.Name()
	t.Cleanup(func() { _ = os.Remove(tmpPath) })

	if _, err := tmpFile.Write(buf.Bytes()); err != nil {
		_ = tmpFile.Close()
		t.Fatalf("failed to write pcm data: %v", err)
	}
	_ = tmpFile.Close()
	return tmpPath
}

func TestValidateEmbedding(t *testing.T) {
	t.Run("valid normalized vector", func(t *testing.T) {
		var emb domain.Embedding
		val := float32(1.0 / math.Sqrt(float64(domain.EmbeddingDim)))
		for i := range emb {
			emb[i] = val
		}
		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("expected valid, got: %v", err)
		}
	})

	t.Run("all zeros has norm 0", func(t *testing.T) {
		var emb domain.Embedding
		if err := ValidateEmbedding(emb); err == nil {
			t.Fatal("expected error for zero vector, got nil")
		}
	})

	t.Run("unnormalized vector has norm > 1", func(t *testing.T) {
		var emb domain.Embedding
		for i := range emb {
			emb[i] = 1.0
		}
		if err := ValidateEmbedding(emb); err == nil {
			t.Fatal("expected error for unnormalized vector, got nil")
		}
	})

	t.Run("contains NaN", func(t *testing.T) {
		var emb domain.Embedding
		emb[0] = 1.0
		emb[10] = float32(math.NaN())
		if err := ValidateEmbedding(emb); err == nil {
			t.Fatal("expected error for NaN, got nil")
		}
	})

	t.Run("contains Inf", func(t *testing.T) {
		var emb domain.Embedding
		emb[0] = 1.0
		emb[50] = float32(math.Inf(1))
		if err := ValidateEmbedding(emb); err == nil {
			t.Fatal("expected error for +Inf, got nil")
		}
	})

	t.Run("contains -Inf", func(t *testing.T) {
		var emb domain.Embedding
		emb[0] = 1.0
		emb[50] = float32(math.Inf(-1))
		if err := ValidateEmbedding(emb); err == nil {
			t.Fatal("expected error for -Inf, got nil")
		}
	})

	t.Run("within 1e-5 tolerance", func(t *testing.T) {
		var emb domain.Embedding
		emb[0] = 1.000004
		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("expected norm within 1e-5 to pass, got: %v", err)
		}
	})

	t.Run("outside 1e-5 tolerance", func(t *testing.T) {
		var emb domain.Embedding
		emb[0] = 1.000050
		if err := ValidateEmbedding(emb); err == nil {
			t.Fatal("expected error for norm deviating by 5e-5, got nil")
		}
	})
}

func TestDeterministicAudioEmbedder_EmbedAudioFile(t *testing.T) {
	embedder := NewDeterministicAudioEmbedder()
	ctx := context.Background()

	t.Run("sine wave 440Hz", func(t *testing.T) {
		wavPath := createSyntheticWAV(t, 440.0, 1.0, 44100)
		emb1, err := embedder.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("EmbedAudioFile failed: %v", err)
		}

		if err := ValidateEmbedding(emb1); err != nil {
			t.Fatalf("embedding validation failed: %v", err)
		}

		// Determinism check: multiple calls must yield identical embeddings
		emb2, err := embedder.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("second EmbedAudioFile failed: %v", err)
		}

		sim := emb1.CosineSimilarity(&emb2)
		if math.Abs(float64(sim-1.0)) > 1e-6 {
			t.Fatalf("expected identical embedding similarity 1.0, got %f", sim)
		}
	})

	t.Run("frequency sensitivity 440Hz vs 2500Hz", func(t *testing.T) {
		wav440 := createSyntheticWAV(t, 440.0, 1.0, 44100)
		wav2500 := createSyntheticWAV(t, 2500.0, 1.0, 44100)

		emb440, err := embedder.EmbedAudioFile(ctx, wav440)
		if err != nil {
			t.Fatalf("failed to embed 440Hz: %v", err)
		}
		emb2500, err := embedder.EmbedAudioFile(ctx, wav2500)
		if err != nil {
			t.Fatalf("failed to embed 2500Hz: %v", err)
		}

		sim := emb440.CosineSimilarity(&emb2500)
		if sim > 0.85 {
			t.Fatalf("expected different frequencies to have distinct embeddings, got similarity %f", sim)
		}
	})

	t.Run("short audio under windowSize", func(t *testing.T) {
		wavShort := createSyntheticWAV(t, 440.0, 0.01, 16000) // 160 samples < 1024
		emb, err := embedder.EmbedAudioFile(ctx, wavShort)
		if err != nil {
			t.Fatalf("failed to embed short wav: %v", err)
		}
		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("short audio embedding validation failed: %v", err)
		}
	})

	t.Run("raw PCM non-WAV format", func(t *testing.T) {
		pcmPath := createRawPCM(t, 2048)
		emb, err := embedder.EmbedAudioFile(ctx, pcmPath)
		if err != nil {
			t.Fatalf("failed to embed raw PCM: %v", err)
		}
		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("raw PCM embedding validation failed: %v", err)
		}
	})
}

func TestDeterministicAudioEmbedder_EmbedPreviewURL_HTTPTest(t *testing.T) {
	ctx := context.Background()
	wavPath := createSyntheticWAV(t, 440.0, 1.0, 44100)
	wavBytes, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("failed to read synthetic wav: %v", err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/preview.wav":
			w.Header().Set("Content-Type", "audio/wav")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(wavBytes)
		case "/notfound.wav":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer ts.Close()

	embedder := NewDeterministicAudioEmbedder(
		WithDeterministicHTTPClient(ts.Client()),
	)

	t.Run("successful download and embed", func(t *testing.T) {
		embFromURL, err := embedder.EmbedPreviewURL(ctx, ts.URL+"/preview.wav")
		if err != nil {
			t.Fatalf("EmbedPreviewURL failed: %v", err)
		}

		if err := ValidateEmbedding(embFromURL); err != nil {
			t.Fatalf("validation failed: %v", err)
		}

		embFromFile, err := embedder.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("EmbedAudioFile failed: %v", err)
		}

		sim := embFromURL.CosineSimilarity(&embFromFile)
		if math.Abs(float64(sim-1.0)) > 1e-5 {
			t.Fatalf("expected preview embedding to match file embedding, got sim=%f", sim)
		}
	})

	t.Run("HTTP 404 error", func(t *testing.T) {
		_, err := embedder.EmbedPreviewURL(ctx, ts.URL+"/notfound.wav")
		if err == nil {
			t.Fatal("expected error on 404, got nil")
		}
	})

	t.Run("empty URL", func(t *testing.T) {
		_, err := embedder.EmbedPreviewURL(ctx, "")
		if err == nil {
			t.Fatal("expected error on empty URL, got nil")
		}
	})
}

func TestSubprocessONNXEmbedder_DefaultPCMFallback(t *testing.T) {
	ctx := context.Background()
	embedder := NewSubprocessONNXEmbedder()

	wavPath := createSyntheticWAV(t, 880.0, 1.0, 44100)
	emb, err := embedder.EmbedAudioFile(ctx, wavPath)
	if err != nil {
		t.Fatalf("EmbedAudioFile fallback failed: %v", err)
	}

	if err := ValidateEmbedding(emb); err != nil {
		t.Fatalf("validation failed on fallback embedding: %v", err)
	}
}

func TestSubprocessONNXEmbedder_EndpointInference_HTTPTest(t *testing.T) {
	ctx := context.Background()
	wavPath := createSyntheticWAV(t, 440.0, 1.0, 44100)

	// Build a reference embedding
	var refEmb domain.Embedding
	for i := range refEmb {
		refEmb[i] = float32(i + 1)
	}
	refEmb.Normalize()

	t.Run("binary LittleEndian BLOB endpoint", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(refEmb.ToBytes())
		}))
		defer ts.Close()

		sub := NewSubprocessONNXEmbedder(
			WithEndpointURL(ts.URL),
			WithHTTPClient(ts.Client()),
		)

		emb, err := sub.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("EmbedAudioFile failed: %v", err)
		}

		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("validation failed: %v", err)
		}

		sim := emb.CosineSimilarity(&refEmb)
		if math.Abs(float64(sim-1.0)) > 1e-5 {
			t.Fatalf("expected cosine sim 1.0, got %f", sim)
		}
	})

	t.Run("JSON float array endpoint", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			floats := make([]float32, domain.EmbeddingDim)
			copy(floats, refEmb[:])
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(floats)
		}))
		defer ts.Close()

		sub := NewSubprocessONNXEmbedder(
			WithEndpointURL(ts.URL),
			WithHTTPClient(ts.Client()),
		)

		emb, err := sub.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("EmbedAudioFile failed: %v", err)
		}

		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("validation failed: %v", err)
		}

		sim := emb.CosineSimilarity(&refEmb)
		if math.Abs(float64(sim-1.0)) > 1e-5 {
			t.Fatalf("expected cosine sim 1.0, got %f", sim)
		}
	})

	t.Run("JSON object with embedding key", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			obj := map[string][]float32{
				"embedding": refEmb[:],
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(obj)
		}))
		defer ts.Close()

		sub := NewSubprocessONNXEmbedder(
			WithEndpointURL(ts.URL),
			WithHTTPClient(ts.Client()),
		)

		emb, err := sub.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("EmbedAudioFile failed: %v", err)
		}

		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("validation failed: %v", err)
		}
	})

	t.Run("whitespace-delimited floats", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var sb strings.Builder
			for i, v := range refEmb {
				if i > 0 {
					sb.WriteString(" ")
				}
				sb.WriteString(fmt.Sprintf("%f", v))
			}
			sb.WriteString("\n")
			_, _ = w.Write([]byte(sb.String()))
		}))
		defer ts.Close()

		sub := NewSubprocessONNXEmbedder(
			WithEndpointURL(ts.URL),
			WithHTTPClient(ts.Client()),
		)

		emb, err := sub.EmbedAudioFile(ctx, wavPath)
		if err != nil {
			t.Fatalf("EmbedAudioFile failed: %v", err)
		}

		if err := ValidateEmbedding(emb); err != nil {
			t.Fatalf("validation failed: %v", err)
		}
	})

	t.Run("HTTP 500 error from inference endpoint", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer ts.Close()

		sub := NewSubprocessONNXEmbedder(
			WithEndpointURL(ts.URL),
			WithHTTPClient(ts.Client()),
		)

		_, err := sub.EmbedAudioFile(ctx, wavPath)
		if err == nil {
			t.Fatal("expected error from 500 endpoint, got nil")
		}
	})

	t.Run("dimension mismatch error", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Return only 10 elements instead of 512
			short := []float32{1.0, 2.0, 3.0}
			_ = json.NewEncoder(w).Encode(short)
		}))
		defer ts.Close()

		sub := NewSubprocessONNXEmbedder(
			WithEndpointURL(ts.URL),
			WithHTTPClient(ts.Client()),
		)

		_, err := sub.EmbedAudioFile(ctx, wavPath)
		if err == nil {
			t.Fatal("expected error on dimension mismatch, got nil")
		}
	})
}

func TestSubprocessONNXEmbedder_EmbedPreviewURL_HTTPTest(t *testing.T) {
	ctx := context.Background()
	wavPath := createSyntheticWAV(t, 440.0, 1.0, 44100)
	wavBytes, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("failed to read wav: %v", err)
	}

	var refEmb domain.Embedding
	for i := range refEmb {
		refEmb[i] = float32(i + 1)
	}
	refEmb.Normalize()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/preview.wav":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(wavBytes)
		case "/embed":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(refEmb.ToBytes())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	sub := NewSubprocessONNXEmbedder(
		WithEndpointURL(ts.URL+"/embed"),
		WithHTTPClient(ts.Client()),
	)

	emb, err := sub.EmbedPreviewURL(ctx, ts.URL+"/preview.wav")
	if err != nil {
		t.Fatalf("EmbedPreviewURL failed: %v", err)
	}

	if err := ValidateEmbedding(emb); err != nil {
		t.Fatalf("validation failed: %v", err)
	}

	sim := emb.CosineSimilarity(&refEmb)
	if math.Abs(float64(sim-1.0)) > 1e-5 {
		t.Fatalf("expected cosine sim 1.0, got %f", sim)
	}
}

func TestSubprocessONNXEmbedder_CommandExecution(t *testing.T) {
	ctx := context.Background()
	wavPath := createSyntheticWAV(t, 440.0, 1.0, 44100)

	t.Run("non-existent binary returns error", func(t *testing.T) {
		sub := NewSubprocessONNXEmbedder(
			WithCommand("non_existent_binary_for_test_12345"),
		)
		_, err := sub.EmbedAudioFile(ctx, wavPath)
		if err == nil {
			t.Fatal("expected error for non-existent binary, got nil")
		}
	})

	t.Run("config struct initialization", func(t *testing.T) {
		cfg := SubprocessConfig{
			Command:      "some-cmd",
			Args:         []string{"--arg1", "val"},
			EndpointURL:  "http://example.com/embed",
			ModelVersion: "custom-v2",
		}
		sub := NewSubprocessONNXEmbedder(WithConfig(cfg))
		if sub.ModelVersion() != "custom-v2" {
			t.Fatalf("expected model version custom-v2, got %s", sub.ModelVersion())
		}
	})
}

func TestEmbedder_EdgeCases(t *testing.T) {
	ctx := context.Background()
	d := NewDeterministicAudioEmbedder()

	t.Run("non-existent audio file", func(t *testing.T) {
		_, err := d.EmbedAudioFile(ctx, "does_not_exist_file_xyz.wav")
		if err == nil {
			t.Fatal("expected error on non-existent file, got nil")
		}
	})

	t.Run("empty audio file", func(t *testing.T) {
		tmp, err := os.CreateTemp("", "empty-*.wav")
		if err != nil {
			t.Fatal(err)
		}
		_ = tmp.Close()
		defer os.Remove(tmp.Name())

		_, err = d.EmbedAudioFile(ctx, tmp.Name())
		if err == nil {
			t.Fatal("expected error on empty file, got nil")
		}
	})

	t.Run("completely silent audio file", func(t *testing.T) {
		tmp, err := os.CreateTemp("", "silent-*.pcm")
		if err != nil {
			t.Fatal(err)
		}
		zeros := make([]byte, 2048)
		_, _ = tmp.Write(zeros)
		_ = tmp.Close()
		defer os.Remove(tmp.Name())

		_, err = d.EmbedAudioFile(ctx, tmp.Name())
		if err == nil {
			t.Fatal("expected error on silent file, got nil")
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		wavPath := createSyntheticWAV(t, 440.0, 1.0, 44100)
		cancelCtx, cancel := context.WithCancel(ctx)
		cancel()

		_, err := d.EmbedAudioFile(cancelCtx, wavPath)
		if err == nil {
			t.Fatal("expected error on cancelled context, got nil")
		}
	})
}

func TestModelVersions(t *testing.T) {
	dDefault := NewDeterministicAudioEmbedder()
	if dDefault.ModelVersion() != "deterministic-dsp-512-v1" {
		t.Fatalf("expected deterministic-dsp-512-v1, got %s", dDefault.ModelVersion())
	}

	dCustom := NewDeterministicAudioEmbedder(WithDeterministicModelVersion("dsp-v2"))
	if dCustom.ModelVersion() != "dsp-v2" {
		t.Fatalf("expected dsp-v2, got %s", dCustom.ModelVersion())
	}

	sDefault := NewSubprocessONNXEmbedder()
	if sDefault.ModelVersion() != "clap-laion-512-v1" {
		t.Fatalf("expected clap-laion-512-v1, got %s", sDefault.ModelVersion())
	}

	sCustom := NewSubprocessONNXEmbedder(WithModelVersion("clap-custom-v3"))
	if sCustom.ModelVersion() != "clap-custom-v3" {
		t.Fatalf("expected clap-custom-v3, got %s", sCustom.ModelVersion())
	}
}
