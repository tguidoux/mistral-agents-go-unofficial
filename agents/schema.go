package agents

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// JSON Schema generation from Go types replaces Pydantic's model_json_schema for tool inputs and outputs.
//
// A struct field is a property named by its json tag (or its Go name). It is required unless it is a pointer, has
// `omitempty`/`omitzero`, or has a `jsonschema:"optional"` tag. The `jsonschema` tag takes comma-separated
// options:
//
//	description=..., title=..., enum=a|b|c, minimum=N, maximum=N, exclusiveMinimum=N, exclusiveMaximum=N,
//	minLength=N, maxLength=N, pattern=..., minItems=N, maxItems=N, format=..., default=JSON, required, optional
//
// A value that holds a comma is written with a `\,` escape. Nested structs become "$defs" entries referenced with
// "$ref", as Pydantic writes them. time.Time is a "date-time" string, time.Duration an integer of nanoseconds,
// json.RawMessage and interfaces any JSON value, []byte a base64 string, and maps objects with
// "additionalProperties".

// SchemaDescriber lets a type give its own JSON Schema.
type SchemaDescriber interface {
	JSONSchema() map[string]any
}

var (
	timeType            = reflect.TypeFor[time.Time]()
	durationType        = reflect.TypeFor[time.Duration]()
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
	schemaDescriberType = reflect.TypeFor[SchemaDescriber]()
)

// JSONSchemaOf returns the JSON Schema of T.
func JSONSchemaOf[T any]() (map[string]any, error) { return JSONSchemaFor(reflect.TypeFor[T]()) }

// JSONSchemaFor returns the JSON Schema of t.
func JSONSchemaFor(t reflect.Type) (map[string]any, error) {
	g := &schemaGenerator{defs: map[string]map[string]any{}, names: map[reflect.Type]string{}}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var root map[string]any
	var err error
	if t.Kind() == reflect.Struct && t != timeType && !t.Implements(schemaDescriberType) {
		root, err = g.structSchema(t)
		if err == nil && t.Name() != "" {
			root["title"] = t.Name()
		}
	} else {
		root, err = g.schema(t)
	}
	if err != nil {
		return nil, err
	}
	if len(g.defs) > 0 {
		defs := make(map[string]any, len(g.defs))
		for name, def := range g.defs {
			defs[name] = def
		}
		root["$defs"] = defs
	}
	return root, nil
}

type schemaGenerator struct {
	defs     map[string]map[string]any
	names    map[reflect.Type]string
	visiting []reflect.Type
}

func (g *schemaGenerator) schema(t reflect.Type) (map[string]any, error) {
	if t.Implements(schemaDescriberType) {
		return reflect.Zero(t).Interface().(SchemaDescriber).JSONSchema(), nil
	}
	if reflect.PointerTo(t).Implements(schemaDescriberType) {
		return reflect.New(t).Interface().(SchemaDescriber).JSONSchema(), nil
	}
	switch t {
	case timeType:
		return map[string]any{"type": "string", "format": "date-time"}, nil
	case durationType:
		return map[string]any{"type": "integer"}, nil
	case rawMessageType:
		return map[string]any{}, nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		return g.schema(t.Elem())
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Interface:
		return map[string]any{}, nil
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "base64"}, nil
		}
		items, err := g.schema(t.Elem())
		if err != nil {
			return nil, err
		}
		schema := map[string]any{"type": "array", "items": items}
		if t.Kind() == reflect.Array {
			schema["minItems"] = t.Len()
			schema["maxItems"] = t.Len()
		}
		return schema, nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("map key %s is not a string: JSON objects have string keys", t.Key())
		}
		values, err := g.schema(t.Elem())
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "object", "additionalProperties": values}, nil
	case reflect.Struct:
		return g.structRef(t)
	}
	return nil, fmt.Errorf("type %s has no JSON Schema", t)
}

func (g *schemaGenerator) structRef(t reflect.Type) (map[string]any, error) {
	if t.Name() == "" {
		return g.structSchema(t)
	}
	name, ok := g.names[t]
	if !ok {
		name = t.Name()
		for i := 2; ; i++ {
			if _, taken := g.defs[name]; !taken {
				break
			}
			name = fmt.Sprintf("%s%d", t.Name(), i)
		}
		g.names[t] = name
		g.defs[name] = map[string]any{}
		def, err := g.structSchema(t)
		if err != nil {
			return nil, err
		}
		def["title"] = t.Name()
		g.defs[name] = def
	}
	return map[string]any{"$ref": "#/$defs/" + name}, nil
}

func (g *schemaGenerator) structSchema(t reflect.Type) (map[string]any, error) {
	properties := map[string]any{}
	var order []string
	var required []string
	if err := g.addFields(t, properties, &order, &required); err != nil {
		return nil, err
	}
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema, nil
}

func (g *schemaGenerator) addFields(t reflect.Type, properties map[string]any, order, required *[]string) error {
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() && !field.Anonymous {
			continue
		}
		name, jsonOptions := parseJSONTag(field)
		if name == "-" {
			continue
		}
		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				if err := g.addFields(embedded, properties, order, required); err != nil {
					return err
				}
				continue
			}
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		schema, err := g.schema(field.Type)
		if err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
		options, err := parseSchemaTag(field.Tag.Get("jsonschema"))
		if err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
		if err := applySchemaOptions(&schema, options, field.Type); err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
		if _, seen := properties[name]; !seen {
			*order = append(*order, name)
		}
		properties[name] = schema
		optional := field.Type.Kind() == reflect.Pointer || jsonOptions["omitempty"] || jsonOptions["omitzero"]
		if _, ok := options["optional"]; ok {
			optional = true
		}
		if _, ok := options["required"]; ok {
			optional = false
		}
		if !optional {
			*required = append(*required, name)
		}
	}
	return nil
}

func parseJSONTag(field reflect.StructField) (string, map[string]bool) {
	tag := field.Tag.Get("json")
	name, rest, _ := strings.Cut(tag, ",")
	options := map[string]bool{}
	for option := range strings.SplitSeq(rest, ",") {
		if option != "" {
			options[option] = true
		}
	}
	return name, options
}

// parseSchemaTag splits a jsonschema tag into its options; `\,` is a literal comma.
func parseSchemaTag(tag string) (map[string]string, error) {
	options := map[string]string{}
	if tag == "" {
		return options, nil
	}
	var parts []string
	var current strings.Builder
	for i := 0; i < len(tag); i++ {
		switch {
		case tag[i] == '\\' && i+1 < len(tag) && tag[i+1] == ',':
			current.WriteByte(',')
			i++
		case tag[i] == ',':
			parts = append(parts, current.String())
			current.Reset()
		default:
			current.WriteByte(tag[i])
		}
	}
	parts = append(parts, current.String())
	for _, part := range parts {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		if key == "" {
			continue
		}
		options[key] = value
	}
	return options, nil
}

func applySchemaOptions(schema *map[string]any, options map[string]string, t reflect.Type) error {
	target := *schema
	if ref, ok := target["$ref"]; ok && len(options) > 0 {
		// Pydantic puts a field's own keywords beside its $ref.
		target = map[string]any{"$ref": ref}
		*schema = target
	}
	numeric := map[string]bool{"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
		"multipleOf": true}
	integer := map[string]bool{"minLength": true, "maxLength": true, "minItems": true, "maxItems": true}
	for key, value := range options {
		switch {
		case key == "required" || key == "optional":
		case key == "description" || key == "title" || key == "pattern" || key == "format":
			target[key] = value
		case key == "enum":
			values := strings.Split(value, "|")
			enum := make([]any, len(values))
			for i, item := range values {
				converted, err := enumValue(item, t)
				if err != nil {
					return err
				}
				enum[i] = converted
			}
			target["enum"] = enum
		case numeric[key]:
			number, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return fmt.Errorf("jsonschema %s=%s is not a number", key, value)
			}
			target[key] = jsonNumber(number)
		case integer[key]:
			number, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("jsonschema %s=%s is not an integer", key, value)
			}
			target[key] = number
		case key == "default":
			var decoded any
			if err := json.Unmarshal([]byte(value), &decoded); err != nil {
				decoded = value
			}
			target["default"] = decoded
		default:
			return fmt.Errorf("jsonschema option %s is not supported", key)
		}
	}
	return nil
}

func jsonNumber(number float64) any {
	if number == float64(int64(number)) {
		return int64(number)
	}
	return number
}

func enumValue(item string, t reflect.Type) (any, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		value, err := strconv.ParseInt(item, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("jsonschema enum value %s is not an integer", item)
		}
		return value, nil
	case reflect.Float32, reflect.Float64:
		value, err := strconv.ParseFloat(item, 64)
		if err != nil {
			return nil, fmt.Errorf("jsonschema enum value %s is not a number", item)
		}
		return value, nil
	case reflect.Bool:
		value, err := strconv.ParseBool(item)
		if err != nil {
			return nil, fmt.Errorf("jsonschema enum value %s is not a bool", item)
		}
		return value, nil
	}
	return item, nil
}

func typeName(value any) string {
	t := reflect.TypeOf(value)
	if t == nil {
		return ""
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Name()
}
