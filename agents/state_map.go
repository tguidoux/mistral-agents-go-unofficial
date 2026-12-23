package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
)

// StateMap mirrors Python vibe_agents.sdk.assembly.stateful.StateMap and StatefulRow.call: the saved values of one
// Session's stateful objects (a hook's or a tool's fields), by a key fixed at assembly, which a host keeps across
// turns. A value travels in each activity's input and result and in the Continue-As-New input, so it is bounded:
// MaxSavedValueBytes for one value, MaxSavedTotalBytes for all of them together, both counted as the bytes of
// Python's compact json.dumps. Calls of one key run one at a time.
type StateMap struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
	sizes  map[string]int
	locks  map[string]chan struct{}
}

// The bounds on saved state (Python MAX_VALUE_BYTES and MAX_TOTAL_BYTES).
const (
	MaxSavedValueBytes = 64 * 1024
	MaxSavedTotalBytes = 256 * 1024
)

// polymorphicType is the key under which a saved value names the class it was dumped from.
const polymorphicType = "polymorphic_type"

// SavedStateTooLargeError is a stateful object's saved value, or a Session's saved values together, over their
// limit (Python SavedStateTooLargeError, a ValueError).
type SavedStateTooLargeError struct{ AgentsError }

func (e *SavedStateTooLargeError) Unwrap() error { return &e.AgentsError }

// NewStateMap returns the saved values of a Session, starting with values: a host restoring a Session passes the
// values it saved. Each value is a JSON document; the limits apply to later Set calls only, as in Python.
func NewStateMap(values map[string]json.RawMessage) (*StateMap, error) {
	m := &StateMap{values: map[string]json.RawMessage{}, sizes: map[string]int{}, locks: map[string]chan struct{}{}}
	for key, value := range values {
		canonical, size, err := savedValue(value)
		if err != nil {
			return nil, sdkErrorf("the saved value of %s is not JSON: %v", key, err)
		}
		m.values[key] = canonical
		m.sizes[key] = size
	}
	return m, nil
}

// Get is the value saved under key.
func (m *StateMap) Get(key string) (json.RawMessage, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[key]
	return bytes.Clone(value), ok
}

// Set saves value under key. It returns SavedStateTooLargeError, and keeps the previous value, when the value or all
// the saved values together would exceed their limit.
func (m *StateMap) Set(key string, value json.RawMessage) error {
	canonical, size, err := savedValue(value)
	if err != nil {
		return sdkErrorf("the saved value of %s is not JSON: %v", key, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if size > MaxSavedValueBytes {
		return &SavedStateTooLargeError{AgentsError{Message: fmt.Sprintf("the saved value of %s is %d bytes, over the "+
			"limit of %d bytes for one object; keep its fields small, and anything else in a PrivateAttr",
			savedClassName(key, canonical), size, MaxSavedValueBytes)}}
	}
	total := size
	for other, otherSize := range m.sizes {
		if other != key {
			total += otherSize
		}
	}
	if total > MaxSavedTotalBytes {
		return &SavedStateTooLargeError{AgentsError{Message: fmt.Sprintf("saving %s would make the Session's saved "+
			"values %d bytes, over the limit of %d bytes; keep Hook fields small, and anything else in a PrivateAttr",
			savedClassName(key, canonical), total, MaxSavedTotalBytes)}}
	}
	m.values[key] = canonical
	m.sizes[key] = size
	return nil
}

// Values is a copy of every saved value, by key.
func (m *StateMap) Values() map[string]json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := maps.Clone(m.values)
	for key, value := range out {
		out[key] = bytes.Clone(value)
	}
	return out
}

// Call runs one call of the stateful object under key, one at a time for that key (Python StatefulRow.call): run
// gets the saved value, or initial before the first save, and returns the object's new value, which is saved only
// when run succeeds and the value is within the limits. A failed call leaves the saved value as it was.
func (m *StateMap) Call(ctx context.Context, key string, initial json.RawMessage,
	run func(ctx context.Context, current json.RawMessage) (json.RawMessage, error)) error {
	lock := m.lock(key)
	select {
	case lock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-lock }()
	current, ok := m.Get(key)
	if !ok {
		current = bytes.Clone(initial)
	}
	updated, err := run(ctx, current)
	if err != nil {
		return err
	}
	return m.Set(key, updated)
}

func (m *StateMap) lock(key string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock, ok := m.locks[key]
	if !ok {
		lock = make(chan struct{}, 1)
		m.locks[key] = lock
	}
	return lock
}

// savedValue reads a saved value and returns it as Pydantic writes it, and its size as Python counts it.
func savedValue(value json.RawMessage) (json.RawMessage, int, error) {
	decoded, err := readPyJSON(value)
	if err != nil {
		return nil, 0, err
	}
	var canonical, dumps bytes.Buffer
	writePyJSON(&canonical, decoded)
	writePyDumps(&dumps, decoded)
	return canonical.Bytes(), dumps.Len(), nil
}

// savedClassName names the class a saved value was dumped from, or falls back to its key (Python _class_name).
func savedClassName(key string, value json.RawMessage) string {
	decoded, err := readPyJSON(value)
	if err != nil {
		return key
	}
	object, ok := decoded.(*pyJSONObject)
	if !ok {
		return key
	}
	ref, ok := object.get(polymorphicType)
	if !ok || ref == nil {
		return key
	}
	return refName(ref)
}

// refName is the short name of a class reference: "module:Qualified.Name" or {"origin", "args"} for a generic.
func refName(ref any) string {
	if object, ok := ref.(*pyJSONObject); ok {
		var names []string
		if args, ok := object.values["args"].([]any); ok {
			for _, arg := range args {
				names = append(names, refName(arg))
			}
		}
		return refName(object.values["origin"]) + "[" + strings.Join(names, ", ") + "]"
	}
	var text string
	switch r := ref.(type) {
	case string:
		text = r
	case nil:
		text = "None"
	default:
		var out bytes.Buffer
		writePyJSON(&out, r)
		text = out.String()
	}
	return text[strings.LastIndexByte(text, ':')+1:]
}
