package domain

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// DefaultArtistExceptions lists single-artist names that legitimately contain
// multi-artist separators (commas, "&", "/", "+") and must not be split.
var DefaultArtistExceptions = []string{
	// Library-specific exceptions
	"Black Country, New Road",
	"нееет, ты что",
	"Те Дни Прошли, Их Не Вернуть",
	"Tyler, The Creator",
	"Grover Washington, Jr.",
	"Joey Valence & Brae",
	"The Mamas & The Papas",
	"John + Jane Q. Public",
	// Well-known global exceptions
	"Earth, Wind & Fire",
	"Crosby, Stills, Nash & Young",
	"Emerson, Lake & Palmer",
	"Peter, Paul and Mary",
	"Blood, Sweat & Tears",
	"Simon & Garfunkel",
	"Hall & Oates",
	"Daryl Hall & John Oates",
	"Mumford & Sons",
	"Florence + The Machine",
	"Florence and the Machine",
	"Above & Beyond",
	"Chase & Status",
	"AC/DC",
	"K/DA",
	"Run-D.M.C.",
	"Nick Cave & The Bad Seeds",
	"King Gizzard & The Lizard Wizard",
	"Bob Marley & The Wailers",
	"Echo & The Bunnymen",
	"Sly & The Family Stone",
	"Kool & The Gang",
	"Iggy & The Stooges",
	"Bruce Springsteen & The E Street Band",
	"Tom Petty and the Heartbreakers",
	"Gladys Knight & the Pips",
	"KC & The Sunshine Band",
}

var (
	bracketFeatRe = regexp.MustCompile(`(?i)[\(\[]\s*(?:feat\.?|ft\.?|featuring|при\s+уч\.?|при\s+участии|п\.у\.?)\s+([^\)\]]+)[\)\]]`)
	inlineFeatRe  = regexp.MustCompile(`(?i)\s+(?:feat\.?|ft\.?|featuring|при\s+уч\.?|при\s+участии|п\.у\.?)\s+`)
	// Comma splits with or without whitespace (fixes "ежемесячные,щёголь").
	// "&" and "x"/"×" require surrounding spaces so "Young P&H", "Charli XCX", "The xx", "Vs94ski" stay intact.
	multiArtistSepRe = regexp.MustCompile(`\s*,\s*|\s*;\s*|\s*/\s*|\s+&\s+|\s+[x×]\s+`)
)

func isArtistBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', ',', ';', '/', '(', ')', '[', ']', '&':
		return true
	default:
		return false
	}
}

func isValidExceptionBoundary(s string, start, end int) bool {
	leftOK := start == 0 || isArtistBoundary(s[start-1])
	rightOK := end == len(s) || isArtistBoundary(s[end])
	return leftOK && rightOK
}

// ParseArtists splits a raw artist string into individual artist names while
// preserving protected names from DefaultArtistExceptions and extraExceptions.
// Returns nil for empty input.
func ParseArtists(raw string, extraExceptions []string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}

	// Merge, deduplicate, and sort exceptions longest-first.
	seenEx := make(map[string]struct{}, len(DefaultArtistExceptions)+len(extraExceptions))
	exceptions := make([]string, 0, len(DefaultArtistExceptions)+len(extraExceptions))
	for _, list := range [][]string{DefaultArtistExceptions, extraExceptions} {
		for _, ex := range list {
			trimmed := strings.TrimSpace(ex)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, ok := seenEx[key]; ok {
				continue
			}
			seenEx[key] = struct{}{}
			exceptions = append(exceptions, trimmed)
		}
	}
	sort.Slice(exceptions, func(i, j int) bool {
		return len([]rune(exceptions[i])) > len([]rune(exceptions[j]))
	})

	// Replace exception occurrences with placeholders using case-insensitive matching.
	placeholders := make(map[string]string)
	phIdx := 0
	for _, ex := range exceptions {
		exLower := strings.ToLower(ex)
		for {
			sLower := strings.ToLower(s)
			pos := strings.Index(sLower, exLower)
			if pos < 0 {
				break
			}
			// Find a match respecting boundaries.
			searchFrom := 0
			matchedPos := -1
			for searchFrom < len(sLower) {
				idx := strings.Index(sLower[searchFrom:], exLower)
				if idx < 0 {
					break
				}
				absStart := searchFrom + idx
				absEnd := absStart + len(exLower)
				// Only match safely when byte lengths align for ASCII/matching runes.
				if absEnd <= len(s) && isValidExceptionBoundary(s, absStart, absEnd) {
					matchedPos = absStart
					break
				}
				searchFrom = absStart + 1
			}
			if matchedPos < 0 {
				break
			}
			token := fmt.Sprintf("\x00EX%d\x00", phIdx)
			phIdx++
			endPos := matchedPos + len(exLower)
			// Preserve original slice casing when lengths match; otherwise use canonical exception string.
			orig := s[matchedPos:endPos]
			if strings.EqualFold(orig, ex) {
				placeholders[token] = orig
			} else {
				placeholders[token] = ex
			}
			s = s[:matchedPos] + token + s[endPos:]
		}
	}

	// Extract parenthesized/bracketed feature blocks and append them so guest artists are kept.
	var featParts []string
	s = bracketFeatRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := bracketFeatRe.FindStringSubmatch(m)
		if len(sub) > 1 && strings.TrimSpace(sub[1]) != "" {
			featParts = append(featParts, strings.TrimSpace(sub[1]))
		}
		return " "
	})
	if len(featParts) > 0 {
		s = strings.TrimSpace(s) + ", " + strings.Join(featParts, ", ")
	}

	// Expand inline feat. / ft. / featuring / при уч. markers into commas.
	s = inlineFeatRe.ReplaceAllString(s, ", ")

	// Split on separators.
	rawParts := multiArtistSepRe.Split(s, -1)
	out := make([]string, 0, len(rawParts))
	seen := make(map[string]struct{}, len(rawParts))

	for _, part := range rawParts {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		for tok, val := range placeholders {
			if strings.Contains(p, tok) {
				p = strings.ReplaceAll(p, tok, val)
			}
		}
		p = strings.Trim(p, " \t\r\n,;/")
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

// TrackArtists returns the explicit Artists slice on t when present, or falls
// back to parsing t.Artist with DefaultArtistExceptions and extraExceptions.
// Always returns at least one element ("Unknown Artist" if empty).
func TrackArtists(t Track, extraExceptions []string) []string {
	if len(t.Artists) > 0 {
		out := make([]string, 0, len(t.Artists))
		seen := make(map[string]struct{}, len(t.Artists))
		for _, a := range t.Artists {
			trimmed := strings.TrimSpace(a)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, trimmed)
		}
		if len(out) > 0 {
			return out
		}
	}
	parsed := ParseArtists(t.Artist, extraExceptions)
	if len(parsed) == 0 {
		return []string{"Unknown Artist"}
	}
	return parsed
}

// FormatDisplayArtist joins artist names for display when a raw string is absent.
func FormatDisplayArtist(artists []string) string {
	cleaned := make([]string, 0, len(artists))
	for _, a := range artists {
		if t := strings.TrimSpace(a); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	if len(cleaned) == 0 {
		return "Unknown Artist"
	}
	return strings.Join(cleaned, ", ")
}
