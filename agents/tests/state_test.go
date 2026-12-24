package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// The expected outputs below are what Python mistralai-agents 1.2.1 writes for the same input:
// agents.State.model_validate_json(input).model_dump_json().
func TestStateWritesTheJSONPythonWrites(t *testing.T) {
	cases := []struct{ name, input, python string }{
		{
			"numbers, escapes and non-ASCII",
			`{"type":"m:Q","state":{"z":1e2,"a":1.0,"b":1e20,"c":0.1,"d":1.5e-7,"e":"\u00e9<>&\u2028\/","f":12345678901234567890,"g":-0.0,"h":[],"i":{},"j":1E400}}`,
			`{"type":"m:Q","state":{"z":100.0,"a":1.0,"b":1e+20,"c":0.1,"d":1.5e-7,"e":"é<>&` + "\u2028" + `/","f":12345678901234567890,"g":-0.0,"h":[],"i":{},"j":null},"sandbox_policy":null}`,
		},
		{
			"a repeated key keeps its first place and its last value",
			`{"type":"t","state":{"b":1,"a":2,"b":3}}`,
			`{"type":"t","state":{"b":3,"a":2},"sandbox_policy":null}`,
		},
		{
			"nested values",
			`{"type":"t","state":{"x":[1.0,2,{"y":3.25e-5,"z":true,"w":null}]},"sandbox_policy":null}`,
			`{"type":"t","state":{"x":[1.0,2,{"y":0.0000325,"z":true,"w":null}]},"sandbox_policy":null}`,
		},
		{
			"control characters",
			`{"type":"t","state":{"x":"\ud83d\ude00\u0000\u001f\u007f\b\f\n\r\t\"\\"}}`,
			`{"type":"t","state":{"x":"😀\u0000\u001f` + "\u007f" + `\b\f\n\r\t\"\\"},"sandbox_policy":null}`,
		},
		{
			"float thresholds",
			`{"type":"t","state":{"x":-0,"y":1.5e-5,"z":1e-5,"w":1e15,"v":1e16,"u":-2.5e-6,"a":9.999e-6,"b":1.0000001e-5,"c":9.999999999999999e15,"d":5e-324,"e":1.7976931348623157e308,"f":123456789012345678.0}}`,
			`{"type":"t","state":{"x":0,"y":0.000015,"z":0.00001,"w":1000000000000000.0,"v":1e+16,"u":-2.5e-6,"a":9.999e-6,"b":0.000010000001,"c":1e+16,"d":5e-324,"e":1.7976931348623157e+308,"f":1.2345678901234568e+17},"sandbox_policy":null}`,
		},
		{
			"a sandbox policy is normalized and written in full",
			`{"type":"t","state":{},"sandbox_policy":{"network":{"mode":"allow","hosts":["A.com"]},"secret_origins":{"Z":{"ref":"secret:workspace:Z"},"A":{"kind":"mistral","worker_env":true}},"header_bindings":[{"kind":"header_binding","host":"API.x.com","header":"Authorization","secret_name":"Z","prefix":"Bearer "},{"kind":"github","repos":["o/r"]},{"kind":"mistral_api","ttl_seconds":600},{"kind":"workspace_header_bindings"}]}}`,
			`{"type":"t","state":{},"sandbox_policy":{"network":{"mode":"allow","hosts":["a.com"]},"header_bindings":[{"kind":"header_binding","host":"api.x.com","header":"Authorization","secret_name":"Z","path_prefix":"/","prefix":"Bearer ","suffix":""},{"kind":"github","repos":["o/r"],"ttl_seconds":3600,"host":"github.com"},{"kind":"mistral_api","run_as":"auto","ttl_seconds":600},{"kind":"workspace_header_bindings"}],"secret_origins":{"Z":{"kind":"mistral","ref":"secret:workspace:Z","worker_env":false},"A":{"kind":"mistral","ref":null,"worker_env":true}}}}`,
		},
		{
			"an empty policy",
			`{"type":"m:Q","state":{},"sandbox_policy":{}}`,
			`{"type":"m:Q","state":{},"sandbox_policy":{"network":{"mode":"none","hosts":[]},"header_bindings":[],"secret_origins":{}}}`,
		},
		{
			"github repos all",
			`{"type":"m:Q","state":{"k":"v"},"sandbox_policy":{"header_bindings":[{"kind":"github","repos":"all"}]}}`,
			`{"type":"m:Q","state":{"k":"v"},"sandbox_policy":{"network":{"mode":"none","hosts":[]},"header_bindings":[{"kind":"github","repos":"all","ttl_seconds":3600,"host":"github.com"}],"secret_origins":{}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, err := agents.DecodeState([]byte(tc.input))
			require.NoError(t, err)
			encoded, err := state.JSON()
			require.NoError(t, err)
			assert.Equal(t, tc.python, string(encoded))
			// What it writes reads back, and is written again the same; json.Marshal writes the same JSON value.
			again, err := agents.DecodeState(encoded)
			require.NoError(t, err)
			rewritten, err := again.JSON()
			require.NoError(t, err)
			assert.Equal(t, string(encoded), string(rewritten))
			marshalled, err := json.Marshal(state)
			require.NoError(t, err)
			assert.JSONEq(t, tc.python, string(marshalled))
		})
	}
}

func TestStateRefusesWhatPythonRefuses(t *testing.T) {
	cases := []struct{ input, message string }{
		{`{"type":"x"}`, "state: Field required"},
		{`{"state":{}}`, "type: Field required"},
		{`{"type":"x","state":{},"extra":1}`, "extra: Extra inputs are not permitted"},
		{`{"type":1,"state":{}}`, "type: Input should be a valid string"},
		{`{"type":null,"state":{}}`, "type: Input should be a valid string"},
		{`{"type":"x","state":[]}`, "state: Input should be an object"},
		{`{"type":"x","state":null}`, "state: Input should be an object"},
		{`[]`, "Input should be an object"},
		{`{"type":"t","state":{},"sandbox_policy":[]}`, "sandbox_policy: Input should be an object"},
		{`{"type":"t","state":{},"sandbox_policy":{"extra":1}}`, "sandbox_policy.extra: Extra inputs are not permitted"},
		{`{"type":"t","state":{},"sandbox_policy":{"network":{"mode":"bogus"}}}`,
			"sandbox_policy.network.mode: Input should be 'none', 'all' or 'allow'"},
		{`{"type":"t","state":{},"sandbox_policy":{"network":{"mode":"allow","hosts":[]}}}`,
			"sandbox_policy.network: Network.allow needs at least one host; use Network.none() instead"},
		{`{"type":"t","state":{},"sandbox_policy":{"network":{"mode":"none","hosts":["a.com"]}}}`,
			"sandbox_policy.network: hosts is only valid with Network.allow, not Network.none()"},
		{`{"type":"t","state":{},"sandbox_policy":{"header_bindings":[{"host":"a"}]}}`,
			"sandbox_policy.header_bindings.0: Unable to extract tag using discriminator 'kind'"},
		{`{"type":"t","state":{},"sandbox_policy":{"header_bindings":[{"kind":"zzz"}]}}`,
			"sandbox_policy.header_bindings.0: Input tag 'zzz' found using 'kind' does not match any of the expected " +
				"tags: 'header_binding', 'github', 'mistral_api', 'workspace_header_bindings'"},
		{`{"type":"t","state":{},"sandbox_policy":{"header_bindings":[{"kind":"github","repos":[]}]}}`,
			`repos needs at least one repository; pass repos="all" for every repository`},
		{`{"type":"t","state":{},"sandbox_policy":{"header_bindings":[{"kind":"github","repos":"x"}]}}`,
			`repos takes a sequence of repositories or "all": write repos=('x',)`},
		{`{"type":"t","state":{},"sandbox_policy":{"header_bindings":[{"kind":"mistral_api","ttl_seconds":10}]}}`,
			"Input should be greater than 300"},
		{`{"type":"t","state":{},"sandbox_policy":{"header_bindings":[{"kind":"header_binding","host":"a.com","header":"X","secret_name":"S","extra":1}]}}`,
			"sandbox_policy.header_bindings.0.header_binding.extra: Extra inputs are not permitted"},
		{`{"type":"t","state":{},"sandbox_policy":{"secret_origins":{"A":{"kind":"other"}}}}`,
			"sandbox_policy.secret_origins.A.kind: Input should be 'mistral'"},
		{`{"type":"t","state":{},"sandbox_policy":{"secret_origins":{"A":{"kind":"mistral","ref":"bad"}}}}`,
			"sandbox_policy.secret_origins.A.ref: MistralSecret ref must point at a secret reference"},
	}
	for _, tc := range cases {
		_, err := agents.DecodeState([]byte(tc.input))
		require.Error(t, err, tc.input)
		var sdkErr *agents.SdkError
		assert.ErrorAs(t, err, &sdkErr, tc.input)
		assert.Contains(t, err.Error(), tc.message, tc.input)
	}
}

// A saved State, maybe of another build, ignores the fields this build does not have (Python validate_saved_state).
func TestDecodeSavedStateIgnoresUnknownFields(t *testing.T) {
	state, err := agents.DecodeSavedState([]byte(`{"type":"t","state":{"x":{"y":1}},"zz":1,"sandbox_policy":` +
		`{"header_bindings":[{"kind":"github","repos":"all","new":1}],"secret_origins":{"A":{"kind":"mistral","v2":true}}}}`))
	require.NoError(t, err)
	encoded, err := state.JSON()
	require.NoError(t, err)
	assert.Equal(t, `{"type":"t","state":{"x":{"y":1}},"sandbox_policy":{"network":{"mode":"none","hosts":[]},`+
		`"header_bindings":[{"kind":"github","repos":"all","ttl_seconds":3600,"host":"github.com"}],`+
		`"secret_origins":{"A":{"kind":"mistral","ref":null,"worker_env":false}}}}`, string(encoded))
	_, err = agents.DecodeSavedState([]byte(`{"type":"t"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "state: Field required")
}

func TestStateComparesAsPythonDoes(t *testing.T) {
	read := func(input string) agents.State {
		state, err := agents.DecodeState([]byte(input))
		require.NoError(t, err)
		return state
	}
	a := read(`{"type":"t","state":{"a":1,"b":[2]}}`)
	assert.True(t, a.Equal(read(`{"type":"t","state":{"b":[2.0],"a":1.0}}`)))
	assert.False(t, a.Equal(read(`{"type":"t","state":{"a":2,"b":[2]}}`)))
	assert.False(t, read(`{"type":"t","state":{}}`).Equal(read(`{"type":"t","state":{},"sandbox_policy":{}}`)))
	// As in Python, a float that is not finite is saved as null, so the saved State differs from the one read.
	infinite := read(`{"type":"t","state":{"j":1E400}}`)
	encoded, err := infinite.JSON()
	require.NoError(t, err)
	assert.False(t, infinite.Equal(read(string(encoded))))
}

func TestNewStateBuildsAStateFromGoValues(t *testing.T) {
	network, err := agents.AllowNetwork("Example.com:443")
	require.NoError(t, err)
	secret, err := agents.WorkspaceSecret("TOK", false)
	require.NoError(t, err)
	policy := &agents.SandboxPolicy{Network: network, HeaderBindings: []agents.SandboxHeaderBinding{
		agents.HeaderBinding{Host: "api.x.com", Header: "Authorization", SecretName: "TOK", Prefix: "Bearer "},
		agents.GitHubBinding{AllRepos: true}, agents.MistralApiBinding{}, agents.WorkspaceHeaderBindings{},
	}, SecretOrigins: map[string]agents.MistralSecret{"TOK": secret}}
	state, err := agents.NewState("m:Q", map[string]any{"k": "v"}, policy)
	require.NoError(t, err)
	encoded, err := state.JSON()
	require.NoError(t, err)
	// Python: State(type="m:Q", state={"k": "v"}, sandbox_policy=SandboxPolicy(network=Network.allow(hosts=[
	// "Example.com:443"]), header_bindings=(HeaderBinding(host="api.x.com", header="Authorization",
	// secret_name="TOK", prefix="Bearer "), GitHubBinding(repos="all"), MistralApiBinding(),
	// WorkspaceHeaderBindings()), secret_origins={"TOK": MistralSecret.workspace("TOK")})).model_dump_json()
	assert.Equal(t, `{"type":"m:Q","state":{"k":"v"},"sandbox_policy":{"network":{"mode":"allow","hosts":["example.com:443"]},`+
		`"header_bindings":[{"kind":"header_binding","host":"api.x.com","header":"Authorization","secret_name":"TOK",`+
		`"path_prefix":"/","prefix":"Bearer ","suffix":""},{"kind":"github","repos":"all","ttl_seconds":3600,`+
		`"host":"github.com"},{"kind":"mistral_api","run_as":"auto","ttl_seconds":3600},{"kind":"workspace_header_bindings"}],`+
		`"secret_origins":{"TOK":{"kind":"mistral","ref":"secret:workspace:TOK","worker_env":false}}}}`, string(encoded))

	assert.Equal(t, "m:Q", state.Type())
	assert.Equal(t, []string{"k"}, state.Keys())
	value, ok := state.Value("k")
	require.True(t, ok)
	assert.JSONEq(t, `"v"`, string(value))
	var decoded struct {
		K string `json:"k"`
	}
	require.NoError(t, state.Decode(&decoded))
	assert.Equal(t, "v", decoded.K)
	require.NotNil(t, state.SandboxPolicy())
	assert.Equal(t, agents.NetworkAllow, state.SandboxPolicy().Network.Mode)

	_, err = agents.NewState("m:Q", []int{1}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "state: Input should be an object")
}
