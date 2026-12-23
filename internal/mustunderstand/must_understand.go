// Package mustunderstand mirrors mistralai.vibe_agents.agents_client.must_understand: the settings a control
// plane must apply. Every agent request sends the X-Mistral-Must-Understand header, which asks the control plane
// to drop the content it does not know instead of refusing the request, and lists the settings it must not drop:
// the ones that restrict what the agent can do, or that the control plane acts on.
package mustunderstand

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// The headers of the contract.
const (
	// Header lists, comma-separated, the paths of the settings the control plane must apply.
	Header = "X-Mistral-Must-Understand"
	// AgentConfigVersionHeader says which configuration version the body speaks.
	AgentConfigVersionHeader = "X-Mistral-Agent-Config-Version"
	// AgentConfigVersion2 is configuration version 2: the agent's settings replace the version 1 fields.
	AgentConfigVersion2 = "2"
	// IgnoredFieldsHeader names the fields the control plane dropped.
	IgnoredFieldsHeader = "X-Mistral-Ignored-Fields"
	// ErrorType is the "type" of a 422 refusal of settings the control plane does not know.
	ErrorType = "must_understand"
	// AllowUnsupportedSettingsOption is the CLI option that lets one run drop marked settings.
	AllowUnsupportedSettingsOption = "--allow-unsupported-settings"
	// IgnoredSettingsWarning is logged when the control plane ignored settings.
	IgnoredSettingsWarning = "The control plane does not support these settings and ignored them"
	// StoredCopyWarning is logged when only the control plane's stored copy lacks settings.
	StoredCopyWarning = "The control plane left these settings out of its stored copy of the agent; the agent's code still applies them"
)

var indexPattern = regexp.MustCompile(`\[\d+\]`)

// Marked names the fields of a request body the control plane must apply. A field is marked when the body sends
// it with a value that is not its default and not empty.
//
// Go has no field metadata, so a request type declares its marks with a method:
//
//	MustUnderstandPaths() []string
//
// listing the JSON paths of the fields Python marks with MustUnderstand(). A path names one field; a path
// ending in ".*" marks every setting the body sends inside that container, as Python's walk into a nested
// marked model does, so allowing one of them never unprotects its siblings. A path written "field=<json>" names
// the field's default, for a field whose default is not null, false or empty: the mark is listed only when the
// body sends another value.
type Marked interface {
	MustUnderstandPaths() []string
}

// Request returns the JSON body of model and the must-understand header that goes with it. Both come from one
// dump, so the header lists exactly the marked fields the body sends. An allowed path counts only when it names
// a setting the body sends or a container of such settings.
func Request(model any, allowUnsupported []string) (map[string]json.RawMessage, http.Header) {
	encoded, err := json.Marshal(model)
	if err != nil {
		return nil, nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		body = map[string]json.RawMessage{}
	}
	// The control plane must understand everything inside a marked setting, so a marked setting carries no
	// value that means "not set" (None, false, empty): a nested field a later SDK adds as optional then never
	// makes an older control plane refuse the agent (Python _without_unset_values).
	withoutUnset(model, body, "")
	var decoded any
	_ = json.Unmarshal(encoded, &decoded)
	_ = decoded
	encoded, _ = json.Marshal(body)
	_ = json.Unmarshal(encoded, &decoded)
	paths := collectPaths(model, body, "")
	return body, header(decoded, paths, allowUnsupported)
}

// Refusal is a control plane's refusal of settings it must apply and does not know.
type Refusal struct {
	Message string
	Paths   []string
}

// WithHint is the message, and how to let this run drop the settings instead.
func (r Refusal) WithHint() string {
	if len(r.Paths) == 0 {
		return r.Message
	}
	// Without list indices: a shell would read `[0]` as a pattern, and the SDK ignores indices anyway.
	seen := map[string]bool{}
	var options []string
	for _, path := range r.Paths {
		setting := indexPattern.ReplaceAllString(path, "")
		if !seen[setting] {
			seen[setting] = true
			options = append(options, AllowUnsupportedSettingsOption+" "+setting)
		}
	}
	return r.Message + " To let this control plane drop them for this run, pass " + strings.Join(options, " ") + "."
}

// RefusalOf returns the control plane's refusal of settings it does not know in an error answer, or nil for any
// other answer.
func RefusalOf(statusCode int, detail any) *Refusal {
	if statusCode != 422 {
		return nil
	}
	items, ok := detail.([]any)
	if !ok {
		return nil
	}
	var messages []string
	paths := map[string]bool{}
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok || object["type"] != ErrorType {
			continue
		}
		messages = append(messages, toString(object["msg"]))
		if ctx, ok := object["ctx"].(map[string]any); ok {
			if listed, ok := ctx["paths"].([]any); ok {
				for _, path := range listed {
					paths[toString(path)] = true
				}
			}
		}
	}
	if len(messages) == 0 {
		return nil
	}
	return &Refusal{Message: strings.Join(messages, "; "), Paths: sortedKeys(paths)}
}

func toString(value any) string {
	text, _ := value.(string)
	return text
}

func sortedKeys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

// header builds the must-understand header of a body and its marked paths (Python _must_understand_header).
//
// An allowed path counts only when it names a setting the body sends or a container of such settings. A mark at
// or under an allowed path is left out: the control plane may drop the whole setting. A mark that holds an
// allowed path is narrowed to the settings the body sends inside it, without the allowed one and its
// containers, so allowing one setting never unprotects its siblings.
func header(body any, paths []string, allowUnsupported []string) http.Header {
	sent := sentSettings(body, "")
	requested := map[string]bool{}
	for _, path := range allowUnsupported {
		requested[indexPattern.ReplaceAllString(path, "")] = true
	}
	// Only a setting the body sends, or a container of such settings, can be allowed: a path inside a scalar
	// or a typo would otherwise narrow a real mark to nothing.
	allowed := map[string]bool{}
	for setting := range requested {
		if anyPrefixOf(setting, sent) {
			allowed[setting] = true
		}
	}
	listed := map[string]bool{}
	for _, path := range paths {
		if anyPrefixIn(path, allowed) {
			continue
		}
		holdsAllowed := false
		for setting := range allowed {
			if strings.HasPrefix(setting, path+".") {
				holdsAllowed = true
				break
			}
		}
		if holdsAllowed {
			for inside := range sent {
				if strings.HasPrefix(inside, path+".") && !overlaps(inside, allowed) {
					listed[inside] = true
				}
			}
			continue
		}
		listed[path] = true
	}
	value := make([]string, 0, len(listed))
	for path := range listed {
		value = append(value, path)
	}
	slices.Sort(value)
	return http.Header{Header: []string{strings.Join(value, ", ")}}
}

func anyPrefixOf(setting string, sent map[string]bool) bool {
	for path := range sent {
		if path == setting || strings.HasPrefix(path, setting+".") {
			return true
		}
	}
	return false
}

func anyPrefixIn(path string, allowed map[string]bool) bool {
	for prefix := range prefixes(path) {
		if allowed[prefix] {
			return true
		}
	}
	return false
}

func overlaps(path string, allowed map[string]bool) bool {
	if anyPrefixIn(path, allowed) {
		return true
	}
	for item := range allowed {
		for prefix := range prefixes(item) {
			if prefix == path {
				return true
			}
		}
	}
	return false
}

func prefixes(path string) map[string]string {
	out := map[string]string{}
	rest := path
	for {
		end := strings.Index(rest, ".")
		if end < 0 {
			break
		}
		out[rest[:end]] = rest[:end]
		rest = rest[end+1:]
	}
	out[path] = path
	return out
}

// sentSettings is the path of every setting the body sends, without list indices: its leaves, empty containers
// included (Python _sent_settings).
func sentSettings(value any, path string) map[string]bool {
	out := map[string]bool{}
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 0 {
			if path != "" {
				out[path] = true
			}
			return out
		}
		for key, item := range v {
			child := key
			if path != "" {
				child = path + "." + key
			}
			for inner := range sentSettings(item, child) {
				out[inner] = true
			}
		}
	case []any:
		if len(v) == 0 {
			if path != "" {
				out[path] = true
			}
			return out
		}
		for _, item := range v {
			for inner := range sentSettings(item, path) {
				out[inner] = true
			}
		}
	case json.RawMessage:
		var decoded any
		if json.Unmarshal(v, &decoded) == nil {
			return sentSettings(decoded, path)
		}
		if path != "" {
			out[path] = true
		}
	default:
		if path != "" {
			out[path] = true
		}
	}
	return out
}

// withoutUnset removes, from the body, the unset values of marked settings at any depth.
func withoutUnset(model any, body map[string]json.RawMessage, prefix string) {
	marked, ok := model.(Marked)
	if !ok {
		return
	}
	for _, declared := range marked.MustUnderstandPaths() {
		path := declared
		if prefix != "" {
			path = prefix + "." + declared
		}
		if strings.HasSuffix(path, ".*") {
			container := strings.TrimSuffix(path, ".*")
			value, sent := lookupPath(body, container)
			if !sent {
				continue
			}
			var object map[string]any
			if json.Unmarshal(value, &object) != nil {
				continue
			}
			for name, item := range object {
				if isUnsetAny(item) {
					delete(object, name)
				}
			}
			encoded, _ := json.Marshal(object)
			setPath(body, container, encoded)
			continue
		}
		field, defaultValue, hasDefault := strings.Cut(path, "=")
		value, sent := lookupPath(body, field)
		if sent && isDefaultValue(value, defaultValue, hasDefault) {
			removePath(body, field)
		}
	}
}

// isDefaultValue reports whether a sent value is the field's default: the declared one when the mark names
// it, else a value that means "not set".
func isDefaultValue(value json.RawMessage, defaultValue string, hasDefault bool) bool {
	if hasDefault {
		return strings.TrimSpace(string(value)) == defaultValue
	}
	return isUnset(value)
}

// setPath writes encoded at path, creating the containers it needs.
func setPath(body map[string]json.RawMessage, path string, encoded json.RawMessage) {
	parts := strings.Split(path, ".")
	current := body
	for _, part := range parts[:len(parts)-1] {
		var next map[string]json.RawMessage
		if raw, ok := current[part]; ok {
			_ = json.Unmarshal(raw, &next)
		}
		if next == nil {
			next = map[string]json.RawMessage{}
			encodedParent, _ := json.Marshal(next)
			current[part] = encodedParent
		}
		current = next
	}
	current[parts[len(parts)-1]] = encoded
}

// removePath deletes the value at path.
func removePath(body map[string]json.RawMessage, path string) {
	parts := strings.Split(path, ".")
	current := body
	for _, part := range parts[:len(parts)-1] {
		var next map[string]json.RawMessage
		if raw, ok := current[part]; !ok || json.Unmarshal(raw, &next) != nil {
			return
		}
		current = next
	}
	delete(current, parts[len(parts)-1])
}

// collectPaths walks the model's declared marks and keeps those the body sends with a value that is not the
// field's default and not empty.
func collectPaths(model any, body map[string]json.RawMessage, prefix string) []string {
	marked, ok := model.(Marked)
	if !ok {
		return nil
	}
	var paths []string
	for _, declared := range marked.MustUnderstandPaths() {
		path := declared
		if prefix != "" {
			path = prefix + "." + declared
		}
		if strings.HasSuffix(path, ".*") {
			// A marked container: every setting the body sends inside it is marked, at any depth.
			container := strings.TrimSuffix(path, ".*")
			value, sent := lookupPath(body, container)
			if !sent || isUnset(value) {
				continue
			}
			var decoded any
			if json.Unmarshal(value, &decoded) != nil {
				continue
			}
			// As Python's walk into a nested marked model: each of its fields that is sent and not empty is
			// marked, by its own name.
			object, ok := decoded.(map[string]any)
			if !ok {
				continue
			}
			for name, item := range object {
				if isUnsetAny(item) {
					continue
				}
				paths = append(paths, container+"."+name)
			}
			continue
		}
		// "path=default" names the field's default: the mark is listed only when the body sends another value.
		field, defaultValue, hasDefault := strings.Cut(path, "=")
		value, sent := lookupPath(body, field)
		if !sent {
			continue
		}
		if isDefaultValue(value, defaultValue, hasDefault) {
			continue
		}
		paths = append(paths, field)
	}
	return paths
}

func lookupPath(body map[string]json.RawMessage, path string) (json.RawMessage, bool) {
	parts := strings.Split(path, ".")
	var current json.RawMessage
	current, ok := body[parts[0]]
	if !ok {
		return nil, false
	}
	for _, part := range parts[1:] {
		var object map[string]json.RawMessage
		if json.Unmarshal(current, &object) != nil {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

// isUnsetAny is isUnset for a decoded value.
func isUnsetAny(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case bool:
		return !v
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// isUnset reports whether a sent value means "not set": null, false, or an empty list or object.
func isUnset(value json.RawMessage) bool {
	text := strings.TrimSpace(string(value))
	switch text {
	case "null", "false", "[]", "{}":
		return true
	}
	return false
}
