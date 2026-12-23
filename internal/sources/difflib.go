package sources

import "sort"

// similarity is Python difflib.SequenceMatcher(None, a, b).ratio() for strings shorter than its autojunk limit.
func similarity(a, b string) float64 {
	x, y := []rune(a), []rune(b)
	if len(x)+len(y) == 0 {
		return 1
	}
	return 2 * float64(matchingCharacters(x, y)) / float64(len(x)+len(y))
}

// matchingCharacters is the size of SequenceMatcher's matching blocks: the longest common substring, then the
// same on each side of it.
func matchingCharacters(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	bestI, bestJ, bestSize := 0, 0, 0
	lengths := make([]int, len(b)+1)
	for i := range a {
		next := make([]int, len(b)+1)
		for j := range b {
			if a[i] == b[j] {
				k := lengths[j] + 1
				next[j+1] = k
				// The earliest longest match in a, then in b, as find_longest_match keeps.
				if k > bestSize {
					bestI, bestJ, bestSize = i-k+1, j-k+1, k
				}
			}
		}
		lengths = next
	}
	if bestSize == 0 {
		return 0
	}
	return bestSize + matchingCharacters(a[:bestI], b[:bestJ]) +
		matchingCharacters(a[bestI+bestSize:], b[bestJ+bestSize:])
}

// closeMatches is Python difflib.get_close_matches(word, possibilities, n, cutoff).
func closeMatches(word string, possibilities []string, n int, cutoff float64) []string {
	type scored struct {
		score float64
		name  string
	}
	var results []scored
	for _, candidate := range possibilities {
		if score := similarity(candidate, word); score >= cutoff {
			results = append(results, scored{score, candidate})
		}
	}
	// heapq.nlargest on (score, name): the higher score first, then the greater name.
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].score != results[j].score {
			return results[i].score > results[j].score
		}
		return results[i].name > results[j].name
	})
	if len(results) > n {
		results = results[:n]
	}
	out := make([]string, len(results))
	for i, result := range results {
		out[i] = result.name
	}
	return out
}
