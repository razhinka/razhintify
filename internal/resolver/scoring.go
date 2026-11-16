package resolver

import (
	"math"
	"strings"
	"time"

	"razhintify/internal/domain"
)

var (
	// CutoffDate defines the threshold date before the spring 2026 catalog censorship wave.
	CutoffDate = time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)

	uncensoredKeywords = []string{
		"uncensored",
		"без цензуры",
		"explicit",
		"original",
		"dirty",
	}

	censoredKeywords = []string{
		"clean",
		"radio edit",
		"censored",
		"mute",
		"edited",
	}
)

// HasUncensoredMarker checks whether a title contains uncensored/explicit keywords.
func HasUncensoredMarker(text string) bool {
	lower := strings.ToLower(text)
	for _, kw := range uncensoredKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// HasCensoredMarker checks whether a title contains clean/censored stop-words.
// Note: "uncensored" and "без цензуры" must not trigger "censored".
func HasCensoredMarker(text string) bool {
	lower := strings.ToLower(text)
	// Strip uncensored markers first so "uncensored" does not falsely match "censored"
	cleaned := strings.ReplaceAll(lower, "uncensored", "")
	cleaned = strings.ReplaceAll(cleaned, "без цензуры", "")

	for _, kw := range censoredKeywords {
		if strings.Contains(cleaned, kw) {
			return true
		}
	}
	return false
}

// ScoreCandidate evaluates an audio candidate according to the anti-censorship contract.
// Clamped to range [0.0, 1.0].
func ScoreCandidate(meta domain.CatalogMetadata, cand domain.AudioCandidate) float64 {
	score := 0.30 // 1. Base source weight

	// 2. Publication date strictly before 2026-03-01T00:00:00Z
	if cand.UploadedAt != nil && cand.UploadedAt.Before(CutoffDate) {
		score += 0.35
	}

	// 3. Uncensored or explicit marker
	if cand.HasUncensoredKeyword || cand.HasExplicitMarker || HasUncensoredMarker(cand.Title) {
		score += 0.25
	}

	// 4. Duration delta abs(meta.DurationSec - cand.DurationSec)
	delta := meta.DurationSec - cand.DurationSec
	if delta < 0 {
		delta = -delta
	}
	if delta <= 3 {
		score += 0.20
	} else if delta > 12 {
		score -= 0.50
	}

	// 5. Censored stop-words
	if cand.HasCensoredKeyword || HasCensoredMarker(cand.Title) {
		score -= 0.80
	}

	// 6. Clamp to [0.0, 1.0]
	if score < 0.0 {
		score = 0.0
	} else if score > 1.0 {
		score = 1.0
	}

	return math.Round(score*10000) / 10000
}
