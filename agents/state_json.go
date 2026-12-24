package agents

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The JSON of a State as Python writes it: Pydantic's model_dump_json keeps the order of an object's keys (a key
// that comes again keeps its first place and its last value, as a dict does), writes compact JSON without escaping
// non-ASCII or HTML characters, writes an integer as it was read and a float in its shortest form (with ".0" when
// it has no fraction, in exponent form below 1e-5 and from 1e16), and writes a float that is not finite as null.

// pyJSONObject is a JSON object that keeps the order of its keys.
type pyJSONObject struct {
	keys   []string
	values map[string]any
}

func (o *pyJSONObject) get(key string) (any, bool) {
	value, ok := o.values[key]
	return value, ok
}

func (o *pyJSONObject) set(key string, value any) {
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func newPyJSONObject() *pyJSONObject { return &pyJSONObject{values: map[string]any{}} }

// pyJSONNumber is a number as Python reads it: an integer of any size, or a float.
type pyJSONNumber struct {
	// literal is the number as Pydantic writes it.
	literal string
	isFloat bool
	float   float64
}

// readPyJSON reads one JSON value into nil, bool, string, pyJSONNumber, []any or *pyJSONObject.
func readPyJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := readPyJSONValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid character after top-level value")
	}
	return value, nil
}

func readPyJSONValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		switch t {
		case '{':
			object := newPyJSONObject()
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				value, err := readPyJSONValue(decoder)
				if err != nil {
					return nil, err
				}
				object.set(keyToken.(string), value)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return object, nil
		case '[':
			items := []any{}
			for decoder.More() {
				item, err := readPyJSONValue(decoder)
				if err != nil {
					return nil, err
				}
				items = append(items, item)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return items, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	case json.Number:
		return pyNumber(string(t)), nil
	default:
		return t, nil
	}
}

// pyNumber reads a JSON number literal as Python does: an integer when it has no fraction and no exponent.
func pyNumber(literal string) pyJSONNumber {
	if !strings.ContainsAny(literal, ".eE") {
		if strings.Trim(literal, "-0") == "" {
			return pyJSONNumber{literal: "0"}
		}
		return pyJSONNumber{literal: literal}
	}
	// A literal beyond the float range reads as an infinity, as Python's float() reads it.
	value, _ := strconv.ParseFloat(literal, 64)
	return pyJSONNumber{literal: pydanticFloat(value), isFloat: true, float: value}
}

// pydanticFloat writes a float as Pydantic's JSON serializer does.
func pydanticFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	scientific := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponentText, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(exponentText)
	if exponent < -5 || exponent >= 16 {
		sign := "+"
		if exponent < 0 {
			sign = "-"
			exponent = -exponent
		}
		return mantissa + "e" + sign + strconv.Itoa(exponent)
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// dumpsFloat writes a float as json.dumps does.
func dumpsFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return pyfmt.FloatRepr(f)
}

// writePyJSON writes value as Pydantic's model_dump_json does.
func writePyJSON(out *bytes.Buffer, value any) { writeJSONValue(out, value, false) }

// writePyDumps writes value as Python's json.dumps(value, separators=(",", ":"), ensure_ascii=False) does: as
// Pydantic does, but a float as its repr, and a float that is not finite as NaN or Infinity.
func writePyDumps(out *bytes.Buffer, value any) { writeJSONValue(out, value, true) }

func writeJSONValue(out *bytes.Buffer, value any, dumps bool) {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case string:
		writePyJSONString(out, v)
	case pyJSONNumber:
		if dumps && v.isFloat {
			out.WriteString(dumpsFloat(v.float))
		} else {
			out.WriteString(v.literal)
		}
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			writeJSONValue(out, item, dumps)
		}
		out.WriteByte(']')
	case *pyJSONObject:
		out.WriteByte('{')
		for i, key := range v.keys {
			if i > 0 {
				out.WriteByte(',')
			}
			writePyJSONString(out, key)
			out.WriteByte(':')
			writeJSONValue(out, v.values[key], dumps)
		}
		out.WriteByte('}')
	}
}

func writePyJSONString(out *bytes.Buffer, s string) {
	out.WriteByte('"')
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == '"':
			out.WriteString(`\"`)
		case r == '\\':
			out.WriteString(`\\`)
		case r == '\b':
			out.WriteString(`\b`)
		case r == '\f':
			out.WriteString(`\f`)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(out, `\u%04x`, r)
		default:
			out.WriteString(s[:size])
		}
		s = s[size:]
	}
	out.WriteByte('"')
}

// canonicalPyJSON reads data and writes it back as Pydantic writes it.
func canonicalPyJSON(data []byte) (json.RawMessage, any, error) {
	value, err := readPyJSON(data)
	if err != nil {
		return nil, nil, err
	}
	var out bytes.Buffer
	writePyJSON(&out, value)
	return out.Bytes(), value, nil
}

// samePyJSON compares two values as Python compares them: an object by its keys whatever their order, and a
// number by its value, so that 1 equals 1.0.
func samePyJSON(a, b any) bool {
	switch x := a.(type) {
	case *pyJSONObject:
		y, ok := b.(*pyJSONObject)
		if !ok || len(x.keys) != len(y.keys) {
			return false
		}
		for _, key := range x.keys {
			other, ok := y.values[key]
			if !ok || !samePyJSON(x.values[key], other) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !samePyJSON(x[i], y[i]) {
				return false
			}
		}
		return true
	case pyJSONNumber:
		y, ok := b.(pyJSONNumber)
		if !ok {
			return false
		}
		return sameNumber(x, y)
	default:
		return a == b
	}
}

func sameNumber(a, b pyJSONNumber) bool {
	if a.isFloat && (math.IsNaN(a.float) || math.IsInf(a.float, 0)) ||
		b.isFloat && (math.IsNaN(b.float) || math.IsInf(b.float, 0)) {
		return a.isFloat && b.isFloat && a.float == b.float
	}
	x, ok := numberRat(a)
	if !ok {
		return false
	}
	y, ok := numberRat(b)
	return ok && x.Cmp(y) == 0
}

func numberRat(n pyJSONNumber) (*big.Rat, bool) {
	if n.isFloat {
		return new(big.Rat).SetFloat64(n.float), true
	}
	return new(big.Rat).SetString(n.literal)
}
