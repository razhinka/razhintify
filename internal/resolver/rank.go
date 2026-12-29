package resolver

import (
	"sort"
	"strings"
	"unicode"

	"razhintify/internal/domain"
)

var candidatePenaltyKeywords = []string{
	"live",
	"cover",
	"remix",
	"nightcore",
	"slowed",
	"8d",
	"karaoke",
	"instrumental",
}

// RankCandidates filters out non-downloadable metadata-only candidates (such as Deezer
// without a direct DownloadURL) and sorts the remaining candidates best-first.
func RankCandidates(cands []domain.AudioCandidate, target domain.Track) []domain.AudioCandidate {
	var valid []domain.AudioCandidate
	for _, c := range cands {
		if c.WebpageURL == "" && c.DownloadURL == "" {
			continue
		}
		if c.Provider == domain.SourceDeezer && strings.TrimSpace(c.DownloadURL) == "" {
			continue
		}
		valid = append(valid, c)
	}
	if len(valid) == 0 {
		return nil
	}

	targetTokens := tokenizeLowerWords(target.Title)
	targetTitle := strings.ToLower(strings.TrimSpace(target.Title))
	targetArtist := strings.ToLower(strings.TrimSpace(target.Artist))

	type scored struct {
		cand  domain.AudioCandidate
		score int
	}
	items := make([]scored, 0, len(valid))
	for _, c := range valid {
		items = append(items, scored{
			cand:  c,
			score: scoreCandidate(c, target, targetTokens, targetTitle, targetArtist),
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].score > items[j].score
	})

	out := make([]domain.AudioCandidate, len(items))
	for i, it := range items {
		out[i] = it.cand
	}
	return out
}

func scoreCandidate(
	c domain.AudioCandidate,
	target domain.Track,
	targetTokens map[string]struct{},
	targetTitle, targetArtist string,
) int {
	score := 0
	if c.Provider == domain.SourceYouTube {
		score += 15
	}

	candTokens := tokenizeLowerWords(c.Title)
	for _, kw := range candidatePenaltyKeywords {
		if _, inCand := candTokens[kw]; inCand {
			if _, inTarget := targetTokens[kw]; !inTarget {
				score -= 50
			}
		}
	}

	if target.DurationSec > 0 && c.DurationSec > 0 {
		diff := c.DurationSec - target.DurationSec
		if diff < 0 {
			diff = -diff
		}
		switch {
		case diff <= 10:
			score += 50 + (10 - diff)
		case diff <= 20:
			score += 20 + (20 - diff)
		case diff > 60:
			score -= 20
		}
	}

	candTitle := strings.ToLower(strings.TrimSpace(c.Title))
	candArtist := strings.ToLower(strings.TrimSpace(c.Artist))

	if targetTitle != "" {
		if candTitle == targetTitle {
			score += 30
		} else if strings.Contains(candTitle, targetTitle) {
			score += 15
		}
	}
	if targetArtist != "" {
		if candArtist == targetArtist {
			score += 25
		} else if strings.Contains(candArtist, targetArtist) || strings.Contains(candTitle, targetArtist) {
			score += 15
		}
	}

	return score
}

func tokenizeLowerWords(s string) map[string]struct{} {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	set := make(map[string]struct{}, len(words))
	for _, w := range words {
		set[w] = struct{}{}
	}
	return set
}
