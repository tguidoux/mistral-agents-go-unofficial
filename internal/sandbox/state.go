package sandbox

import (
	"encoding/json"
	"fmt"
)

// State reads typed values out of a runtime's state, which a resumed session restores from.
type State map[string]json.RawMessage

// String returns the string at key, or "".
func (s State) String(key string) string {
	var value string
	_ = json.Unmarshal(s[key], &value)
	return value
}

// Int returns the int at key, or 0.
func (s State) Int(key string) int {
	var value int
	_ = json.Unmarshal(s[key], &value)
	return value
}

// Bool returns the bool at key, or false.
func (s State) Bool(key string) bool {
	var value bool
	_ = json.Unmarshal(s[key], &value)
	return value
}

// Strings returns the list of strings at key.
func (s State) Strings(key string) []string {
	var values []string
	_ = json.Unmarshal(s[key], &values)
	return values
}

// StringMap returns the string map at key.
func (s State) StringMap(key string) map[string]string {
	values := map[string]string{}
	_ = json.Unmarshal(s[key], &values)
	return values
}

// Set stores value under key; a nil state becomes an empty one.
func (s *State) Set(key string, value any) {
	encoded, err := json.Marshal(value)
	if err != nil {
		encoded = []byte("null")
	}
	if *s == nil {
		*s = State{}
	}
	(*s)[key] = encoded
}

// Clone returns a copy.
func (s State) Clone() State {
	out := make(State, len(s))
	for key, value := range s {
		out[key] = value
	}
	return out
}

// Raw encodes value as JSON.
func Raw(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}

// DecodeState decodes a state a session saved.
func DecodeState(raw map[string]json.RawMessage) (State, error) {
	out := make(State, len(raw))
	for key, value := range raw {
		if !json.Valid(value) {
			return nil, fmt.Errorf("sandbox state %q is not JSON", key)
		}
		out[key] = value
	}
	return out, nil
}
