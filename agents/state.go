package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// State mirrors Python agents.State (vibe_agents.sdk.authoring.contracts.SerializedUnifiedObject): the saved form
// of a hook or a sandbox, its type and the JSON data it keeps across turns. A Sandbox's network and header bindings
// travel beside its type-owned state, as its SandboxPolicy.
//
// A State is immutable, as the Python model is frozen. It writes the JSON Python writes for the same input: the
// keys of its state in their order, compact, non-ASCII characters as they are, integers as they were read and
// floats in Pydantic's shortest form.
type State struct {
	typ    string
	state  *pyJSONObject
	policy *SandboxPolicy
}

// NewState returns the State of a value of type typ (as "module:QualifiedName"), whose saved data is state, a value
// that encodes as a JSON object, and the sandbox policy, nil for a hook.
func NewState(typ string, state any, policy *SandboxPolicy) (State, error) {
	encodedState, err := json.Marshal(state)
	if err != nil {
		return State{}, sdkErrorf("state: %v", err)
	}
	fields := map[string]any{"type": typ, "state": json.RawMessage(encodedState), "sandbox_policy": policy}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return State{}, sdkErrorf("sandbox_policy: %v", err)
	}
	return DecodeState(encoded)
}

// DecodeState reads a State and refuses a field it does not have, as Python's model_validate_json does.
func DecodeState(data []byte) (State, error) { return decodeState(data, false) }

// DecodeSavedState reads a State an earlier run saved, maybe an older or newer build (Python validate_saved_state):
// a field this build does not have is ignored, and logged as saved_state_unknown_fields_ignored.
func DecodeSavedState(data []byte) (State, error) { return decodeState(data, true) }

// Type is the type that rebuilds the value, as "module:QualifiedName".
func (s State) Type() string { return s.typ }

// StateJSON is the value's saved data, a JSON object, as Python writes it.
func (s State) StateJSON() json.RawMessage {
	var out bytes.Buffer
	writePyJSON(&out, s.stateObject())
	return out.Bytes()
}

// Keys are the keys of the saved data, in their order.
func (s State) Keys() []string { return slices.Clone(s.stateObject().keys) }

// Value is the saved data under key, as Python writes it.
func (s State) Value(key string) (json.RawMessage, bool) {
	value, ok := s.stateObject().get(key)
	if !ok {
		return nil, false
	}
	var out bytes.Buffer
	writePyJSON(&out, value)
	return out.Bytes(), true
}

// Decode decodes the saved data into v.
func (s State) Decode(v any) error { return json.Unmarshal(s.StateJSON(), v) }

// SandboxPolicy is a copy of the sandbox's network and header bindings, nil for a hook's state.
func (s State) SandboxPolicy() *SandboxPolicy {
	if s.policy == nil {
		return nil
	}
	policy := s.policy.clone()
	return &policy
}

// Equal reports whether two States are equal as Python compares them: a JSON object by its keys whatever their
// order, and a number by its value, so that 1 equals 1.0.
func (s State) Equal(other State) bool {
	if s.typ != other.typ || !samePyJSON(s.stateObject(), other.stateObject()) {
		return false
	}
	if (s.policy == nil) != (other.policy == nil) {
		return false
	}
	if s.policy == nil {
		return true
	}
	mine, err := s.policy.MarshalJSON()
	if err != nil {
		return false
	}
	theirs, err := other.policy.MarshalJSON()
	if err != nil {
		return false
	}
	a, _ := readPyJSON(mine)
	b, _ := readPyJSON(theirs)
	return samePyJSON(a, b)
}

func (s State) stateObject() *pyJSONObject {
	if s.state == nil {
		return newPyJSONObject()
	}
	return s.state
}

// JSON is the State as Python's model_dump_json writes it, byte for byte. json.Marshal writes the same JSON, but
// escapes <, >, &, U+2028 and U+2029 as it does for any value; an Encoder with SetEscapeHTML(false) does not.
func (s State) JSON() ([]byte, error) { return s.MarshalJSON() }

// MarshalJSON writes {"type", "state", "sandbox_policy"} as Python's model_dump_json writes it.
func (s State) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteString(`{"type":`)
	writePyJSONString(&out, s.typ)
	out.WriteString(`,"state":`)
	writePyJSON(&out, s.stateObject())
	out.WriteString(`,"sandbox_policy":`)
	if s.policy == nil {
		out.WriteString("null")
	} else {
		policy, err := s.policy.MarshalJSON()
		if err != nil {
			return nil, err
		}
		out.Write(policy)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// UnmarshalJSON reads a State as DecodeState does.
func (s *State) UnmarshalJSON(data []byte) error {
	decoded, err := DecodeState(data)
	if err != nil {
		return err
	}
	*s = decoded
	return nil
}

// SandboxPolicy mirrors Python vibe_agents.sdk.authoring.sandbox_policy.SandboxPolicy: the network and header
// bindings of one sandbox, as they travel with its serialized state, and the origin of each secret the bindings
// name.
type SandboxPolicy struct {
	Network        Network
	HeaderBindings []SandboxHeaderBinding
	// SecretOrigins are written in the order a decoded policy read them; the keys a caller added after, sorted.
	SecretOrigins map[string]MistralSecret
	originOrder   []string
}

func (p SandboxPolicy) clone() SandboxPolicy {
	p.Network.Hosts = slices.Clone(p.Network.Hosts)
	p.HeaderBindings = slices.Clone(p.HeaderBindings)
	p.SecretOrigins = maps.Clone(p.SecretOrigins)
	p.originOrder = slices.Clone(p.originOrder)
	return p
}

// MarshalJSON writes {"network", "header_bindings", "secret_origins"} as Python writes them.
func (p SandboxPolicy) MarshalJSON() ([]byte, error) {
	bindings := p.HeaderBindings
	if bindings == nil {
		bindings = []SandboxHeaderBinding{}
	}
	network, err := json.Marshal(p.Network)
	if err != nil {
		return nil, err
	}
	headerBindings, err := json.Marshal(bindings)
	if err != nil {
		return nil, err
	}
	var origins bytes.Buffer
	origins.WriteByte('{')
	for i, name := range p.originNames() {
		if i > 0 {
			origins.WriteByte(',')
		}
		key, _ := json.Marshal(name)
		origins.Write(key)
		origins.WriteByte(':')
		secret, err := json.Marshal(p.SecretOrigins[name])
		if err != nil {
			return nil, err
		}
		origins.Write(secret)
	}
	origins.WriteByte('}')
	encoded := []byte(`{"network":` + string(network) + `,"header_bindings":` + string(headerBindings) +
		`,"secret_origins":` + origins.String() + `}`)
	canonical, _, err := canonicalPyJSON(encoded)
	return canonical, err
}

// originNames are the keys of SecretOrigins in their written order.
func (p SandboxPolicy) originNames() []string {
	var names []string
	seen := map[string]bool{}
	for _, name := range p.originOrder {
		if _, ok := p.SecretOrigins[name]; ok && !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	var rest []string
	for name := range p.SecretOrigins {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	return append(names, rest...)
}

// UnmarshalJSON reads a policy and refuses a field it does not have.
func (p *SandboxPolicy) UnmarshalJSON(data []byte) error {
	value, err := readPyJSON(data)
	if err != nil {
		return err
	}
	reader := &stateReader{}
	policy, err := reader.policy(value, "")
	if err != nil {
		return err
	}
	*p = *policy
	return nil
}

func decodeState(data []byte, saved bool) (State, error) {
	value, err := readPyJSON(data)
	if err != nil {
		return State{}, NewSdkError(err.Error())
	}
	reader := &stateReader{lenient: saved}
	state, err := reader.state(value)
	if err != nil {
		return State{}, err
	}
	if len(reader.ignored) > 0 {
		slices.Sort(reader.ignored)
		slog.Warn("saved_state_unknown_fields_ignored", slog.String("model", "SerializedUnifiedObject"),
			slog.Any("paths", reader.ignored))
	}
	return state, nil
}

// stateReader validates a decoded State as Python's models do: strictly, or leniently for a saved State, where a
// field this build does not have is ignored and its path recorded.
type stateReader struct {
	lenient bool
	ignored []string
}

func (r *stateReader) state(value any) (State, error) {
	object, ok := value.(*pyJSONObject)
	if !ok {
		return State{}, validationError("", "Input should be an object")
	}
	if err := r.fields(object, "", "type", "state", "sandbox_policy"); err != nil {
		return State{}, err
	}
	rawType, ok := object.get("type")
	if !ok {
		return State{}, validationError("type", "Field required")
	}
	typ, ok := rawType.(string)
	if !ok {
		return State{}, validationError("type", "Input should be a valid string")
	}
	rawState, ok := object.get("state")
	if !ok {
		return State{}, validationError("state", "Field required")
	}
	state, ok := rawState.(*pyJSONObject)
	if !ok {
		return State{}, validationError("state", "Input should be an object")
	}
	result := State{typ: typ, state: state}
	if rawPolicy, ok := object.get("sandbox_policy"); ok && rawPolicy != nil {
		policy, err := r.policy(rawPolicy, "sandbox_policy")
		if err != nil {
			return State{}, err
		}
		result.policy = policy
	}
	return result, nil
}

func (r *stateReader) policy(value any, loc string) (*SandboxPolicy, error) {
	object, ok := value.(*pyJSONObject)
	if !ok {
		return nil, validationError(loc, "Input should be an object")
	}
	if err := r.fields(object, loc, "network", "header_bindings", "secret_origins"); err != nil {
		return nil, err
	}
	policy := &SandboxPolicy{Network: NoNetwork(), SecretOrigins: map[string]MistralSecret{}}
	if raw, ok := object.get("network"); ok {
		network, err := r.network(raw, join(loc, "network"))
		if err != nil {
			return nil, err
		}
		policy.Network = network
	}
	if raw, ok := object.get("header_bindings"); ok {
		items, ok := raw.([]any)
		if !ok {
			return nil, validationError(join(loc, "header_bindings"), "Input should be a valid array")
		}
		for i, item := range items {
			binding, err := r.binding(item, join(loc, "header_bindings", strconv.Itoa(i)))
			if err != nil {
				return nil, err
			}
			policy.HeaderBindings = append(policy.HeaderBindings, binding)
		}
	}
	if raw, ok := object.get("secret_origins"); ok {
		origins, ok := raw.(*pyJSONObject)
		if !ok {
			return nil, validationError(join(loc, "secret_origins"), "Input should be an object")
		}
		for _, name := range origins.keys {
			secret, err := r.secret(origins.values[name], join(loc, "secret_origins", name))
			if err != nil {
				return nil, err
			}
			policy.SecretOrigins[name] = secret
			policy.originOrder = append(policy.originOrder, name)
		}
	}
	return policy, nil
}

func (r *stateReader) network(value any, loc string) (Network, error) {
	object, ok := value.(*pyJSONObject)
	if !ok {
		return Network{}, validationError(loc, "Input should be an object")
	}
	if err := r.fields(object, loc, "mode", "hosts"); err != nil {
		return Network{}, err
	}
	network := Network{Mode: NetworkNone}
	if raw, ok := object.get("mode"); ok {
		mode, _ := raw.(string)
		switch NetworkMode(mode) {
		case NetworkNone, NetworkAll, NetworkAllow:
			network.Mode = NetworkMode(mode)
		default:
			return Network{}, validationError(join(loc, "mode"), "Input should be 'none', 'all' or 'allow'")
		}
	}
	if raw, ok := object.get("hosts"); ok {
		if err := decodeInto(raw, &network.Hosts); err != nil {
			return Network{}, validationError(join(loc, "hosts"), "Input should be a valid list of strings")
		}
	}
	if err := network.normalize(); err != nil {
		return Network{}, validationError(loc, valueErrorText(err))
	}
	if network.Hosts == nil {
		network.Hosts = []string{}
	}
	return network, nil
}

var bindingKinds = []string{"header_binding", "github", "mistral_api", "workspace_header_bindings"}

func (r *stateReader) binding(value any, loc string) (SandboxHeaderBinding, error) {
	object, ok := value.(*pyJSONObject)
	if !ok {
		return nil, validationError(loc, "Input should be an object")
	}
	rawKind, ok := object.get("kind")
	kind, isString := rawKind.(string)
	if !ok || !isString {
		return nil, validationError(loc, "Unable to extract tag using discriminator 'kind'")
	}
	if !slices.Contains(bindingKinds, kind) {
		return nil, validationError(loc, fmt.Sprintf("Input tag %s found using 'kind' does not match any of the "+
			"expected tags: 'header_binding', 'github', 'mistral_api', 'workspace_header_bindings'", pyRepr(kind)))
	}
	loc = join(loc, kind)
	switch kind {
	case "header_binding":
		if err := r.fields(object, loc, "kind", "host", "header", "secret_name", "path_prefix", "prefix", "suffix"); err != nil {
			return nil, err
		}
		for _, required := range []string{"host", "header", "secret_name"} {
			if _, ok := object.get(required); !ok {
				return nil, validationError(join(loc, required), "Field required")
			}
		}
		var binding HeaderBinding
		if err := decodeInto(withoutKeys(object, "kind"), &binding); err != nil {
			return nil, validationError(loc, err.Error())
		}
		if err := binding.normalize(); err != nil {
			return nil, validationError(loc, valueErrorText(err))
		}
		return binding, nil
	case "github":
		if err := r.fields(object, loc, "kind", "repos", "ttl_seconds", "host"); err != nil {
			return nil, err
		}
		if _, ok := object.get("repos"); !ok {
			return nil, validationError(join(loc, "repos"), "Field required")
		}
		var binding GitHubBinding
		if err := decodeInto(withoutKeys(object, "kind"), &binding); err != nil {
			return nil, validationError(join(loc, "repos"), valueErrorText(err))
		}
		if err := binding.validate(); err != nil {
			return nil, validationError(loc, valueErrorText(err))
		}
		return binding, nil
	case "mistral_api":
		if err := r.fields(object, loc, "kind", "run_as", "ttl_seconds"); err != nil {
			return nil, err
		}
		var binding MistralApiBinding
		if err := decodeInto(withoutKeys(object, "kind"), &binding); err != nil {
			return nil, validationError(loc, err.Error())
		}
		if err := binding.validate(); err != nil {
			return nil, validationError(loc, valueErrorText(err))
		}
		return binding, nil
	}
	if err := r.fields(object, loc, "kind"); err != nil {
		return nil, err
	}
	return WorkspaceHeaderBindings{}, nil
}

func (r *stateReader) secret(value any, loc string) (MistralSecret, error) {
	object, ok := value.(*pyJSONObject)
	if !ok {
		return MistralSecret{}, validationError(loc, "Input should be an object")
	}
	if err := r.fields(object, loc, "kind", "ref", "worker_env"); err != nil {
		return MistralSecret{}, err
	}
	if kind, ok := object.get("kind"); ok && kind != "mistral" {
		return MistralSecret{}, validationError(join(loc, "kind"), "Input should be 'mistral'")
	}
	var secret MistralSecret
	if err := decodeInto(withoutKeys(object, "kind"), &secret); err != nil {
		return MistralSecret{}, validationError(loc, err.Error())
	}
	if err := secret.Validate(); err != nil {
		return MistralSecret{}, validationError(join(loc, "ref"), valueErrorText(err))
	}
	return secret, nil
}

// fields refuses, or for a saved State ignores, a key of object that is not one of allowed.
func (r *stateReader) fields(object *pyJSONObject, loc string, allowed ...string) error {
	for _, key := range object.keys {
		if slices.Contains(allowed, key) {
			continue
		}
		if !r.lenient {
			return validationError(join(loc, key), "Extra inputs are not permitted")
		}
		r.ignored = append(r.ignored, join(loc, key))
	}
	return nil
}

// validationError is a field Python's validation refuses, named by its location.
func validationError(loc, message string) error {
	if loc == "" {
		return NewSdkError(message)
	}
	return sdkErrorf("%s: %s", loc, message)
}

func valueErrorText(err error) string {
	if sdkErr, ok := err.(*SdkError); ok {
		return sdkErr.Message
	}
	return err.Error()
}

func join(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, ".")
}

func pyRepr(s string) string { return "'" + strings.ReplaceAll(s, "'", `\'`) + "'" }

func withoutKeys(object *pyJSONObject, keys ...string) *pyJSONObject {
	out := newPyJSONObject()
	for _, key := range object.keys {
		if !slices.Contains(keys, key) {
			out.set(key, object.values[key])
		}
	}
	return out
}

// decodeInto writes value back as JSON and decodes it into v.
func decodeInto(value any, v any) error {
	var out bytes.Buffer
	writePyJSON(&out, value)
	return json.Unmarshal(out.Bytes(), v)
}
