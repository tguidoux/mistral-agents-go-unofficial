package agents

import (
	"cmp"
	"slices"
	"strings"
)

func cutDot(value string) (string, string, bool) { return strings.Cut(value, ".") }

func splitDots(value string) []string { return strings.Split(value, ".") }

func containsRune(value string, r rune) bool { return strings.ContainsRune(value, r) }

func allIdentifiers(parts []string) bool {
	for _, part := range parts {
		if !isProgrammaticIdentifier(part) {
			return false
		}
	}
	return true
}

func sortedKeys[K cmp.Ordered, V any](values map[K]V) []K {
	keys := make([]K, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
