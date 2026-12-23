package harness

import (
	"slices"
	"strings"
	"unicode"
)

// The TypeScript declarations search_tool_functions gives in details mode, rendered from a tool's JSON schemas as
// the Python harness core renders them: the same type mapping, property order, JSDoc and union ordering, so that
// the model reads the same text (and best_match, which indexes it, ranks the same).

// typescriptDeclaration is the declaration of tools.<group>.<function>, ending with "}\n".
func typescriptDeclaration(group, function, description string, input, output *jsonNode) string {
	r := &tsRenderer{}
	prefix := pascalFunctionName(function)
	inputDefs := r.side("Input", input)
	outputDefs := r.side("Output", output)
	argType := r.render(inputDefs, input, 2)
	returnedType := "unknown"
	if output != nil {
		returnedType = r.render(outputDefs, output, 2)
	}

	var b strings.Builder
	b.WriteString("declare namespace tools." + group + " {\n")
	for _, defs := range []*tsDefs{inputDefs, outputDefs} {
		names := slices.Sorted(func(yield func(string) bool) {
			for name := range defs.used {
				if !yield(name) {
					return
				}
			}
		})
		for _, name := range names {
			def := defs.byName[name]
			writeJSDoc(&b, def.get("description").stringValue(), schemaTags(def), 2)
			b.WriteString("  type " + name + " = " + defs.rendered[name] + ";\n")
		}
	}
	writeJSDoc(&b, input.get("description").stringValue(), schemaTags(input), 2)
	b.WriteString("  type " + prefix + "Arg = " + argType + ";\n")
	if output != nil {
		writeJSDoc(&b, output.get("description").stringValue(), schemaTags(output), 2)
	}
	b.WriteString("  type " + prefix + "Returned = " + returnedType + ";\n")
	writeJSDoc(&b, description, nil, 2)
	arg := "arg"
	if !requiresArguments(inputDefs, input) {
		arg = "arg?"
	}
	b.WriteString("  function " + function + "(" + arg + ": " + prefix + "Arg): Promise<" + prefix + "Returned>;\n}\n")
	return b.String()
}

// tsDefs are the $defs of one schema (the input's or the output's) and the ones its types refer to.
type tsDefs struct {
	prefix   string
	byName   map[string]*jsonNode
	rendered map[string]string
	used     map[string]bool
}

type tsRenderer struct{}

// side collects the $defs (or definitions) of schema, named <prefix><PascalName>, and renders each one the schema
// refers to, directly or through another def.
func (r *tsRenderer) side(prefix string, schema *jsonNode) *tsDefs {
	defs := &tsDefs{prefix: prefix, byName: map[string]*jsonNode{}, rendered: map[string]string{}, used: map[string]bool{}}
	for _, key := range []string{"definitions", "$defs"} {
		if container := schema.get(key); container != nil && container.kind == jsonObject {
			for i, name := range container.keys {
				defs.byName[prefix+pascalDefName(name)] = container.values[i]
			}
		}
	}
	return defs
}

// refName is the alias a $ref names, or "" when it is not a local definition.
func (d *tsDefs) refName(ref string) string {
	for _, root := range []string{"#/$defs/", "#/definitions/"} {
		if name, ok := strings.CutPrefix(ref, root); ok {
			alias := d.prefix + pascalDefName(name)
			if _, known := d.byName[alias]; known {
				return alias
			}
		}
	}
	return ""
}

// render is the TypeScript type of schema; indent is the indentation of the line the type starts on.
func (r *tsRenderer) render(defs *tsDefs, schema *jsonNode, indent int) string {
	if schema == nil || schema.kind != jsonObject {
		return "unknown"
	}
	nullable := schema.get("nullable")
	withNull := func(members ...string) string {
		if nullable != nil && nullable.kind == jsonBool && nullable.truth {
			members = append(members, "null")
		}
		return tsUnion(members)
	}
	if ref := schema.get("$ref"); ref != nil {
		alias := defs.refName(ref.stringValue())
		if alias == "" {
			return "unknown"
		}
		if !defs.used[alias] {
			defs.used[alias] = true
			defs.rendered[alias] = r.render(defs, defs.byName[alias], 2)
		}
		return withNull(alias)
	}
	if constant := schema.get("const"); constant != nil {
		return withNull(constant.compact())
	}
	if enum := schema.get("enum"); enum != nil && enum.kind == jsonArray {
		var members []string
		for _, value := range enum.values {
			members = append(members, value.compact())
		}
		return withNull(members...)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if variants := schema.get(key); variants != nil && variants.kind == jsonArray && len(variants.values) > 0 {
			var members []string
			for _, variant := range variants.values {
				members = append(members, r.render(defs, variant, indent))
			}
			return withNull(members...)
		}
	}
	if parts := schema.get("allOf"); parts != nil && parts.kind == jsonArray && len(parts.values) > 0 {
		var members []string
		for _, part := range parts.values {
			members = append(members, r.render(defs, part, indent))
		}
		slices.Sort(members)
		members = slices.Compact(members)
		return withNull(strings.Join(members, " & "))
	}
	switch kind := schema.get("type"); {
	case kind != nil && kind.kind == jsonString:
		return withNull(r.renderType(defs, schema, kind.text, indent))
	case kind != nil && kind.kind == jsonArray:
		var members []string
		for _, item := range kind.values {
			members = append(members, r.renderType(defs, schema, item.stringValue(), indent))
		}
		return withNull(members...)
	case schema.get("properties") != nil:
		return withNull(r.renderType(defs, schema, "object", indent))
	}
	return withNull("unknown")
}

// renderType is the TypeScript type of schema read as the JSON type kind.
func (r *tsRenderer) renderType(defs *tsDefs, schema *jsonNode, kind string, indent int) string {
	switch kind {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	case "null":
		return "null"
	case "array":
		if prefixItems := schema.get("prefixItems"); prefixItems != nil && prefixItems.kind == jsonArray {
			var members []string
			for _, item := range prefixItems.values {
				members = append(members, r.render(defs, item, indent))
			}
			return "[" + strings.Join(members, ", ") + "]"
		}
		return "Array<" + r.render(defs, schema.get("items"), indent) + ">"
	case "object":
		return r.renderObject(defs, schema, indent)
	}
	return "unknown"
}

// renderObject is an object literal type with the schema's properties in order, or a Record when it has none.
func (r *tsRenderer) renderObject(defs *tsDefs, schema *jsonNode, indent int) string {
	properties := schema.get("properties")
	if properties == nil || properties.kind != jsonObject || len(properties.keys) == 0 {
		if schema.get("patternProperties") != nil {
			return "Record<string, unknown>"
		}
		switch additional := schema.get("additionalProperties"); {
		case additional == nil:
			return "Record<string, unknown>"
		case additional.kind == jsonBool && !additional.truth:
			return "Record<string, never>"
		case additional.kind == jsonObject:
			return "Record<string, " + r.render(defs, additional, indent) + ">"
		}
		return "Record<string, unknown>"
	}
	required := map[string]bool{}
	if list := schema.get("required"); list != nil && list.kind == jsonArray {
		for _, name := range list.values {
			required[name.stringValue()] = true
		}
	}
	pad := strings.Repeat(" ", indent+2)
	var b strings.Builder
	b.WriteString("{\n")
	for i, name := range properties.keys {
		property := properties.values[i]
		writeJSDoc(&b, property.get("description").stringValue(), schemaTags(property), indent+2)
		optional := "?"
		if required[name] {
			optional = ""
		}
		b.WriteString(pad + tsPropertyKey(name) + optional + ": " + r.render(defs, property, indent+2) + ";\n")
	}
	b.WriteString(strings.Repeat(" ", indent) + "}")
	return b.String()
}

// requiresArguments reports whether a call must pass arguments: the schema, or every one of its variants, requires
// a property. A function whose arguments may be left out is declared with arg?.
func requiresArguments(defs *tsDefs, schema *jsonNode) bool {
	if schema == nil || schema.kind != jsonObject {
		return false
	}
	if required := schema.get("required"); required != nil && required.kind == jsonArray && len(required.values) > 0 {
		return true
	}
	if ref := schema.get("$ref"); ref != nil {
		if alias := defs.refName(ref.stringValue()); alias != "" {
			return requiresArguments(defs, defs.byName[alias])
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if variants := schema.get(key); variants != nil && variants.kind == jsonArray && len(variants.values) > 0 {
			return !slices.ContainsFunc(variants.values, func(v *jsonNode) bool { return !requiresArguments(defs, v) })
		}
	}
	if parts := schema.get("allOf"); parts != nil && parts.kind == jsonArray {
		return slices.ContainsFunc(parts.values, func(p *jsonNode) bool { return requiresArguments(defs, p) })
	}
	return false
}

// tsUnion joins the members of a union, without duplicates and sorted, as the harness core orders them.
func tsUnion(members []string) string {
	members = slices.Clone(members)
	slices.Sort(members)
	return strings.Join(slices.Compact(members), " | ")
}

// schemaTagKeys are the constraints a JSDoc lists, in this order; the others (pattern, format, default, ...) are
// left out.
var schemaTagKeys = []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "minLength", "maxLength",
	"minProperties", "maxProperties"}

// schemaTags are the JSDoc tag lines of a schema's numeric constraints.
func schemaTags(schema *jsonNode) []string {
	var tags []string
	for _, key := range schemaTagKeys {
		if value := schema.get(key); value != nil && value.kind == jsonNumber {
			tags = append(tags, "@"+key+" "+pythonJSONNumber(value.text))
		}
	}
	return tags
}

// writeJSDoc writes a /** */ block of the description's lines then the tags, or nothing when both are empty.
func writeJSDoc(b *strings.Builder, description string, tags []string, indent int) {
	if description == "" && len(tags) == 0 {
		return
	}
	pad := strings.Repeat(" ", indent)
	var lines []string
	if description != "" {
		description = strings.ReplaceAll(description, "\r\n", "\n")
		description = strings.ReplaceAll(description, "\r", "")
		lines = strings.Split(description, "\n")
	}
	b.WriteString(pad + "/**\n")
	for _, line := range append(lines, tags...) {
		line = strings.ReplaceAll(line, "*/", `*\/`)
		if line == "" {
			b.WriteString(pad + " *\n")
		} else {
			b.WriteString(pad + " * " + line + "\n")
		}
	}
	b.WriteString(pad + " */\n")
}

// tsPropertyKey is a property name as an object type member: bare when it is an ASCII identifier, else quoted.
func tsPropertyKey(name string) string {
	identifier := name != ""
	for i, c := range name {
		letter := c == '_' || c == '$' || (c < unicode.MaxASCII && unicode.IsLetter(c))
		if !letter && !(i > 0 && c >= '0' && c <= '9') {
			identifier = false
			break
		}
	}
	if identifier {
		return name
	}
	var b strings.Builder
	writeJSONString(&b, name)
	return b.String()
}

// pascalFunctionName prefixes a function's Arg and Returned types: its "_"-separated words, each with a capital
// first letter (get_weather: GetWeather).
func pascalFunctionName(name string) string {
	var b strings.Builder
	for word := range strings.SplitSeq(name, "_") {
		b.WriteString(capitalize(word))
	}
	return b.String()
}

// pascalDefName names a $defs entry: its alphanumeric words, each with a capital first letter (my_def: MyDef).
func pascalDefName(name string) string {
	var b strings.Builder
	for _, word := range strings.FieldsFunc(name, func(c rune) bool {
		return !(c < unicode.MaxASCII && (unicode.IsLetter(c) || unicode.IsDigit(c)))
	}) {
		b.WriteString(capitalize(word))
	}
	return b.String()
}

func capitalize(word string) string {
	if word == "" {
		return ""
	}
	return strings.ToUpper(word[:1]) + word[1:]
}
