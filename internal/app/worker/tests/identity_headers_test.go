package tests

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// identity_headers.json is written by testdata/identity_headers.py with the Python oracle.
//
//go:embed testdata/identity_headers.json
var identityHeadersOracle []byte

type identityOracle struct {
	Identities []struct {
		User        bool              `json:"user"`
		Training    bool              `json:"training"`
		Correlation *string           `json:"correlation"`
		Compliance  map[string]string `json:"compliance"`
		Identity    json.RawMessage   `json:"identity"`
	} `json:"identities"`
	StartHeaders []struct {
		Customer worker.CustomerMetadata `json:"customer"`
		Found    *bool                   `json:"found"`
		OptedOut bool                    `json:"opted_out"`
		Headers  map[string]string       `json:"headers"`
	} `json:"start_headers"`
	Bands []struct {
		Headers map[string]string `json:"headers"`
		Band    *string           `json:"band"`
		Merged  map[string]string `json:"merged"`
	} `json:"bands"`
}

const (
	oracleCustomer = "11111111-1111-4111-8111-111111111111"
	oracleOrg      = "22222222-2222-4222-8222-222222222222"
	oracleWS       = "33333333-3333-4333-8333-333333333333"
	oracleUser     = "44444444-4444-4444-8444-444444444444"
)

func TestCompletionIdentityHeadersMatchPython(t *testing.T) {
	var oracle identityOracle
	require.NoError(t, json.Unmarshal(identityHeadersOracle, &oracle))
	require.Len(t, oracle.Identities, 24)
	for _, c := range oracle.Identities {
		principal := sessionworkflow.Principal{CustomerID: oracleCustomer, OrganizationID: oracleOrg, WorkspaceID: oracleWS}
		if c.User {
			principal.UserID = oracleUser
		}
		identity := worker.CompletionIdentityForCaller(principal, c.Training, deref(c.Correlation), c.Compliance)
		got, err := json.Marshal(identity)
		require.NoError(t, err)
		assert.JSONEq(t, string(c.Identity), string(got), "user=%v training=%v correlation=%v compliance=%v",
			c.User, c.Training, c.Correlation, c.Compliance)
	}
}

func TestSessionStartHeadersMatchPython(t *testing.T) {
	var oracle identityOracle
	require.NoError(t, json.Unmarshal(identityHeadersOracle, &oracle))
	require.NotEmpty(t, oracle.StartHeaders)
	for _, c := range oracle.StartHeaders {
		caller := worker.SessionCaller{Customer: c.Customer, CustomerRecordFound: c.Found, UserOptedOutOfVibe: c.OptedOut}
		assert.Equal(t, c.Headers, caller.SessionStartHeaders(), "%+v found=%v opted_out=%v", c.Customer, c.Found, c.OptedOut)
	}
}

func TestUserBandMergeMatchesPython(t *testing.T) {
	var oracle identityOracle
	require.NoError(t, json.Unmarshal(identityHeadersOracle, &oracle))
	for _, c := range oracle.Bands {
		assert.Equal(t, c.Merged, worker.WithHigherBand(c.Headers, deref(c.Band)), "%v + %v", c.Headers, c.Band)
	}
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// gatewayRun runs one Turn through a fake completion gateway and returns the headers of its model call.
func gatewayRun(t *testing.T, options worker.Options, start sessionworkflow.SessionWorkflowStartInput,
	reader *worker.CompletionHeadersReader) http.Header {
	t.Helper()
	var mu sync.Mutex
	var seen []http.Header
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"x","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer gateway.Close()
	env := map[string]string{worker.UseIdentityHeadersEnv: "true", worker.CompletionGatewayAPIBaseEnv: gateway.URL}
	options.IdleTimeoutSeconds = 3600
	testEnv := newEnv(t, worker.WithCompletionIdentityForTest(options, func(name string) string { return env[name] }, reader))
	testEnv.RegisterDelayedCallback(func() {
		testEnv.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	testEnv.ExecuteWorkflow(testSessionWorkflow, start)
	require.NoError(t, testEnv.GetWorkflowError())
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, 1)
	return seen[0]
}

// bandPlane answers read_user_org_tier with a band and counts the reads.
type bandPlane struct {
	fakeControlPlane
	band  *string
	reads int
}

func (p *bandPlane) ReadUserOrgTier(context.Context, sessionworkflow.ReadUserOrgTierRequest) (sessionworkflow.ReadUserOrgTierResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return sessionworkflow.ReadUserOrgTierResult{OrgTier: p.band}, nil
}

func TestTrainingChoiceAndUserBandReachEachCompletion(t *testing.T) {
	agent, err := agents.New("mistral-small-latest", agents.WithBuiltins(*agents.BuiltinsNone()))
	require.NoError(t, err)
	principal := &sessionworkflow.Principal{CustomerID: oracleCustomer, OrganizationID: oracleOrg, WorkspaceID: oracleWS,
		UserID: oracleUser}
	t5 := "t5"
	newReader := func(users *[]string) *worker.CompletionHeadersReader {
		return &worker.CompletionHeadersReader{Read: func(_ context.Context, _, userID string) (map[string]string, error) {
			*users = append(*users, userID)
			return map[string]string{"x-internal-org-tier": "t2", "x-internal-org-is-no-log": "true"}, nil
		}}
	}
	start := startInput(agent, "hi")
	start.Principal = principal

	cases := []struct {
		name       string
		training   bool
		child      bool
		compliance map[string]string
		wantUser   string
		wantTier   string
		wantReads  int
	}{
		{name: "training off reads no user", wantTier: "t2"},
		{name: "training on: the root reads its user's band", training: true, wantUser: oracleUser, wantTier: "t5", wantReads: 1},
		{name: "a child keeps the customer's band", training: true, child: true, wantUser: oracleUser, wantTier: "t2"},
		{name: "compliance headers ride along", compliance: map[string]string{"x-internal-capture-training-data-vibe": "false"},
			wantTier: "t2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var users []string
			plane := &bandPlane{band: &t5}
			options := worker.Options{Agent: agent, ControlPlane: plane, SendsUserTrainingChoice: c.training}
			if c.compliance != nil {
				options.ComplianceHeaders = func(context.Context, sessionworkflow.Principal) (map[string]string, error) {
					return c.compliance, nil
				}
			}
			s := start
			if c.child {
				protocol := "session_v1"
				s.ChildSession = map[string]any{"session_id": "child"}
				s.SubagentPolicy = &sessionworkflow.SubagentPolicy{ConcurrentChildTurnLimit: 2, MaxDepth: 1}
				s.SessionProtocol = &protocol
			}
			headers := gatewayRun(t, options, s, newReader(&users))
			assert.Equal(t, []string{c.wantUser}, users, "the flags read for the call name the user only with the choice")
			assert.Equal(t, c.wantTier, headers.Get("x-internal-org-tier"))
			assert.Equal(t, "true", headers.Get("x-internal-org-is-no-log"))
			assert.Equal(t, c.wantReads, plane.reads)
			for key, value := range c.compliance {
				assert.Equal(t, value, headers.Get(key))
			}
		})
	}
}

func TestReadSessionCallerKeepsAnUnknownCustomerCautious(t *testing.T) {
	albe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/customer-metadata/known":
			fmt.Fprint(w, `{"capture_training_data_vibe": true, "no_log": false}`)
		case "/internal/customer-user-metadata/known/user":
			fmt.Fprint(w, `{"capture_training_data_vibe": false}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer albe.Close()
	settings := worker.AlbeSettings{APIURL: albe.URL, InternalServiceName: "svc"}
	known := worker.ReadSessionCaller(context.Background(), settings,
		sessionworkflow.Principal{CustomerID: "known", UserID: "user"})
	assert.Equal(t, map[string]string{"x-internal-capture-training-data-vibe": "false"}, known.SessionStartHeaders(),
		"the user's opt-out wins")
	unknown := worker.ReadSessionCaller(context.Background(), settings, sessionworkflow.Principal{CustomerID: "other"})
	assert.Equal(t, map[string]string{"x-internal-capture-training-data-opt-out": "true", "x-internal-org-is-no-log": "true",
		"x-internal-capture-training-data-vibe": "false"}, unknown.SessionStartHeaders())
}
