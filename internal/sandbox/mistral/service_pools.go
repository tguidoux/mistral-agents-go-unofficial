package mistral

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// Koyeb service pools: sandboxes Koyeb keeps ready for one sandbox definition (Python koyeb_service_pools.py, over
// koyeb-sdk's service pool and pool claim API: /v1/service_pools and /v1/claim).

// ServicePoolNamePrefix starts the name of every pool the SDK owns.
const ServicePoolNamePrefix = "agt-"

const (
	scopeMaxLength = 24
	digestLength   = 16
	listPageSize   = 100
	// poolIDTTL is how long a pool's ID is trusted: a release creates the next definition's pool, and a stale ID
	// only costs one failed claim and a create.
	poolIDTTL = 60 * time.Second
	// errorBodyMaxLength is how much of a Koyeb error body a log keeps.
	errorBodyMaxLength = 500
	// claimAttempts and claimRetryDelay are koyeb-sdk's claim retries: a 429 or 5xx is retried after
	// claimRetryDelay times the attempt number.
	claimAttempts   = 3
	claimRetryDelay = time.Second
)

var scopePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// The pool IDs by name, and the names found missing, each until a deadline (Python _pool_ids, _missing_pools).
var (
	poolCacheMu  sync.Mutex
	poolIDs      = map[string]cachedPoolID{}
	missingPools = map[string]time.Time{}
)

type cachedPoolID struct {
	id    string
	until time.Time
}

// ResetServicePoolCache forgets every cached pool ID, for tests.
func ResetServicePoolCache() {
	poolCacheMu.Lock()
	defer poolCacheMu.Unlock()
	poolIDs = map[string]cachedPoolID{}
	missingPools = map[string]time.Time{}
}

// ServicePoolSync is what SyncServicePools did to one pool.
type ServicePoolSync struct {
	Name    string
	Created bool
	Resized bool
}

// ServicePoolsSync is what SyncServicePools did.
type ServicePoolsSync struct {
	Pools   []ServicePoolSync
	Deleted []string
}

// ServicePoolClaim is a sandbox claimed from a pool.
type ServicePoolClaim struct {
	ClaimID   string
	ServiceID string
	Prewarmed bool
}

// ClaimRecord is the service and request ID Koyeb recorded for a claim.
type ClaimRecord struct {
	ServiceID string
	RequestID string
}

// PoolSize is a definition and the number of sandboxes its pool keeps ready.
type PoolSize struct {
	Definition Definition
	Size       int
}

// serviceSpec is the create arguments fixed for a sandbox's life (Python koyeb_service_spec): a pool is created
// from the same ones, and they name it.
type serviceSpec struct {
	Image             string
	InstanceType      string
	Region            string
	Env               map[string]string
	RegistrySecret    string
	Privileged        bool
	BlockNetwork      bool
	OutboundAllowlist []string
	CustomEgress      bool
	EnableMesh        bool
	Entrypoint        []string
	Args              []string
}

func koyebServiceSpec(def Definition, settings Settings) serviceSpec {
	env := map[string]string{}
	for key, value := range settings.ExtraEnv {
		env[key] = value
	}
	if def.LimitRuntimeMemory {
		env = sandbox.WithRuntimeMemoryLimits(env, def.InstanceType)
	}
	spec := serviceSpec{Image: def.Image, InstanceType: def.InstanceType, Region: def.Region, Env: env,
		RegistrySecret: settings.RegistrySecret, Privileged: def.Privileged || def.DockerDaemonEnabled,
		BlockNetwork: def.Egress.Mode == "block_all", CustomEgress: def.Egress.Mode == "custom",
		EnableMesh: def.EnableMesh, Entrypoint: def.Entrypoint, Args: def.Cmd}
	if spec.CustomEgress {
		spec.OutboundAllowlist = append([]string{}, def.Egress.AllowCIDRs...)
	}
	return spec
}

// specDocument is the spec as Python's json.dumps(koyeb_service_spec(...), sort_keys=True) hashes it.
func (s serviceSpec) specDocument() map[string]any {
	doc := map[string]any{"image": s.Image, "instance_type": s.InstanceType, "region": s.Region, "env": nil,
		"registry_secret": nil, "privileged": s.Privileged, "block_network": s.BlockNetwork,
		"outbound_allowlist": nil, "enable_mesh": s.EnableMesh}
	if len(s.Env) > 0 {
		env := map[string]any{}
		for key, value := range s.Env {
			env[key] = value
		}
		doc["env"] = env
	}
	if s.RegistrySecret != "" {
		doc["registry_secret"] = s.RegistrySecret
	}
	if s.CustomEgress {
		allow := make([]any, len(s.OutboundAllowlist))
		for i, cidr := range s.OutboundAllowlist {
			allow[i] = cidr
		}
		doc["outbound_allowlist"] = allow
	}
	// Only when set, so the pools of a sandbox that sets neither keep their names.
	if s.Entrypoint != nil {
		doc["entrypoint"] = stringsToAny(s.Entrypoint)
	}
	if s.Args != nil {
		doc["args"] = stringsToAny(s.Args)
	}
	return doc
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

// ServicePoolName names the pool of def under scope (Python service_pool_name): anything Koyeb fixes when it
// creates a pool changes it.
func ServicePoolName(def Definition, settings Settings, scope string) (string, error) {
	if len(scope) > scopeMaxLength || !scopePattern.MatchString(scope) {
		return "", fmt.Errorf("Service pool scope %s must be lowercase letters, digits and inner hyphens, at most %d "+
			"characters", pyfmt.Repr(scope), scopeMaxLength)
	}
	def.FillDefaults()
	sum := sha256.Sum256([]byte(pythonJSONDumps(koyebServiceSpec(def, settings).specDocument())))
	return scopePrefix(scope) + hex.EncodeToString(sum[:])[:digestLength], nil
}

func scopePrefix(scope string) string { return ServicePoolNamePrefix + scope + "-" }

// ownedNamePattern matches the whole name, not the prefix: scope "vibe" must not own "agt-vibe-code-<digest>".
func ownedNamePattern(scope string) *regexp.Regexp {
	return regexp.MustCompile("^" + regexp.QuoteMeta(scopePrefix(scope)) + "[0-9a-f]{" + strconv.Itoa(digestLength) + "}$")
}

// poolDefinition is the deployment definition of a pool's sandboxes (Python _create_pool): a sandbox waiting in the
// pool must not sleep or scale to zero before it is claimed.
func poolDefinition(spec serviceSpec, name string) (map[string]any, error) {
	return deploymentDefinition(spec, name, nil, 0, false)
}

// servicePool is a pool as Koyeb lists it.
type servicePool struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Size       int             `json:"size"`
	Definition json.RawMessage `json:"definition"`
}

// koyebAPI calls the Koyeb API with one credential.
type koyebAPI struct {
	http    *http.Client
	access  APIAccess
	timeout time.Duration
	sleep   func(time.Duration)
}

func (k koyebAPI) do(ctx context.Context, method, path string, body, out any) error {
	timeout := k.timeout
	if timeout <= 0 {
		timeout = apiCallTimeout
	}
	client := k.http
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, status, err := sandbox.DoJSON(ctx, client, method, k.access.Host+path, k.access.Token, body)
	if err != nil {
		return err
	}
	if status >= 400 {
		return &APIError{StatusCode: status, Body: string(raw)}
	}
	return sandbox.DecodeJSON(raw, out)
}

func (k koyebAPI) listPools(ctx context.Context, query url.Values) ([]servicePool, error) {
	var reply struct {
		ServicePools []servicePool `json:"service_pools"`
	}
	path := "/v1/service_pools"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	if err := k.do(ctx, http.MethodGet, path, nil, &reply); err != nil {
		return nil, &ServicePoolError{Message: "Failed to list service pools: " + err.Error(), Cause: err}
	}
	return reply.ServicePools, nil
}

// ServicePoolError is koyeb-sdk's ServicePoolError: a service pool call the API refused.
type ServicePoolError struct {
	Message string
	Cause   error
}

func (e *ServicePoolError) Error() string { return e.Message }
func (e *ServicePoolError) Unwrap() error { return e.Cause }

// PoolClaimError is koyeb-sdk's PoolClaimError: a claim the API refused, or answered without a sandbox.
type PoolClaimError struct {
	Message string
	Cause   error
}

func (e *PoolClaimError) Error() string { return e.Message }
func (e *PoolClaimError) Unwrap() error { return e.Cause }

// SyncServicePools makes the pool of each definition hold its size of sandboxes, and deletes every other pool of
// scope (Python sync_service_pools). A delete removes the pool's unclaimed sandboxes; those already claimed keep
// running. A pool that fails to sync or to delete does not stop the others: the first failure is returned once
// they are done.
func SyncServicePools(ctx context.Context, pools []PoolSize, scope string, settings Settings,
	client *http.Client) (ServicePoolsSync, error) {
	sizes := make([]string, len(pools))
	negative := false
	for i, pool := range pools {
		sizes[i] = strconv.Itoa(pool.Size)
		negative = negative || pool.Size < 0
	}
	if negative {
		return ServicePoolsSync{}, fmt.Errorf("Service pool size must be at least 0, got [%s]", strings.Join(sizes, ", "))
	}
	names := make([]string, len(pools))
	seen := map[string]bool{}
	duplicate := false
	for i, pool := range pools {
		name, err := ServicePoolName(pool.Definition, settings, scope)
		if err != nil {
			return ServicePoolsSync{}, err
		}
		names[i] = name
		duplicate = duplicate || seen[name]
		seen[name] = true
	}
	if duplicate {
		return ServicePoolsSync{}, fmt.Errorf("Two definitions name the same service pool: %s", pyfmt.ListRepr(names))
	}
	access, err := settings.APIAccess("")
	if err != nil {
		return ServicePoolsSync{}, err
	}
	api := koyebAPI{http: client, access: access}
	owned, err := listOwnedPools(ctx, api, scope)
	if err != nil {
		return ServicePoolsSync{}, err
	}
	// The lowest ID of each wanted name, should Koyeb ever hold two pools of one name.
	kept := map[string]servicePool{}
	for i := len(owned) - 1; i >= 0; i-- {
		if seen[owned[i].Name] {
			kept[owned[i].Name] = owned[i]
		}
	}
	var result ServicePoolsSync
	var failures []error
	for i, pool := range pools {
		name := names[i]
		current, exists := kept[name]
		created, resized := false, false
		var syncErr error
		if !exists {
			def := pool.Definition
			def.FillDefaults()
			current, syncErr = createPool(ctx, api, koyebServiceSpec(def, settings), name, pool.Size)
			created = syncErr == nil
		} else if current.Size != pool.Size {
			syncErr = resizePool(ctx, api, current, pool.Size)
			resized = syncErr == nil
		}
		if syncErr != nil {
			slog.Warn("koyeb_service_pool_sync_failed", append([]any{"pool_name", name, "instance_type",
				pool.Definition.InstanceType, "size", pool.Size}, koyebErrorFields(syncErr)...)...)
			failures = append(failures, syncErr)
			continue
		}
		result.Pools = append(result.Pools, ServicePoolSync{Name: name, Created: created, Resized: resized})
		slog.Info("koyeb_service_pool_synced", "pool_name", name, "pool_id", current.ID, "size", pool.Size,
			"created", created, "resized", resized)
	}
	keptIDs := map[string]bool{}
	for _, pool := range kept {
		keptIDs[pool.ID] = true
	}
	for _, pool := range owned {
		if keptIDs[pool.ID] {
			continue
		}
		if err := api.do(ctx, http.MethodDelete, "/v1/service_pools/"+url.PathEscape(pool.ID), nil, nil); err != nil {
			slog.Warn("koyeb_service_pool_delete_failed", append([]any{"pool_name", pool.Name},
				koyebErrorFields(err)...)...)
			failures = append(failures, err)
			continue
		}
		result.Deleted = append(result.Deleted, pool.Name)
	}
	slog.Info("koyeb_service_pools_deleted", "scope", scope, "deleted", result.Deleted)
	if len(failures) > 0 {
		return ServicePoolsSync{}, failures[0]
	}
	return result, nil
}

// listOwnedPools lists every pool, a page at a time, and keeps those scope owns, by ID.
func listOwnedPools(ctx context.Context, api koyebAPI, scope string) ([]servicePool, error) {
	owned := ownedNamePattern(scope)
	var all []servicePool
	for {
		page, err := api.listPools(ctx, url.Values{"limit": {strconv.Itoa(listPageSize)},
			"offset": {strconv.Itoa(len(all))}})
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) < listPageSize {
			break
		}
	}
	var mine []servicePool
	for _, pool := range all {
		if owned.MatchString(pool.Name) {
			mine = append(mine, pool)
		}
	}
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].ID < mine[j].ID })
	return mine, nil
}

// createPool creates a pool through the API, which can set the mesh its sandboxes share with created ones.
func createPool(ctx context.Context, api koyebAPI, spec serviceSpec, name string, size int) (servicePool, error) {
	definition, err := poolDefinition(spec, name)
	if err != nil {
		return servicePool{}, err
	}
	var reply struct {
		ServicePool servicePool `json:"service_pool"`
	}
	if err := api.do(ctx, http.MethodPost, "/v1/service_pools", map[string]any{"name": name, "size": size,
		"definition": definition}, &reply); err != nil {
		return servicePool{}, err
	}
	return reply.ServicePool, nil
}

// resizePool sends the size with the pool's definition: Koyeb's update is a full replace, and refuses an
// update_mask.
func resizePool(ctx context.Context, api koyebAPI, pool servicePool, size int) error {
	body := map[string]any{"size": size}
	if len(pool.Definition) > 0 && string(pool.Definition) != "null" {
		body["definition"] = pool.Definition
	}
	return api.do(ctx, http.MethodPut, "/v1/service_pools/"+url.PathEscape(pool.ID), body, nil)
}

// koyebErrorFields are the log fields of a failed Koyeb call (Python koyeb_error_fields): the error's type, and
// the status and body of the API error it wraps. Never the error itself.
func koyebErrorFields(err error) []any {
	fields := []any{"error_type", fmt.Sprintf("%T", err)}
	var status *APIError
	if errors.As(err, &status) {
		body := status.Body
		if len(body) > errorBodyMaxLength {
			body = body[:errorBodyMaxLength]
		}
		fields = append(fields, "status", status.StatusCode, "body", body)
	}
	return fields
}

// claimFromServicePool claims a sandbox from the pool of the definition; nil when claims are off or the pool serves
// none (Python claim_from_service_pool). Replaying requestID returns the sandbox the first claim got.
func (s *Sandbox) claimFromServicePool(ctx context.Context, api koyebAPI, requestID string) (*ServicePoolClaim, error) {
	scope := strings.TrimSpace(s.settings.ServicePoolScope)
	if scope == "" {
		return nil, nil
	}
	name, err := ServicePoolName(s.def, s.settings, scope)
	if err != nil {
		return nil, err
	}
	claim, err := s.claimFromPool(ctx, api, name, requestID)
	if err != nil {
		var poolErr *ServicePoolError
		var claimErr *PoolClaimError
		if errors.As(err, &poolErr) || errors.As(err, &claimErr) {
			poolCacheMu.Lock()
			delete(poolIDs, name)
			poolCacheMu.Unlock()
			slog.Warn("koyeb_service_pool_claim_failed", "pool_name", name, "error", err.Error())
			return nil, nil
		}
		return nil, err
	}
	if claim == nil {
		slog.Info("koyeb_service_pool_missing", "pool_name", name)
		return nil, nil
	}
	slog.Info("koyeb_service_pool_claimed", "pool_name", name, "service_id", claim.ServiceID,
		"prewarmed", claim.Prewarmed)
	return claim, nil
}

func (s *Sandbox) claimFromPool(ctx context.Context, api koyebAPI, name, requestID string) (*ServicePoolClaim, error) {
	poolID, err := s.poolID(ctx, api, name)
	if err != nil || poolID == "" {
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		var reply struct {
			ClaimID   string `json:"claim_id"`
			ServiceID string `json:"service_id"`
			Prewarmed *bool  `json:"prewarmed"`
		}
		err := api.do(ctx, http.MethodPost, "/v1/claim", map[string]any{"pool_id": poolID, "request_id": requestID},
			&reply)
		var status *APIError
		if err != nil && errors.As(err, &status) {
			retryable := status.StatusCode == 429 || status.StatusCode >= 500
			if attempt >= claimAttempts || !retryable {
				return nil, &PoolClaimError{Message: fmt.Sprintf("Failed to claim a sandbox from pool '%s' "+
					"(attempt %d/%d): %v", poolID, attempt, claimAttempts, err), Cause: err}
			}
			api.sleep(time.Duration(attempt) * claimRetryDelay)
			continue
		}
		if err != nil {
			return nil, err
		}
		if reply.ClaimID == "" || reply.ServiceID == "" {
			return nil, &PoolClaimError{Message: fmt.Sprintf("Pool claim reply for pool '%s' did not include "+
				"claim_id/service_id", poolID)}
		}
		return &ServicePoolClaim{ClaimID: reply.ClaimID, ServiceID: reply.ServiceID,
			Prewarmed: reply.Prewarmed != nil && *reply.Prewarmed}, nil
	}
}

// poolID is the ID of the pool named name, or "" when there is none (Python _pool_id).
func (s *Sandbox) poolID(ctx context.Context, api koyebAPI, name string) (string, error) {
	now := s.monotonic()
	poolCacheMu.Lock()
	cached, ok := poolIDs[name]
	missingUntil, missing := missingPools[name]
	poolCacheMu.Unlock()
	if ok && cached.until.After(now) {
		return cached.id, nil
	}
	if missing && missingUntil.After(now) {
		return "", nil
	}
	pools, err := api.listPools(ctx, url.Values{"name": {name}})
	if err != nil {
		return "", err
	}
	// The lowest ID, the one SyncServicePools keeps, should Koyeb ever hold two pools of one name.
	id := ""
	for _, pool := range pools {
		if pool.Name == name && (id == "" || pool.ID < id) {
			id = pool.ID
		}
	}
	poolCacheMu.Lock()
	defer poolCacheMu.Unlock()
	if id == "" {
		missingPools[name] = now.Add(poolIDTTL)
		return "", nil
	}
	poolIDs[name] = cachedPoolID{id: id, until: now.Add(poolIDTTL)}
	return id, nil
}

// ReadClaim returns the service and request ID Koyeb recorded for the claim claimID (Python read_claim).
func ReadClaim(ctx context.Context, claimID string, access APIAccess, client *http.Client) (ClaimRecord, error) {
	var reply struct {
		Claim struct {
			ServiceID string `json:"service_id"`
			RequestID string `json:"request_id"`
		} `json:"claim"`
	}
	api := koyebAPI{http: client, access: access}
	if err := api.do(ctx, http.MethodGet, "/v1/claims/"+url.PathEscape(claimID), nil, &reply); err != nil {
		return ClaimRecord{}, err
	}
	return ClaimRecord{ServiceID: reply.Claim.ServiceID, RequestID: reply.Claim.RequestID}, nil
}

// pythonJSONDumps encodes value as Python's json.dumps(value, sort_keys=True): ", " and ": " separators and
// ASCII-only strings.
func pythonJSONDumps(value any) string {
	var out bytes.Buffer
	writePythonJSON(&out, value)
	return out.String()
}

func writePythonJSON(out *bytes.Buffer, value any) {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case int:
		out.WriteString(strconv.Itoa(v))
	case string:
		writePythonString(out, v)
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteString(", ")
			}
			writePythonJSON(out, item)
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteString(", ")
			}
			writePythonString(out, key)
			out.WriteString(": ")
			writePythonJSON(out, v[key])
		}
		out.WriteByte('}')
	default:
		encoded, _ := json.Marshal(v)
		out.Write(encoded)
	}
}

func writePythonString(out *bytes.Buffer, s string) {
	out.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			switch {
			case r < 0x20 || r > 0x7e:
				if r == utf8.RuneError {
					r = 0xfffd
				}
				if r > 0xffff {
					r -= 0x10000
					fmt.Fprintf(out, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
				} else {
					fmt.Fprintf(out, `\u%04x`, r)
				}
			default:
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
}

// deploymentDefinition is the wire deployment definition of a sandbox (koyeb-sdk 1.7.0
// SandboxSpec.deployment_definition_dict): a created sandbox carries its secret in its environment, a pool's
// sandboxes get theirs from the platform.
func deploymentDefinition(spec serviceSpec, name string, secret *string, idleTimeout int,
	lightSleep bool) (map[string]any, error) {
	keys := make([]string, 0, len(spec.Env))
	for key := range spec.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]map[string]any, 0, len(keys)+1)
	for _, key := range keys {
		if secret != nil && key == "SANDBOX_SECRET" {
			continue
		}
		env = append(env, map[string]any{"key": key, "value": spec.Env[key]})
	}
	if secret != nil {
		env = append(env, map[string]any{"key": "SANDBOX_SECRET", "value": *secret})
	}
	docker := map[string]any{"image": spec.Image, "privileged": spec.Privileged}
	if spec.RegistrySecret != "" {
		docker["image_registry_secret"] = spec.RegistrySecret
	}
	if spec.Entrypoint != nil {
		docker["entrypoint"] = spec.Entrypoint
	}
	if spec.Args != nil {
		docker["args"] = spec.Args
	}
	scaling := map[string]any{"min": 1, "max": 1}
	if idleTimeout != 0 {
		scaling["min"] = 0
		delay := map[string]any{"deep_sleep_value": idleTimeout}
		if lightSleep {
			delay = map[string]any{"light_sleep_value": idleTimeout, "deep_sleep_value": 3900}
		}
		scaling["targets"] = []map[string]any{{"sleep_idle_delay": delay}}
	}
	mesh := "DEPLOYMENT_MESH_DISABLED"
	if spec.EnableMesh {
		mesh = "DEPLOYMENT_MESH_ENABLED"
	}
	region := spec.Region
	if region == "" {
		region = DefaultRegion
	}
	definition := map[string]any{
		"name": name, "type": "SANDBOX", "docker": docker, "env": env,
		"ports":          []map[string]any{{"port": 3030, "protocol": "http"}, {"port": 3031, "protocol": "http"}},
		"routes":         []map[string]any{{"port": 3030, "path": "/koyeb-sandbox/"}, {"port": 3031, "path": "/"}},
		"instance_types": []map[string]any{{"type": spec.InstanceType}},
		"scalings":       []map[string]any{scaling}, "regions": []string{region}, "mesh": mesh,
	}
	switch {
	case spec.BlockNetwork:
		definition["network_policy"] = map[string]any{"egress": map[string]any{"mode": "EGRESS_POLICY_MODE_DENY_ALL"}}
	case spec.CustomEgress:
		allow := make([]map[string]any, 0, len(spec.OutboundAllowlist))
		for _, entry := range spec.OutboundAllowlist {
			cidr, err := normalizeDestination(entry)
			if err != nil {
				return nil, err
			}
			allow = append(allow, map[string]any{"cidr": cidr})
		}
		definition["network_policy"] = map[string]any{"egress": map[string]any{
			"mode": "EGRESS_POLICY_MODE_DENY_ALL", "allow_list": allow}}
	}
	return definition, nil
}

// normalizeDestination turns an allowlist entry into a CIDR (koyeb-sdk _normalize_destination): a bare address
// becomes /32 or /128, a CIDR loses its host bits.
func normalizeDestination(entry string) (string, error) {
	value := strings.TrimSpace(entry)
	if value == "" {
		return "", fmt.Errorf("Invalid outbound_allowlist entry: %s", pyfmt.Repr(entry))
	}
	if strings.Contains(value, "%") {
		return "", fmt.Errorf("Invalid outbound_allowlist entry %s: expected an IP address or CIDR (scoped/zone-ID "+
			"addresses are not allowed)", pyfmt.Repr(entry))
	}
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return "", fmt.Errorf("Invalid outbound_allowlist entry %s: expected an IP address or CIDR",
				pyfmt.Repr(entry))
		}
		return prefix.Masked().String(), nil
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return "", fmt.Errorf("Invalid outbound_allowlist entry %s: expected an IP address or CIDR", pyfmt.Repr(entry))
	}
	return netip.PrefixFrom(address, address.BitLen()).String(), nil
}

// The variables KoyebSandboxRuntimeSettings reads, each name before the older ones that still set it.
var (
	tokenEnvNames = []string{"AGENTS_SDK_KOYEB_SANDBOX_API_TOKEN", "NUAGE_KOYEB_SANDBOX_API_TOKEN",
		"VIBE_HARNESS_KOYEB_SANDBOX_API_TOKEN", "KOYEB_API_TOKEN", "KOYEB_API_KEY"}
	hostEnvNames = []string{"AGENTS_SDK_MISTRAL_SANDBOX_API_HOST", "AGENTS_SDK_KOYEB_SANDBOX_API_HOST",
		"NUAGE_KOYEB_SANDBOX_API_HOST", "VIBE_HARNESS_KOYEB_SANDBOX_API_HOST"}
	registrySecretEnvNames = []string{"AGENTS_SDK_MISTRAL_SANDBOX_REGISTRY_SECRET",
		"AGENTS_SDK_KOYEB_SANDBOX_REGISTRY_SECRET", "NUAGE_KOYEB_SANDBOX_REGISTRY_SECRET",
		"VIBE_HARNESS_KOYEB_SANDBOX_REGISTRY_SECRET"}
	extraEnvEnvNames = []string{"AGENTS_SDK_MISTRAL_SANDBOX_EXTRA_ENV", "AGENTS_SDK_KOYEB_SANDBOX_EXTRA_ENV",
		"AGENTS_SDK_SANDBOX_EXTRA_ENV", "NUAGE_SANDBOX_EXTRA_ENV"}
	poolScopeEnvNames = []string{"AGENTS_SDK_MISTRAL_SANDBOX_POOL_SCOPE", "AGENTS_SDK_KOYEB_SERVICE_POOL_SCOPE"}
	gatewayEnvNames   = []string{"AGENTS_SDK_MISTRAL_SANDBOX_GATEWAY_URL"}
)

func firstEnv(names []string) string {
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			return value
		}
	}
	return ""
}

// SettingsFromEnv reads the Koyeb backend's settings from the environment, as Python KoyebSandboxRuntimeSettings()
// does. An invalid pool scope or extra environment is an error.
func SettingsFromEnv() (Settings, error) {
	settings := Settings{Token: strings.TrimSpace(firstEnv(tokenEnvNames)), Host: firstEnv(hostEnvNames),
		RegistrySecret: firstEnv(registrySecretEnvNames), GatewayURL: strings.TrimSpace(firstEnv(gatewayEnvNames)),
		ServicePoolScope: strings.TrimSpace(firstEnv(poolScopeEnvNames))}
	if settings.ServicePoolScope != "" && (len(settings.ServicePoolScope) > scopeMaxLength ||
		!scopePattern.MatchString(settings.ServicePoolScope)) {
		return Settings{}, fmt.Errorf("AGENTS_SDK_MISTRAL_SANDBOX_POOL_SCOPE must be lowercase letters, digits and "+
			"inner hyphens, at most %d characters, not %s", scopeMaxLength, pyfmt.Repr(settings.ServicePoolScope))
	}
	if raw := firstEnv(extraEnvEnvNames); raw != "" {
		if err := json.Unmarshal([]byte(raw), &settings.ExtraEnv); err != nil {
			return Settings{}, fmt.Errorf("AGENTS_SDK_MISTRAL_SANDBOX_EXTRA_ENV must be a JSON object of strings: %w", err)
		}
	}
	return settings, nil
}
