package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// jsonNode is a parsed JSON value that keeps the order of object members. search_tool_functions needs it twice:
// the Python harness reports the first invalid argument in the order the model wrote them, and it declares the
// properties of a tool's schema in the order the schema lists them.
type jsonNode struct {
	kind   jsonKind
	keys   []string    // object member names, in order
	values []*jsonNode // object member values, or array items
	text   string      // a string's value, or a number's literal
	truth  bool
}

type jsonKind int

const (
	jsonNull jsonKind = iota
	jsonBool
	jsonNumber
	jsonString
	jsonArray
	jsonObject
)

// parseJSONNode parses data, keeping the order of object members.
func parseJSONNode(data []byte) (*jsonNode, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	node, err := decodeJSONNode(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err == nil {
		return nil, fmt.Errorf("trailing data after the JSON value")
	}
	return node, nil
}

func decodeJSONNode(decoder *json.Decoder) (*jsonNode, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch value := token.(type) {
	case nil:
		return &jsonNode{kind: jsonNull}, nil
	case bool:
		return &jsonNode{kind: jsonBool, truth: value}, nil
	case json.Number:
		return &jsonNode{kind: jsonNumber, text: value.String()}, nil
	case string:
		return &jsonNode{kind: jsonString, text: value}, nil
	case json.Delim:
		node := &jsonNode{kind: jsonArray}
		if value == '{' {
			node.kind = jsonObject
		}
		for decoder.More() {
			if node.kind == jsonObject {
				key, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				node.keys = append(node.keys, key.(string))
			}
			item, err := decodeJSONNode(decoder)
			if err != nil {
				return nil, err
			}
			node.values = append(node.values, item)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return node, nil
	}
	return nil, fmt.Errorf("unexpected JSON token %v", token)
}

// get is the value of an object's member key (the last one when the key repeats), or nil.
func (n *jsonNode) get(key string) *jsonNode {
	if n == nil || n.kind != jsonObject {
		return nil
	}
	for i := len(n.keys) - 1; i >= 0; i-- {
		if n.keys[i] == key {
			return n.values[i]
		}
	}
	return nil
}

// stringValue is the node's string, or "" for any other kind.
func (n *jsonNode) stringValue() string {
	if n == nil || n.kind != jsonString {
		return ""
	}
	return n.text
}

// compact writes the node as the harness core's serde_json does: compact, members in order, non-ASCII characters
// as they are, and numbers as pythonJSONNumber formats them.
func (n *jsonNode) compact() string {
	var b strings.Builder
	n.writeCompact(&b)
	return b.String()
}

func (n *jsonNode) writeCompact(b *strings.Builder) {
	switch n.kind {
	case jsonNull:
		b.WriteString("null")
	case jsonBool:
		b.WriteString(strconv.FormatBool(n.truth))
	case jsonNumber:
		b.WriteString(pythonJSONNumber(n.text))
	case jsonString:
		writeJSONString(b, n.text)
	case jsonArray:
		b.WriteByte('[')
		for i, item := range n.values {
			if i > 0 {
				b.WriteByte(',')
			}
			item.writeCompact(b)
		}
		b.WriteByte(']')
	case jsonObject:
		b.WriteByte('{')
		for i, key := range n.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, key)
			b.WriteByte(':')
			n.values[i].writeCompact(b)
		}
		b.WriteByte('}')
	}
}

// writeJSONString quotes s as serde_json does: only quotes, backslashes and control characters are escaped.
func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// pythonJSONNumber formats a JSON number literal as the harness core prints it (in validation errors, enum members
// and JSDoc tags): an integer that fits 64 bits stays an integer; anything else is a float in Python's repr
// style, except that the exponent has no zero padding and switches to scientific notation below 1e-5.
func pythonJSONNumber(literal string) string {
	if !strings.ContainsAny(literal, ".eE") {
		if value, ok := new(big.Int).SetString(literal, 10); ok &&
			value.Cmp(big.NewInt(math.MinInt64)) >= 0 && value.Cmp(new(big.Int).SetUint64(math.MaxUint64)) <= 0 {
			return value.String()
		}
	}
	f, err := strconv.ParseFloat(literal, 64)
	if err != nil {
		return literal
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return "null"
	}
	scientific := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponentText, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(exponentText)
	if exponent < -5 || exponent >= 16 {
		sign := "+"
		if exponent < 0 {
			sign, exponent = "-", -exponent
		}
		return mantissa + "e" + sign + strconv.Itoa(exponent)
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}
