package agents

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// The SDK's unions (content blocks, entries, events, turn states, settings, ...) are sealed interfaces. On the wire
// each value carries a discriminator, such as "type" or "kind"; a value whose discriminator this SDK version does not
// know decodes into the union's Unknown* type, which keeps the raw object and writes it back unchanged.

// marshalTagged marshals v, a struct without the discriminator, as a JSON object that starts with key: tag.
func marshalTagged(key, tag string, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	head, err := json.Marshal(tag)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString(`{"`)
	out.WriteString(key)
	out.WriteString(`":`)
	out.Write(head)
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 2 {
		out.WriteByte(',')
		out.Write(trimmed[1:])
	} else {
		out.WriteByte('}')
	}
	return out.Bytes(), nil
}

// readTag returns the string discriminator key of the JSON object data, and whether the object has one.
func readTag(data []byte, key string) (string, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return "", false, err
	}
	raw, ok := fields[key]
	if !ok || string(raw) == "null" {
		return "", false, nil
	}
	var tag string
	if err := json.Unmarshal(raw, &tag); err != nil {
		return "", false, fmt.Errorf("%s must be a string: %w", key, err)
	}
	return tag, true, nil
}

// rawObject decodes data into a map of its fields.
func rawObject(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	return fields, nil
}

// decodeAs decodes data into a new T.
func decodeAs[T any](data []byte) (*T, error) {
	value := new(T)
	if err := json.Unmarshal(data, value); err != nil {
		return nil, err
	}
	return value, nil
}

// decodeStrict decodes data into v and refuses a field v does not have, as Python's settings models
// (extra="forbid") do: settings must never run with part of them dropped. The keys of ignore, such as a union's
// "kind", are dropped first. A nested value with its own UnmarshalJSON must be strict itself.
func decodeStrict(data []byte, v any, ignore ...string) error {
	if len(ignore) > 0 && string(bytes.TrimSpace(data)) != "null" {
		fields, err := rawObject(data)
		if err != nil {
			return err
		}
		for _, key := range ignore {
			delete(fields, key)
		}
		if data, err = json.Marshal(fields); err != nil {
			return err
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return extraInputsError(err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid character after top-level value")
	}
	return nil
}

// decodeStrictAs decodes data into a new T as decodeStrict does.
func decodeStrictAs[T any](data []byte, ignore ...string) (*T, error) {
	value := new(T)
	if err := decodeStrict(data, value, ignore...); err != nil {
		return nil, err
	}
	return value, nil
}

var unknownFieldError = regexp.MustCompile(`^json: unknown field "(.*)"$`)

// extraInputsError words encoding/json's unknown field error as Python's.
func extraInputsError(err error) error {
	if match := unknownFieldError.FindStringSubmatch(err.Error()); match != nil {
		return sdkErrorf("%s: Extra inputs are not permitted", match[1])
	}
	return err
}

// decodeList decodes a JSON array with decode, element by element.
func decodeList[T any](data []byte, decode func([]byte) (T, error)) ([]T, error) {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil, nil
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, err
	}
	values := make([]T, 0, len(raws))
	for _, raw := range raws {
		value, err := decode(raw)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

// unknownObject is the raw form of a union member this SDK version does not know.
type unknownObject map[string]json.RawMessage

func (u unknownObject) clone() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(u))
	for key, value := range u {
		out[key] = value
	}
	return out
}
