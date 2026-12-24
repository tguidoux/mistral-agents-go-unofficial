package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mustunderstand"
)

type deploy struct {
	AgentName  string           `json:"agent_name"`
	Connectors []map[string]any `json:"connectors"`
	HasCode    bool             `json:"has_code"`
	Sandbox    map[string]any   `json:"sandbox_config"`
}

func (deploy) MustUnderstandPaths() []string {
	return []string{"connectors", "has_code=true", "sandbox_config.*"}
}

func TestRequestListsOnlySentNonDefaultMarks(t *testing.T) {
	body, headers := mustunderstand.Request(deploy{AgentName: "a", HasCode: true}, nil)
	assert.Equal(t, "", headers.Get(mustunderstand.Header), "a field sent with its default is not listed")
	assert.NotContains(t, body, "connectors", "an empty marked list is left out of the body")

	body, headers = mustunderstand.Request(deploy{AgentName: "a", HasCode: false,
		Connectors: []map[string]any{{"connector_name": "x"}}}, nil)
	assert.Equal(t, "connectors, has_code", headers.Get(mustunderstand.Header))
	assert.JSONEq(t, `[{"connector_name":"x"}]`, string(body["connectors"]))
}

func TestAllowedPathNarrowsAMarkToItsSiblings(t *testing.T) {
	body := deploy{AgentName: "a", HasCode: true, Sandbox: map[string]any{"kind": "bashkit",
		"network": map[string]any{"allow": []any{"h"}}}}
	_, headers := mustunderstand.Request(body, []string{"sandbox_config.kind"})
	assert.Equal(t, "sandbox_config.network", headers.Get(mustunderstand.Header),
		"allowing one setting never unprotects its siblings")
}

func TestRefusalOfReadsMustUnderstandErrors(t *testing.T) {
	var detail any
	require.NoError(t, json.Unmarshal([]byte(`[{"type":"must_understand","msg":"nope","ctx":{"paths":["connectors"]}},
		{"type":"value_error","msg":"other","loc":["body","x"]}]`), &detail))
	refusal := mustunderstand.RefusalOf(422, detail)
	require.NotNil(t, refusal)
	assert.Equal(t, "nope", refusal.Message)
	assert.Equal(t, []string{"connectors"}, refusal.Paths)
	assert.Equal(t, "nope To let this control plane drop them for this run, pass "+
		"--allow-unsupported-settings connectors.", refusal.WithHint())
	assert.Nil(t, mustunderstand.RefusalOf(400, detail))
}
