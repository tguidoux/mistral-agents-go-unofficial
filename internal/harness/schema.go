package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ValidateJSON checks value against a JSON Schema (the subset Pydantic and the SDK's schema generator write: type,
// properties, required, additionalProperties, items, prefixItems, enum, const, anyOf, oneOf, allOf, not, $ref to
// "#/...", numeric and length bounds, pattern and date-time format). It returns nil when value matches, else the
// errors joined as "path: message" lines, as the harness reports a schema mismatch to the model.
func ValidateJSON(schema, value json.RawMessage) error {
	var root any
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil
	}
	if err := json.Unmarshal(schema, &root); err != nil {
		return fmt.Errorf("invalid schema: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var instance any
	if err := decoder.Decode(&instance); err != nil {
		return fmt.Errorf("invalid JSON: %v", err)
	}
	v := &validator{root: root}
	v.check(root, instance, "", 0)
	if len(v.errors) == 0 {
		return nil
	}
	return &SchemaError{Issues: v.errors}
}

// SchemaError lists why a value does not match a schema.
type SchemaError struct{ Issues []string }

func (e *SchemaError) Error() string { return strings.Join(e.Issues, "; ") }

type validator struct {
	root   any
	errors []string
}

func (v *validator) fail(path, format string, args ...any) {
	if path == "" {
		path = "<root>"
	}
	v.errors = append(v.errors, path+": "+fmt.Sprintf(format, args...))
}

func (v *validator) resolve(ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#") {
		return nil, false
	}
	node := v.root
	for _, segment := range strings.Split(strings.TrimPrefix(strings.TrimPrefix(ref, "#"), "/"), "/") {
		if segment == "" {
			continue
		}
		segment = strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
		object, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		node, ok = object[segment]
		if !ok {
			return nil, false
		}
	}
	return node, true
}

// matches reports whether instance matches schema without recording errors.
func (v *validator) matches(schema, instance any, depth int) bool {
	probe := &validator{root: v.root}
	probe.check(schema, instance, "", depth)
	return len(probe.errors) == 0
}

func (v *validator) check(schema, instance any, path string, depth int) {
	if depth > 64 {
		v.fail(path, "schema nests too deeply")
		return
	}
	switch s := schema.(type) {
	case bool:
		if !s {
			v.fail(path, "no value is allowed here")
		}
		return
	case map[string]any:
		v.checkObjectSchema(s, instance, path, depth)
	}
}

func (v *validator) checkObjectSchema(s map[string]any, instance any, path string, depth int) {
	if ref, ok := s["$ref"].(string); ok {
		target, found := v.resolve(ref)
		if !found {
			v.fail(path, "unresolvable reference %s", ref)
			return
		}
		v.check(target, instance, path, depth+1)
	}
	if t, ok := s["type"]; ok && !typeMatches(t, instance) {
		v.fail(path, "Input should be %s", describeType(t))
		return
	}
	if enum, ok := s["enum"].([]any); ok {
		found := false
		for _, candidate := range enum {
			if jsonEqual(candidate, instance) {
				found = true
				break
			}
		}
		if !found {
			v.fail(path, "Input should be one of %s", compactJSON(enum))
		}
	}
	if constant, ok := s["const"]; ok && !jsonEqual(constant, instance) {
		v.fail(path, "Input should be %s", compactJSON(constant))
	}
	if all, ok := s["allOf"].([]any); ok {
		for _, sub := range all {
			v.check(sub, instance, path, depth+1)
		}
	}
	if anyOf, ok := s["anyOf"].([]any); ok {
		matched := false
		for _, sub := range anyOf {
			if v.matches(sub, instance, depth+1) {
				matched = true
				break
			}
		}
		if !matched {
			v.fail(path, "Input does not match any of the allowed schemas")
		}
	}
	if oneOf, ok := s["oneOf"].([]any); ok {
		count := 0
		for _, sub := range oneOf {
			if v.matches(sub, instance, depth+1) {
				count++
			}
		}
		if count != 1 {
			v.fail(path, "Input should match exactly one of the allowed schemas, matched %d", count)
		}
	}
	if not, ok := s["not"]; ok && v.matches(not, instance, depth+1) {
		v.fail(path, "Input matches a schema it must not match")
	}
	switch value := instance.(type) {
	case map[string]any:
		v.checkObject(s, value, path, depth)
	case []any:
		v.checkArray(s, value, path, depth)
	case string:
		v.checkString(s, value, path)
	case json.Number:
		v.checkNumber(s, value, path)
	}
}

func (v *validator) checkObject(s map[string]any, value map[string]any, path string, depth int) {
	properties, _ := s["properties"].(map[string]any)
	if required, ok := s["required"].([]any); ok {
		for _, name := range required {
			key, _ := name.(string)
			if _, present := value[key]; !present {
				v.fail(join(path, key), "Field required")
			}
		}
	}
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if sub, ok := properties[key]; ok {
			v.check(sub, value[key], join(path, key), depth+1)
			continue
		}
		switch extra := s["additionalProperties"].(type) {
		case bool:
			if !extra {
				v.fail(join(path, key), "Extra inputs are not permitted")
			}
		case map[string]any:
			v.check(extra, value[key], join(path, key), depth+1)
		}
	}
	if minimum, ok := intKeyword(s, "minProperties"); ok && len(value) < minimum {
		v.fail(path, "Object should have at least %d properties", minimum)
	}
	if maximum, ok := intKeyword(s, "maxProperties"); ok && len(value) > maximum {
		v.fail(path, "Object should have at most %d properties", maximum)
	}
}

func (v *validator) checkArray(s map[string]any, value []any, path string, depth int) {
	prefix, _ := s["prefixItems"].([]any)
	for i, item := range value {
		itemPath := join(path, strconv.Itoa(i))
		if i < len(prefix) {
			v.check(prefix[i], item, itemPath, depth+1)
			continue
		}
		if items, ok := s["items"]; ok {
			v.check(items, item, itemPath, depth+1)
		}
	}
	if minimum, ok := intKeyword(s, "minItems"); ok && len(value) < minimum {
		v.fail(path, "List should have at least %d items", minimum)
	}
	if maximum, ok := intKeyword(s, "maxItems"); ok && len(value) > maximum {
		v.fail(path, "List should have at most %d items", maximum)
	}
	if unique, _ := s["uniqueItems"].(bool); unique {
		for i := range value {
			for j := i + 1; j < len(value); j++ {
				if jsonEqual(value[i], value[j]) {
					v.fail(path, "List items must be unique")
					return
				}
			}
		}
	}
}

func (v *validator) checkString(s map[string]any, value, path string) {
	length := utf8.RuneCountInString(value)
	if minimum, ok := intKeyword(s, "minLength"); ok && length < minimum {
		v.fail(path, "String should have at least %d characters", minimum)
	}
	if maximum, ok := intKeyword(s, "maxLength"); ok && length > maximum {
		v.fail(path, "String should have at most %d characters", maximum)
	}
	if pattern, ok := s["pattern"].(string); ok {
		if re, err := regexp.Compile(pattern); err == nil && !re.MatchString(value) {
			v.fail(path, "String should match pattern '%s'", pattern)
		}
	}
	if format, _ := s["format"].(string); format == "date-time" {
		if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
			v.fail(path, "Input should be a valid datetime")
		}
	}
}

func (v *validator) checkNumber(s map[string]any, value json.Number, path string) {
	number, err := value.Float64()
	if err != nil {
		return
	}
	if minimum, ok := numberKeyword(s, "minimum"); ok && number < minimum {
		v.fail(path, "Input should be greater than or equal to %s", formatNumber(minimum))
	}
	if maximum, ok := numberKeyword(s, "maximum"); ok && number > maximum {
		v.fail(path, "Input should be less than or equal to %s", formatNumber(maximum))
	}
	if minimum, ok := numberKeyword(s, "exclusiveMinimum"); ok && number <= minimum {
		v.fail(path, "Input should be greater than %s", formatNumber(minimum))
	}
	if maximum, ok := numberKeyword(s, "exclusiveMaximum"); ok && number >= maximum {
		v.fail(path, "Input should be less than %s", formatNumber(maximum))
	}
	if multiple, ok := numberKeyword(s, "multipleOf"); ok && multiple != 0 {
		if quotient := number / multiple; math.Abs(quotient-math.Round(quotient)) > 1e-9 {
			v.fail(path, "Input should be a multiple of %s", formatNumber(multiple))
		}
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func intKeyword(s map[string]any, key string) (int, bool) {
	number, ok := s[key].(float64)
	return int(number), ok
}

func numberKeyword(s map[string]any, key string) (float64, bool) {
	number, ok := s[key].(float64)
	return number, ok
}

func formatNumber(n float64) string { return strconv.FormatFloat(n, 'g', -1, 64) }

func typeMatches(t, instance any) bool {
	switch types := t.(type) {
	case string:
		return typeIs(types, instance)
	case []any:
		for _, candidate := range types {
			if name, ok := candidate.(string); ok && typeIs(name, instance) {
				return true
			}
		}
		return false
	}
	return true
}

func typeIs(name string, instance any) bool {
	switch name {
	case "object":
		_, ok := instance.(map[string]any)
		return ok
	case "array":
		_, ok := instance.([]any)
		return ok
	case "string":
		_, ok := instance.(string)
		return ok
	case "boolean":
		_, ok := instance.(bool)
		return ok
	case "null":
		return instance == nil
	case "number":
		_, ok := instance.(json.Number)
		return ok
	case "integer":
		number, ok := instance.(json.Number)
		if !ok {
			return false
		}
		if _, err := number.Int64(); err == nil {
			return true
		}
		f, err := number.Float64()
		return err == nil && f == math.Trunc(f)
	}
	return true
}

func describeType(t any) string {
	articles := map[string]string{"object": "a valid dictionary", "array": "a valid list", "string": "a valid string",
		"boolean": "a valid boolean", "null": "None", "number": "a valid number", "integer": "a valid integer"}
	switch types := t.(type) {
	case string:
		if text, ok := articles[types]; ok {
			return text
		}
		return types
	case []any:
		var names []string
		for _, candidate := range types {
			if name, ok := candidate.(string); ok {
				names = append(names, describeType(name))
			}
		}
		return strings.Join(names, " or ")
	}
	return "a valid value"
}

func jsonEqual(a, b any) bool {
	return compactJSON(normalizeNumbers(a)) == compactJSON(normalizeNumbers(b))
}

func normalizeNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return v.String()
		}
		return f
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalizeNumbers(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = normalizeNumbers(item)
		}
		return out
	}
	return value
}

func compactJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

// CanonicalJSON returns value with sorted keys and no spaces, or the raw text when it is not JSON.
func CanonicalJSON(value json.RawMessage) string {
	if len(bytes.TrimSpace(value)) == 0 {
		return "{}"
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return string(value)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return string(value)
	}
	return string(encoded)
}

// SpacedJSON returns value with sorted keys and a space after ':' and ',' (Python json.dumps(sort_keys=True)).
func SpacedJSON(value json.RawMessage) string {
	canonical := CanonicalJSON(value)
	var b strings.Builder
	inString, escaped := false, false
	for _, r := range canonical {
		b.WriteRune(r)
		switch {
		case escaped:
			escaped = false
		case r == '\\' && inString:
			escaped = true
		case r == '"':
			inString = !inString
		case !inString && (r == ':' || r == ','):
			b.WriteRune(' ')
		}
	}
	return b.String()
}

// StrictSchema returns schema as the providers' strict structured outputs take it: every property required and no
// additional properties (Python _strict_root).
func StrictSchema(schema json.RawMessage) json.RawMessage {
	var root map[string]any
	if err := json.Unmarshal(schema, &root); err != nil {
		return schema
	}
	if ref, ok := root["$ref"].(string); ok {
		v := &validator{root: root}
		if definition, found := v.resolve(ref); found {
			if object, ok := definition.(map[string]any); ok {
				merged := map[string]any{}
				for key, value := range object {
					merged[key] = value
				}
				for key, value := range root {
					if key != "$ref" {
						merged[key] = value
					}
				}
				root = merged
			}
		}
	}
	encoded, err := json.Marshal(strictNode(root))
	if err != nil {
		return schema
	}
	return encoded
}

func strictNode(node map[string]any) map[string]any {
	strict := map[string]any{}
	for key, value := range node {
		if key != "default" {
			strict[key] = value
		}
	}
	if ref, ok := strict["$ref"].(string); ok && len(strict) > 1 {
		delete(strict, "$ref")
		strict["anyOf"] = []any{map[string]any{"$ref": ref}}
		return strict
	}
	if defs, ok := node["$defs"].(map[string]any); ok {
		out := map[string]any{}
		for name, definition := range defs {
			out[name] = strictSub(definition)
		}
		strict["$defs"] = out
	}
	if properties, ok := node["properties"].(map[string]any); ok {
		out := map[string]any{}
		names := make([]any, 0, len(properties))
		keys := make([]string, 0, len(properties))
		for name := range properties {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		for _, name := range keys {
			out[name] = strictSub(properties[name])
			names = append(names, name)
		}
		strict["properties"] = out
		strict["required"] = names
		if _, ok := node["additionalProperties"].(map[string]any); !ok {
			strict["additionalProperties"] = false
		}
	} else if node["type"] == "object" {
		if _, ok := strict["additionalProperties"]; !ok {
			strict["additionalProperties"] = false
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		strict["items"] = strictNode(items)
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if variants, ok := node[keyword].([]any); ok {
			out := make([]any, len(variants))
			for i, variant := range variants {
				out[i] = strictSub(variant)
			}
			strict[keyword] = out
		}
	}
	if oneOf, ok := strict["oneOf"]; ok {
		if _, has := strict["anyOf"]; !has {
			strict["anyOf"] = oneOf
			delete(strict, "oneOf")
			delete(strict, "discriminator")
		}
	}
	return strict
}

func strictSub(node any) any {
	if object, ok := node.(map[string]any); ok {
		return strictNode(object)
	}
	return node
}
