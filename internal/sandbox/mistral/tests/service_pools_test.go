package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/mistral"
)

// The pool names Python 1.2.1's service_pool_name gives (computed with the oracle).
func TestServicePoolNameMatchesPython(t *testing.T) {
	settings := mistral.Settings{}
	def := mistral.Definition{Image: "koyeb/sandbox", InstanceType: "medium", Region: "nl-north-1", NamePrefix: "x"}
	name, err := mistral.ServicePoolName(def, settings, "vibe")
	require.NoError(t, err)
	assert.Equal(t, "agt-vibe-5d731bd4b2d188b9", name)

	custom := mistral.Definition{Image: "img:1", InstanceType: "small", Region: "nl-north-1", NamePrefix: "x",
		Privileged: true, EnableMesh: true, Egress: sandbox.EgressPolicy{Mode: "custom", AllowCIDRs: []string{"10.0.0.0/8"}},
		Entrypoint: []string{"/bin/sh"}, Cmd: []string{"-c", "x"}, LimitRuntimeMemory: true}
	name, err = mistral.ServicePoolName(custom, mistral.Settings{RegistrySecret: "rs",
		ExtraEnv: map[string]string{"B": "é<&>", "A": "1"}}, "a-b")
	require.NoError(t, err)
	assert.Equal(t, "agt-a-b-0c27da471259321c", name)

	docker := mistral.Definition{Image: "img", InstanceType: "medium", Region: "na", NamePrefix: "x",
		Egress: sandbox.EgressPolicy{Mode: "allow_all"}, DockerDaemonEnabled: true}
	name, err = mistral.ServicePoolName(docker, settings, "z")
	require.NoError(t, err)
	assert.Equal(t, "agt-z-a375d6b81c915246", name)

	for _, scope := range []string{"Bad", "-a", "aaaaaaaaaaaaaaaaaaaaaaaaa"} {
		_, err := mistral.ServicePoolName(def, settings, scope)
		assert.EqualError(t, err, fmt.Sprintf("Service pool scope '%s' must be lowercase letters, digits and inner "+
			"hyphens, at most 24 characters", scope))
	}
}

// fakePools answers koyeb-sdk 1.7.0's service pool and claim endpoints.
type fakePools struct {
	mu       sync.Mutex
	pools    []map[string]any
	created  []map[string]any
	updated  map[string]map[string]any
	deleted  []string
	claims   []map[string]any
	claimFor func(body map[string]any) (int, map[string]any)
	listings []string
}

func (f *fakePools) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/service_pools", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.listings = append(f.listings, r.URL.RawQuery)
		name := r.URL.Query().Get("name")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		var matching []map[string]any
		for _, pool := range f.pools {
			if name == "" || pool["name"] == name {
				matching = append(matching, pool)
			}
		}
		if offset > len(matching) {
			offset = len(matching)
		}
		matching = matching[offset:]
		if limit > 0 && len(matching) > limit {
			matching = matching[:limit]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"service_pools": matching})
	})
	mux.HandleFunc("POST /v1/service_pools", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.created = append(f.created, body)
		pool := map[string]any{"id": fmt.Sprintf("new-%d", len(f.created)), "name": body["name"], "size": body["size"]}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"service_pool": pool})
	})
	mux.HandleFunc("PUT /v1/service_pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		if f.updated == nil {
			f.updated = map[string]map[string]any{}
		}
		f.updated[r.PathValue("id")] = body
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"service_pool": map[string]any{"id": r.PathValue("id")}})
	})
	mux.HandleFunc("DELETE /v1/service_pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.deleted = append(f.deleted, r.PathValue("id"))
		f.mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	})
	mux.HandleFunc("POST /v1/claim", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.claims = append(f.claims, body)
		claimFor := f.claimFor
		f.mu.Unlock()
		status, reply := claimFor(body)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(reply)
	})
	mux.HandleFunc("GET /v1/claims/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"claim": map[string]any{"id": r.PathValue("id"),
			"service_id": "svc-pool", "request_id": "req-1", "status": "FULFILLED"}})
	})
}

func TestSyncServicePools(t *testing.T) {
	f := &fakePools{}
	mux := http.NewServeMux()
	f.register(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	settings := mistral.Settings{Token: "tok", Host: server.URL}
	small := mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra", NamePrefix: "test",
		Egress: sandbox.EgressPolicy{Mode: "allow_all"}}
	large := small
	large.InstanceType = "large"
	smallName, err := mistral.ServicePoolName(small, settings, "vibe")
	require.NoError(t, err)
	assert.Equal(t, "agt-vibe-afcb90af0d12bf14", smallName)
	largeName, err := mistral.ServicePoolName(large, settings, "vibe")
	require.NoError(t, err)
	// The small pool exists with another size, twice: the lowest ID is kept and resized. The scope owns the
	// stale pool, not "agt-vibe-code-..." nor another scope's.
	f.pools = []map[string]any{
		{"id": "b", "name": smallName, "size": 1, "definition": map[string]any{"name": smallName}},
		{"id": "a", "name": smallName, "size": 1, "definition": map[string]any{"name": smallName}},
		{"id": "c", "name": "agt-vibe-0123456789abcdef", "size": 3},
		{"id": "d", "name": "agt-vibe-code-0123456789abcdef", "size": 3},
		{"id": "e", "name": "agt-other-0123456789abcdef", "size": 3},
	}
	synced, err := mistral.SyncServicePools(context.Background(), []mistral.PoolSize{{Definition: small, Size: 2},
		{Definition: large, Size: 1}}, "vibe", settings, server.Client())
	require.NoError(t, err)
	assert.Equal(t, []mistral.ServicePoolSync{{Name: smallName, Resized: true}, {Name: largeName, Created: true}},
		synced.Pools)
	sort.Strings(synced.Deleted)
	assert.Equal(t, []string{"agt-vibe-0123456789abcdef", smallName}, synced.Deleted)
	assert.Equal(t, map[string]any{"size": float64(2), "definition": map[string]any{"name": smallName}}, f.updated["a"])
	assert.ElementsMatch(t, []string{"b", "c"}, f.deleted)
	assert.Equal(t, []string{"limit=100&offset=0"}, f.listings)
	require.Len(t, f.created, 1)
	created := f.created[0]
	assert.Equal(t, largeName, created["name"])
	assert.Equal(t, float64(1), created["size"])
	// The definition koyeb-sdk 1.7.0's SandboxSpec(..., idle_timeout=0, enable_light_sleep=False) gives.
	definition, _ := json.Marshal(created["definition"])
	assert.JSONEq(t, `{"docker": {"image": "test/image", "privileged": false}, "env": [],
		"instance_types": [{"type": "large"}], "mesh": "DEPLOYMENT_MESH_DISABLED", "name": "`+largeName+`",
		"ports": [{"port": 3030, "protocol": "http"}, {"port": 3031, "protocol": "http"}], "regions": ["fra"],
		"routes": [{"path": "/koyeb-sandbox/", "port": 3030}, {"path": "/", "port": 3031}],
		"scalings": [{"max": 1, "min": 1}], "type": "SANDBOX"}`, string(definition))

	_, err = mistral.SyncServicePools(context.Background(), []mistral.PoolSize{{Definition: small, Size: -1}}, "vibe",
		settings, server.Client())
	assert.EqualError(t, err, "Service pool size must be at least 0, got [-1]")
	_, err = mistral.SyncServicePools(context.Background(), []mistral.PoolSize{{Definition: small, Size: 1},
		{Definition: small, Size: 2}}, "vibe", settings, server.Client())
	assert.EqualError(t, err, fmt.Sprintf("Two definitions name the same service pool: ['%s', '%s']", smallName,
		smallName))
}

// newPoolSandbox serves both the Koyeb fake and the pool endpoints on one server.
func newPoolSandbox(t *testing.T, claimFor func(map[string]any) (int, map[string]any)) (*fakeKoyeb, *fakePools,
	*mistral.Sandbox) {
	t.Helper()
	mistral.ResetServicePoolCache()
	k := newKoyeb(t)
	f := &fakePools{claimFor: claimFor}
	f.register(k.mux)
	settings := mistral.Settings{Token: "tok", Host: k.server.URL, ServicePoolScope: "vibe"}
	def := mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra", NamePrefix: "test",
		TTLSeconds: 600, Egress: sandbox.EgressPolicy{Mode: "allow_all"}}
	name, err := mistral.ServicePoolName(def, settings, "vibe")
	require.NoError(t, err)
	f.pools = []map[string]any{{"id": "pool-2", "name": name}, {"id": "pool-1", "name": name}}
	s := mistral.New(def, settings)
	s.HTTP = k.server.Client()
	s.RootSessionID = "root-session"
	fakeClock(s)
	return k, f, s
}

// TestKoyebClaimsFromServicePool takes a waiting sandbox from the pool instead of creating one, and records it.
func TestKoyebClaimsFromServicePool(t *testing.T) {
	recorder := &recordingMetrics{}
	k, f, s := newPoolSandbox(t, func(map[string]any) (int, map[string]any) {
		return http.StatusOK, map[string]any{"claim_id": "claim-1", "service_id": "svc-pool", "prewarmed": true}
	})
	s.Metrics = recorder
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	k.mu.Lock()
	assert.Zero(t, k.apps, "a claimed sandbox creates no app")
	k.mu.Unlock()
	require.Len(t, f.claims, 1)
	assert.Equal(t, "pool-1", f.claims[0]["pool_id"], "the lowest ID of the name")
	assert.Equal(t, "test-57498acbb8625603-g1-a1", f.claims[0]["request_id"], "the sandbox name")
	state := sandbox.State(s.State())
	assert.Equal(t, "claim-1", state.String("claim_id"))
	assert.Equal(t, "svc-pool", state.String("service_id"))
	assert.Equal(t, []string{"mistral service_pool_warm success none"}, recorder.creates)

	record, err := mistral.ReadClaim(context.Background(), "claim-1", mistral.APIAccess{Token: "tok",
		Host: k.server.URL}, k.server.Client())
	require.NoError(t, err)
	assert.Equal(t, mistral.ClaimRecord{ServiceID: "svc-pool", RequestID: "req-1"}, record)
}

// TestKoyebServicePoolClaimFallsBack creates the sandbox when the claim fails for good.
func TestKoyebServicePoolClaimFallsBack(t *testing.T) {
	calls := 0
	k, f, s := newPoolSandbox(t, func(map[string]any) (int, map[string]any) {
		calls++
		if calls == 1 {
			return http.StatusServiceUnavailable, map[string]any{"code": "unavailable"}
		}
		return http.StatusBadRequest, map[string]any{"code": "invalid"}
	})
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	assert.Len(t, f.claims, 2, "a 503 is retried, a 400 is not")
	k.mu.Lock()
	assert.Equal(t, 1, k.apps, "the sandbox was created")
	k.mu.Unlock()
}

// recordingMetrics records the sandbox metrics as "kind source outcome reason".
type recordingMetrics struct {
	mu      sync.Mutex
	creates []string
}

func (r *recordingMetrics) RecordSandboxCreate(kind, source, outcome, reason string, _ bool, _ float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.creates = append(r.creates, kind+" "+source+" "+outcome+" "+reason)
}

func (r *recordingMetrics) RecordSandboxExec(string, string, float64) {}

// TestSettingsFromEnv reads the variables Python's KoyebSandboxRuntimeSettings reads, older names included.
func TestSettingsFromEnv(t *testing.T) {
	t.Setenv("AGENTS_SDK_KOYEB_SANDBOX_EXTRA_ENV", `{"A":"1"}`)
	t.Setenv("AGENTS_SDK_KOYEB_SERVICE_POOL_SCOPE", " ")
	t.Setenv("NUAGE_KOYEB_SANDBOX_REGISTRY_SECRET", "rs")
	t.Setenv("KOYEB_API_KEY", "k")
	settings, err := mistral.SettingsFromEnv()
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"A": "1"}, settings.ExtraEnv)
	assert.Equal(t, "", settings.ServicePoolScope)
	assert.Equal(t, "rs", settings.RegistrySecret)
	assert.Equal(t, "k", settings.Token)
	access, err := settings.APIAccess("")
	require.NoError(t, err)
	assert.Equal(t, "https://app.koyeb.com", access.Host)
}
