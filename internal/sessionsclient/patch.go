package sessionsclient

import (
	"strconv"
	"strings"
)

// The JSON patch of a history entry (Python rendered_session_v1.apply_patch): remove, append, add and replace.
// move, copy and test are in the protocol union but the producer does not emit them; treating them as invalid
// keeps a silent no-op from looking like a clean apply.

// ApplyPatch applies one patch to document, an entry decoded as JSON, and reports whether it applied.
func ApplyPatch(document map[string]any, patch map[string]any) bool {
	tokens, ok := pointerTokens(stringValue(patch["path"]))
	if !ok {
		return false
	}
	// Walk down to the container of the member the last token names, keeping the way back: a list that
	// grows or shrinks is a new slice, which its own container must be given back.
	var parents []any
	var keys []string
	var current any = document
	for _, token := range tokens[:len(tokens)-1] {
		var next any
		var exists bool
		switch container := current.(type) {
		case map[string]any:
			next, exists = container[token]
		case []any:
			index, valid := listIndex(token, len(container), false)
			if valid {
				next, exists = container[index], true
			}
		default:
			return false
		}
		if !exists {
			return false
		}
		parents = append(parents, current)
		keys = append(keys, token)
		current = next
	}
	token := tokens[len(tokens)-1]
	var replaced any
	var changed bool
	switch stringValue(patch["op"]) {
	case "remove":
		replaced, changed = removeValue(current, token)
	case "append":
		value, isString := patch["value"].(string)
		if !isString {
			return false
		}
		replaced, changed = appendValue(current, token, value)
	case "add", "replace":
		replaced, changed = setValue(current, token, patch["value"], stringValue(patch["op"]) == "add")
	default:
		return false
	}
	if !changed {
		return false
	}
	// Give a changed list back to its container, up to the document.
	for i := len(parents) - 1; i >= 0 && replaced != nil; i-- {
		switch container := parents[i].(type) {
		case map[string]any:
			container[keys[i]] = replaced
			replaced = nil
		case []any:
			index, _ := listIndex(keys[i], len(container), false)
			container[index] = replaced
			replaced = nil
		}
	}
	return true
}

func pointerTokens(path string) ([]string, bool) {
	if !strings.HasPrefix(path, "/") {
		return nil, false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
	}
	return parts, true
}

func listIndex(token string, length int, allowEnd bool) (int, bool) {
	if token == "-" && allowEnd {
		return length, true
	}
	index, err := strconv.Atoi(token)
	if err != nil || index < 0 || index > length || (index == length && !allowEnd) {
		return 0, false
	}
	return index, true
}

// setValue sets token in parent. It returns the container to give back when a list grew, else nil.
func setValue(parent any, token string, value any, allowInsert bool) (any, bool) {
	switch container := parent.(type) {
	case map[string]any:
		if !allowInsert {
			if _, ok := container[token]; !ok {
				return nil, false
			}
		}
		container[token] = value
		return nil, true
	case []any:
		index, ok := listIndex(token, len(container), allowInsert)
		if !ok {
			return nil, false
		}
		if !allowInsert {
			container[index] = value
			return nil, true
		}
		grown := make([]any, 0, len(container)+1)
		grown = append(grown, container[:index]...)
		grown = append(grown, value)
		grown = append(grown, container[index:]...)
		return grown, true
	}
	return nil, false
}

// removeValue removes token from parent. It returns the container to give back when a list shrank, else nil.
func removeValue(parent any, token string) (any, bool) {
	switch container := parent.(type) {
	case map[string]any:
		if _, ok := container[token]; !ok {
			return nil, false
		}
		delete(container, token)
		return nil, true
	case []any:
		index, ok := listIndex(token, len(container), false)
		if !ok {
			return nil, false
		}
		shrunk := make([]any, 0, len(container)-1)
		shrunk = append(shrunk, container[:index]...)
		shrunk = append(shrunk, container[index+1:]...)
		return shrunk, true
	}
	return nil, false
}

// appendValue appends value to the string token names in parent.
func appendValue(parent any, token, value string) (any, bool) {
	switch container := parent.(type) {
	case map[string]any:
		current, ok := container[token].(string)
		if !ok {
			return nil, false
		}
		container[token] = current + value
		return nil, true
	case []any:
		index, ok := listIndex(token, len(container), false)
		if !ok {
			return nil, false
		}
		current, ok := container[index].(string)
		if !ok {
			return nil, false
		}
		container[index] = current + value
		return nil, true
	}
	return nil, false
}
