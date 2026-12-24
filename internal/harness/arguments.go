package harness

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// The harness core checks a built-in function's arguments with jsonschema-rs and reports the first error in its
// words. checkArguments does the same for the object schemas of the built-in functions: the type first, then the
// schema's keywords in order, where properties and additionalProperties: false are one check that walks the
// arguments in the order they were written.

// checkArguments is the first issue of arguments against schema, or false when they match.
func checkArguments(schema, arguments *jsonNode) (argumentIssue, bool) {
	if issue, failed := checkType(schema, arguments, "", "#"); failed {
		return issue, true
	}
	if arguments.kind != jsonObject {
		return argumentIssue{}, false
	}
	closed := schema.get("additionalProperties")
	exclusive := closed != nil && closed.kind == jsonBool && !closed.truth
	for _, keyword := range schema.keys {
		switch keyword {
		case "required":
			for _, name := range schema.get("required").values {
				if arguments.get(name.text) == nil {
					return argumentIssue{SchemaPath: "#/required", Keyword: "required",
						Params:  json.RawMessage(mustJSON(map[string]string{"missingProperty": name.text})),
						Message: "must have required property '" + name.text + "'",
						text:    quoteJSON(name.text) + " is a required property"}, true
				}
			}
		case "properties":
			if exclusive {
				continue
			}
			if issue, failed := checkProperties(schema, arguments, false); failed {
				return issue, true
			}
		case "additionalProperties":
			if !exclusive {
				continue
			}
			if issue, failed := checkProperties(schema, arguments, true); failed {
				return issue, true
			}
		}
	}
	return argumentIssue{}, false
}

// checkProperties checks the arguments in the order they were written: each against its property's schema, and,
// when the schema is closed, the first one it does not declare.
func checkProperties(schema, arguments *jsonNode, closed bool) (argumentIssue, bool) {
	properties := schema.get("properties")
	for i, key := range arguments.keys {
		property := properties.get(key)
		if property == nil {
			if closed {
				return additionalPropertyIssue(key, properties.keys), true
			}
			continue
		}
		if issue, failed := checkValue(property, arguments.values[i], "/"+key, "#/properties/"+key); failed {
			return issue, true
		}
	}
	return argumentIssue{}, false
}

// additionalPropertyIssue is the error of an argument a closed schema does not declare.
func additionalPropertyIssue(key string, allowed []string) argumentIssue {
	return argumentIssue{SchemaPath: "#/additionalProperties", Keyword: "additionalProperties",
		Params:  json.RawMessage(mustJSON(map[string]string{"additionalProperty": key})),
		Message: "must NOT have additional properties", text: unexpectedFields([]string{key}, allowed)}
}

// unexpectedFields is jsonschema-rs's additionalProperties error, with the harness core's list of allowed fields.
func unexpectedFields(keys, allowed []string) string {
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = "'" + key + "'"
	}
	verb := "was"
	if len(keys) > 1 {
		verb = "were"
	}
	text := fmt.Sprintf("Additional properties are not allowed (%s %s unexpected)", strings.Join(quoted, ", "), verb)
	if len(allowed) > 0 {
		text += ". Allowed fields: " + strings.Join(allowed, ", ") + "."
	}
	return text
}

// checkValue checks one value against a property's schema: its type, then its length or bounds.
func checkValue(schema, value *jsonNode, path, schemaPath string) (argumentIssue, bool) {
	if issue, failed := checkType(schema, value, path, schemaPath); failed {
		return issue, true
	}
	for _, keyword := range schema.keys {
		limit := schema.get(keyword)
		switch keyword {
		case "minLength":
			if value.kind != jsonString || len([]rune(value.text)) >= int(numberValue(limit)) {
				continue
			}
			unit := "character"
			if limit.text != "1" {
				unit += "s"
			}
			return argumentIssue{InstancePath: path, SchemaPath: schemaPath + "/minLength", Keyword: "minLength",
				Params:  json.RawMessage(`{"limit":` + limit.text + `}`),
				Message: "must NOT have fewer than " + limit.text + " characters",
				text:    "at " + path + ": " + value.compact() + " is shorter than " + limit.text + " " + unit}, true
		case "minimum", "maximum":
			if value.kind != jsonNumber {
				continue
			}
			comparison, words, beyond := ">=", "less than the minimum of", -1
			if keyword == "maximum" {
				comparison, words, beyond = "<=", "greater than the maximum of", 1
			}
			if compareNumbers(value.text, limit.text) != beyond {
				continue
			}
			return argumentIssue{InstancePath: path, SchemaPath: schemaPath + "/" + keyword, Keyword: keyword,
				Params:  json.RawMessage(fmt.Sprintf(`{"comparison":%q,"limit":%s}`, comparison, limit.text)),
				Message: "must be " + comparison + " " + limit.text,
				text:    "at " + path + ": " + value.compact() + " is " + words + " " + limit.text}, true
		}
	}
	return argumentIssue{}, false
}

// checkType is the error of a value that is none of the schema's types.
func checkType(schema, value *jsonNode, path, schemaPath string) (argumentIssue, bool) {
	kind := schema.get("type")
	if kind == nil {
		return argumentIssue{}, false
	}
	var types []string
	if kind.kind == jsonArray {
		for _, item := range kind.values {
			types = append(types, item.text)
		}
	} else {
		types = []string{kind.text}
	}
	for _, want := range types {
		if valueIsType(value, want) {
			return argumentIssue{}, false
		}
	}
	text := value.compact() + ` is not of type "` + types[0] + `"`
	params := json.RawMessage(mustJSON(map[string]string{"type": types[0]}))
	if len(types) > 1 {
		quoted := make([]string, len(types))
		for i, want := range types {
			quoted[i] = `"` + want + `"`
		}
		text = value.compact() + " is not of types " + strings.Join(quoted, ", ")
		params = json.RawMessage(mustJSON(map[string][]string{"type": types}))
	}
	if path != "" {
		text = "at " + path + ": " + text
	}
	return argumentIssue{InstancePath: path, SchemaPath: schemaPath + "/type", Keyword: "type", Params: params,
		Message: "must be " + strings.Join(types, ","), text: text}, true
}

// valueIsType reports whether value is of the JSON Schema type want: an integer is any number without a fraction.
func valueIsType(value *jsonNode, want string) bool {
	switch want {
	case "object":
		return value.kind == jsonObject
	case "array":
		return value.kind == jsonArray
	case "string":
		return value.kind == jsonString
	case "boolean":
		return value.kind == jsonBool
	case "null":
		return value.kind == jsonNull
	case "number":
		return value.kind == jsonNumber
	case "integer":
		return value.kind == jsonNumber && isIntegral(value.text)
	}
	return true
}

// isIntegral reports whether a number literal has no fraction (1, 1.0 and 1e1 do).
func isIntegral(literal string) bool {
	if !strings.ContainsAny(literal, ".eE") {
		return true
	}
	f, err := strconv.ParseFloat(literal, 64)
	return err == nil && f == math.Trunc(f) && !math.IsInf(f, 0)
}

// numberValue is a number node's value as a float.
func numberValue(n *jsonNode) float64 {
	f, _ := strconv.ParseFloat(n.text, 64)
	return f
}

// compareNumbers compares two number literals exactly: -1, 0 or 1.
func compareNumbers(a, b string) int {
	x, okX := new(big.Float).SetString(a)
	y, okY := new(big.Float).SetString(b)
	if !okX || !okY {
		return 0
	}
	return x.Cmp(y)
}

// fromProgram is the value a program passed as the harness core reads it: the integers of JavaScript that are
// neither an int32 nor a uint32 are floats (4294967296 reads as 4294967296.0).
func fromProgram(n *jsonNode) *jsonNode {
	switch n.kind {
	case jsonNumber:
		if strings.ContainsAny(n.text, ".eE") {
			return n
		}
		value, ok := new(big.Int).SetString(n.text, 10)
		if ok && value.Cmp(big.NewInt(math.MinInt32)) >= 0 && value.Cmp(big.NewInt(math.MaxUint32)) <= 0 {
			return n
		}
		return &jsonNode{kind: jsonNumber, text: n.text + ".0"}
	case jsonArray, jsonObject:
		out := &jsonNode{kind: n.kind, keys: n.keys, values: make([]*jsonNode, len(n.values))}
		for i, item := range n.values {
			out.values[i] = fromProgram(item)
		}
		return out
	}
	return n
}

// quoteJSON is s as a JSON string, as the harness core writes it.
func quoteJSON(s string) string {
	var b strings.Builder
	writeJSONString(&b, s)
	return b.String()
}

// invalidBuiltinCall is the result of a direct call of a built-in tool whose arguments do not match its input
// schema: the Python harness core reads it back as this envelope.
func invalidBuiltinCall(problem string) ToolOutcome {
	message := msgSchemaMismatch + problem
	var envelope strings.Builder
	envelope.WriteString(`{"result":{"type":"error","error":{"name":"InvalidToolCall","message":`)
	writeJSONString(&envelope, message)
	envelope.WriteString("}}}")
	return ToolOutcome{Content: TextContent(envelope.String()), IsError: true,
		Error: &ProtocolError{Code: CodeInvalidToolCall, Message: message}}
}
