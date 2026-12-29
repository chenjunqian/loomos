package renderer

import (
	"sort"
	"strings"
	"unicode"
)

type fuzzyCandidate struct {
	item  any
	score float64
}

func isFuzzyBoundary(r rune) bool {
	return unicode.IsSpace(r) || r == '-' || r == '_' || r == '.' || r == '/' || r == ':'
}

func scoreFuzzyPositions(text []rune, positions []int) float64 {
	score := 0.0
	lastMatch := -1
	consecutive := 0
	for _, i := range positions {
		if lastMatch == i-1 {
			consecutive++
			score -= float64(consecutive) * 5
		} else {
			consecutive = 0
			if lastMatch >= 0 {
				score += float64(i-lastMatch-1) * 2
			}
		}
		if i == 0 || isFuzzyBoundary(text[i-1]) {
			score -= 10
		}
		score += float64(i) * 0.1
		lastMatch = i
	}
	return score
}

func alignFuzzyFrom(query, text []rune, start int, positions []int) ([]int, bool) {
	positions = positions[:0]
	next := start
	for _, ch := range query {
		found := -1
		for i := next; i < len(text); i++ {
			if text[i] == ch {
				found = i
				break
			}
		}
		if found < 0 {
			return positions, false
		}
		positions = append(positions, found)
		next = found + 1
	}
	return positions, true
}

func runeIndexFrom(haystack, needle []rune, start int) int {
	if len(needle) == 0 {
		return start
	}
	if start < 0 {
		start = 0
	}
	limit := len(haystack) - len(needle)
	for i := start; i <= limit; i++ {
		ok := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func fuzzyAnchor(query []rune) []rune {
	if len(query) >= 2 {
		isLetter := func(r rune) bool { return r >= 'a' && r <= 'z' }
		isDigit := func(r rune) bool { return r >= '0' && r <= '9' }
		if isLetter(query[0]) && isLetter(query[1]) {
			end := 2
			for end < len(query) && isLetter(query[end]) {
				end++
			}
			return query[:end]
		}
		if isDigit(query[0]) && isDigit(query[1]) {
			end := 2
			for end < len(query) && isDigit(query[end]) {
				end++
			}
			return query[:end]
		}
	}
	return query
}

func runesEqual(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func matchFuzzyQuery(query, text []rune) (bool, float64) {
	if len(query) == 0 {
		return true, 0
	}
	if len(query) > len(text) {
		return false, 0
	}
	positions := make([]int, 0, len(query))
	var ok bool
	positions, ok = alignFuzzyFrom(query, text, 0, positions)
	if !ok {
		return false, 0
	}
	best := scoreFuzzyPositions(text, positions)
	anchor := fuzzyAnchor(query)
	firstPos := positions[0]
	for start := runeIndexFrom(text, anchor, firstPos+1); start >= 0; start = runeIndexFrom(text, anchor, start+1) {
		positions, ok = alignFuzzyFrom(query, text, start, positions)
		if !ok {
			break
		}
		if s := scoreFuzzyPositions(text, positions); s < best {
			best = s
		}
	}
	if runesEqual(query, text) {
		best -= 100
	}
	return true, best
}

func swapAlphaDigitRunes(query []rune) ([]rune, bool) {
	if len(query) < 2 {
		return nil, false
	}
	isLetter := func(r rune) bool { return r >= 'a' && r <= 'z' }
	isDigit := func(r rune) bool { return r >= '0' && r <= '9' }
	var first func(rune) bool
	var second func(rune) bool
	if isLetter(query[0]) {
		first, second = isLetter, isDigit
	} else if isDigit(query[0]) {
		first, second = isDigit, isLetter
	} else {
		return nil, false
	}
	split := 0
	for split < len(query) && first(query[split]) {
		split++
	}
	if split == 0 || split == len(query) {
		return nil, false
	}
	for i := split; i < len(query); i++ {
		if !second(query[i]) {
			return nil, false
		}
	}
	out := make([]rune, len(query))
	n := copy(out, query[split:])
	copy(out[n:], query[:split])
	return out, true
}

// fuzzyMatch matches query against text using Pi Coding Agent's fuzzy scoring
// (lower score = better match).
func fuzzyMatch(query, text string) (bool, float64) {
	q := []rune(strings.ToLower(query))
	t := []rune(strings.ToLower(text))
	matched, score := matchFuzzyQuery(q, t)
	swapped, canSwap := swapAlphaDigitRunes(q)
	if !canSwap {
		return matched, score
	}
	swapMatched, swapScore := matchFuzzyQuery(swapped, t)
	if !swapMatched {
		return matched, score
	}
	swapScore += 5
	if matched && score <= swapScore {
		return matched, score
	}
	return true, swapScore
}

func splitFuzzyTokens(query string) []string {
	return strings.FieldsFunc(query, func(r rune) bool {
		return unicode.IsSpace(r) || r == '/'
	})
}

func scoreFuzzyTokens(tokens []string, text string) (bool, float64) {
	total := 0.0
	for _, tok := range tokens {
		ok, s := fuzzyMatch(tok, text)
		if !ok {
			return false, 0
		}
		total += s
	}
	return true, total
}

// fuzzyFilterItems filters and ranks items using two-pass fuzzy matching:
//  1. Match against primaryField (falling back to fallbackField when primary is
//     empty). Leading "/" is stripped from both query and field values.
//  2. When fallbackField is set, append items not matched in (1) whose
//     fallbackField value matches.
func fuzzyFilterItems(items []any, primaryField, fallbackField, rawQuery string) []any {
	if len(items) == 0 {
		return []any{}
	}
	query := strings.TrimLeft(strings.TrimSpace(rawQuery), "/")
	if query == "" {
		return items
	}
	tokens := splitFuzzyTokens(query)
	if len(tokens) == 0 {
		return items
	}

	fieldVal := func(item any, field string) string {
		if field == "" {
			return ""
		}
		if v, ok := lookupField(item, field); ok {
			return strings.TrimPrefix(strings.TrimSpace(stringify(v)), "/")
		}
		return ""
	}

	primaries := make([]string, len(items))
	fallbacks := make([]string, len(items))
	matched := make([]bool, len(items))
	primaryMatches := make([]fuzzyCandidate, 0, len(items))
	for i, item := range items {
		fallback := fieldVal(item, fallbackField)
		primary := fieldVal(item, primaryField)
		if primaryField == "" {
			primary = strings.TrimPrefix(strings.TrimSpace(stringify(item)), "/")
		} else if primary == "" {
			primary = fallback
		}
		primaries[i] = primary
		fallbacks[i] = fallback
		if ok, score := scoreFuzzyTokens(tokens, primary); ok {
			matched[i] = true
			primaryMatches = append(primaryMatches, fuzzyCandidate{item: item, score: score})
		}
	}
	sort.SliceStable(primaryMatches, func(i, j int) bool {
		return primaryMatches[i].score < primaryMatches[j].score
	})

	fallbackMatches := make([]fuzzyCandidate, 0)
	if fallbackField != "" {
		for i, item := range items {
			if matched[i] || fallbacks[i] == "" || fallbacks[i] == primaries[i] {
				continue
			}
			if ok, score := scoreFuzzyTokens(tokens, fallbacks[i]); ok {
				fallbackMatches = append(fallbackMatches, fuzzyCandidate{item: item, score: score})
			}
		}
		sort.SliceStable(fallbackMatches, func(i, j int) bool {
			return fallbackMatches[i].score < fallbackMatches[j].score
		})
	}

	out := make([]any, 0, len(primaryMatches)+len(fallbackMatches))
	for _, c := range primaryMatches {
		out = append(out, c.item)
	}
	for _, c := range fallbackMatches {
		out = append(out, c.item)
	}
	return out
}
