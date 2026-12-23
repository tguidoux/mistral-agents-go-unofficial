// Package orderedjson reads and writes a JSON object of strings in the order of its keys, as Python's dict keeps
// them: encoding/json sorts a map's keys when it writes and forgets their order when it reads.
package orderedjson

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Pair is one key of an object and its string value.
type Pair struct {
	Key   string
	Value string
}

// Marshal writes pairs as one JSON object, its keys in the order of pairs; nil is null.
func Marshal(pairs []Pair) ([]byte, error) {
	if pairs == nil {
		return []byte("null"), nil
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for i, pair := range pairs {
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := json.Marshal(pair.Key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(pair.Value)
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// Unmarshal reads a JSON object of strings, its keys in the order of the document; null is nil. A key that comes
// again keeps its first place and its last value, as a Python dict does.
func Unmarshal(data []byte) ([]Pair, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token == nil {
		return nil, nil
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("expected a JSON object of strings, not %s", describe(token))
	}
	pairs := []Pair{}
	index := map[string]int{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key := token.(string)
		var value string
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		if at, seen := index[key]; seen {
			pairs[at].Value = value
			continue
		}
		index[key] = len(pairs)
		pairs = append(pairs, Pair{Key: key, Value: value})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return pairs, nil
}

func describe(token json.Token) string {
	if delim, ok := token.(json.Delim); ok {
		return fmt.Sprintf("%q", delim.String())
	}
	return fmt.Sprintf("%T", token)
}
