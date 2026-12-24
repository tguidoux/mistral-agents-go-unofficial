// Package blokhus is the experimental Blokhus sandbox (Python blokhus.py and blokhus_volumes.py): a sandbox Mistral
// runs for each session as a Blokhus microVM, behind the Mistral API's /v1/blokhus route. It backs
// agents.experimental.BlokhusSandbox.
package blokhus

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mistralapi "github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// The Blokhus constants (Python blokhus.py).
const (
	// DefaultAPIURL is the Mistral API the Blokhus route lives under.
	DefaultAPIURL = "https://api.mistral.ai"
	// EnvAPIKey names the variable the credential is read from.
	EnvAPIKey = "MISTRAL_API_KEY"
	// SnapshotMetadataKey marks a snapshot the SDK took, by idempotency key.
	SnapshotMetadataKey = "agents_sdk_snapshot_key"
	// SessionMetadataKey finds a session's checkpoints in Blokhus.
	SessionMetadataKey = "agents_sdk_session_id"
	// GenerationMetadataKey is the change generation a checkpoint was taken at.
	GenerationMetadataKey = "agents_sdk_change_generation"
	// CheckpointTagPrefix marks a checkpoint ID that names a tag.
	CheckpointTagPrefix = "tag:"
	// ProxyStateFoundExitCode is the exit code of the proxy-state check when it finds proxy state.
	ProxyStateFoundExitCode = 3
	// TimeoutExitCode is the exit code of a command stopped at its timeout.
	TimeoutExitCode = 124
	// ProvisionalTTLOutlivesRetries is the TTL a sandbox lives on until its checks pass: the create's six
	// 15-minute attempts, and 30 minutes more (Python _PROVISIONAL_TTL_SECONDS).
	ProvisionalTTLOutlivesRetries = 6*15*60 + 30*60
	// FallbackPauseTimeoutSeconds caps the best-effort pause of a tagged sandbox Docker does not run in.
	FallbackPauseTimeoutSeconds = 30
	// dockerReadyCommand waits up to a minute for the Docker daemon.
	dockerReadyCommand = "for _ in $(seq 60); do docker info >/dev/null 2>&1 && exit 0; sleep 1; done; exit 1"
	// SandboxNameMaxLength is the longest sandbox name.
	SandboxNameMaxLength = 64
	// MissingCredential is the error of a sandbox without a credential.
	MissingCredential = "BlokhusSandbox needs a service-account token or MISTRAL_API_KEY."
	// VolumeCredentialMarginSeconds is how long before its credentials expire a sandbox with volumes ends.
	VolumeCredentialMarginSeconds = 15 * 60
	// VolumeCreateDeadlineSeconds bounds a create that mounts volumes.
	VolumeCreateDeadlineSeconds = 5 * 60
	// VolumesExpireAtMetadata is the sandbox metadata key of the credentials' expiry.
	VolumesExpireAtMetadata = "volumes_expire_at"
	// MaxVolumes is the most volumes one sandbox mounts.
	MaxVolumes = 16
	// MountFailedMessage and MountTimedOutMessage are what the API's 503 says when a mount fails.
	MountFailedMessage   = "volume_mount_failed:"
	MountTimedOutMessage = "volume_mount_failed: timed out:"
)

// InstanceTypes are the Mistral Cloud instance types Blokhus offers: all but 2xlarge.
var InstanceTypes = func() map[string][3]string {
	out := map[string][3]string{}
	for name, size := range sandbox.InstanceTypes {
		if name != "2xlarge" {
			out[name] = size
		}
	}
	return out
}()

// Volume is a volume Blokhus mounts in the sandbox (Python BlokhusVolume).
type Volume struct {
	// Volume is the volume's name, which the worker's volume source resolves for the session's user.
	Volume string `json:"volume"`
	// Path is where the volume appears in the sandbox, an absolute normalized path.
	Path string `json:"path"`
	// Ref is the volume's ref.
	Ref string `json:"ref"`
	// ReadOnly makes writes under Path fail.
	ReadOnly bool `json:"read_only"`
}

var tailnetHostname = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.){2}ts\.net$`)

// CheckVolumes validates the volumes one sandbox mounts: at most 16, each at its own path, and each volume all
// read-only or all read-write (Python check_volumes).
func CheckVolumes(volumes []Volume) error {
	if len(volumes) > MaxVolumes {
		return fmt.Errorf("BlokhusSandbox mounts at most %d volumes", MaxVolumes)
	}
	paths := map[string]bool{}
	modes := map[string]map[bool]bool{}
	for _, volume := range volumes {
		if volume.Volume == "" {
			return fmt.Errorf("BlokhusVolume volume: String should have at least 1 character")
		}
		if len([]rune(volume.Volume)) > 255 {
			return fmt.Errorf("BlokhusVolume volume: String should have at most 255 characters")
		}
		if strings.Contains(volume.Volume, "/") || volume.Volume != strings.TrimSpace(volume.Volume) {
			return fmt.Errorf("BlokhusVolume takes a volume name, not %s", pyfmt.Repr(volume.Volume))
		}
		if !strings.HasPrefix(volume.Path, "/") || pathClean(volume.Path) != volume.Path || volume.Path == "/" {
			return fmt.Errorf("BlokhusVolume mounts at an absolute, normalized path below /, not %s",
				pyfmt.Repr(volume.Path))
		}
		if paths[volume.Path] {
			return fmt.Errorf("BlokhusSandbox mounts each of its volumes at its own path")
		}
		paths[volume.Path] = true
		if modes[volume.Volume] == nil {
			modes[volume.Volume] = map[bool]bool{}
		}
		modes[volume.Volume][volume.ReadOnly] = true
	}
	var mixed []string
	for name, reads := range modes {
		if len(reads) > 1 {
			mixed = append(mixed, name)
		}
	}
	sort.Strings(mixed)
	if len(mixed) > 0 {
		return fmt.Errorf("BlokhusSandbox mounts every mount of a volume read-only, or every one read-write: %s",
			strings.Join(mixed, ", "))
	}
	return nil
}

func pathClean(p string) string { return path.Clean(p) }

// VolumeSource is where Blokhus reads a sandbox's volumes, with the credentials it seals.
type VolumeSource struct {
	URL       string
	Token     string
	Proxy     string
	CABundle  string
	ExpiresAt int
}

// VolumeSourceProvider issues the credentials for a sandbox's volumes, as the session's user.
type VolumeSourceProvider func(ctx context.Context, volumes []Volume) (VolumeSource, error)

// Definition is the Blokhus sandbox as the driver runs it (Python BlokhusSandboxDefinition).
type Definition struct {
	Image                     string
	InstanceType              string
	NamePrefix                string
	TTLSeconds                int
	IdleTimeoutSeconds        int
	DefaultExecTimeoutSeconds int
	DockerDaemonEnabled       bool
	SetupScript               string
	SetupScriptTimeoutSeconds int
	Egress                    sandbox.EgressPolicy
	PreProvisionedSandboxID   string
	PrivateHosts              []string
	Volumes                   []Volume
	Proxy                     []sandbox.ProxyIntegration
	LimitRuntimeMemory        bool
	CheckpointTag             string
}

// FillDefaults sets the defaults of the fields the author left unset.
func (d *Definition) FillDefaults() {
	if d.Image == "" {
		d.Image = "mistral/sandbox"
	}
	if d.InstanceType == "" {
		d.InstanceType = "medium"
	}
	if d.NamePrefix == "" {
		d.NamePrefix = "unknown"
	}
	if d.TTLSeconds <= 0 {
		d.TTLSeconds = 24 * 3600
	}
	if d.DefaultExecTimeoutSeconds <= 0 {
		d.DefaultExecTimeoutSeconds = 30
	}
	if d.SetupScriptTimeoutSeconds <= 0 {
		d.SetupScriptTimeoutSeconds = 300
	}
	if d.Egress.Mode == "" {
		d.Egress.Mode = "block_all"
	}
}

// Validate refuses a definition Blokhus cannot run (Python BlokhusSandboxDefinition validators).
func (d *Definition) Validate() error {
	if _, ok := InstanceTypes[d.InstanceType]; !ok {
		return fmt.Errorf("BlokhusSandbox does not size instance type %q; pass one of %s", d.InstanceType,
			strings.Join(sortedInstanceTypes(), ", "))
	}
	for _, cidr := range d.Egress.AllowCIDRs {
		if strings.Contains(cidr, ":") {
			return fmt.Errorf("BlokhusSandbox opens IPv4 ranges only in EgressPolicy.custom")
		}
	}
	if len(d.Volumes) > 0 && d.PreProvisionedSandboxID != "" {
		return fmt.Errorf("BlokhusSandbox mounts volumes only in a sandbox it creates, not a pre_provisioned_sandbox_id")
	}
	if d.CheckpointTag != "" {
		if d.SetupScript == "" {
			return fmt.Errorf("BlokhusSandbox runs setup_script when checkpoint_tag is missing: pass a setup_script")
		}
		if d.PreProvisionedSandboxID != "" {
			return fmt.Errorf("BlokhusSandbox starts from checkpoint_tag only a sandbox it creates")
		}
		if len(d.Volumes) > 0 {
			return fmt.Errorf("BlokhusSandbox does not start a sandbox with volumes from checkpoint_tag")
		}
	}
	if len(d.PrivateHosts) > 0 && d.Egress.Mode == "block_all" {
		return fmt.Errorf("BlokhusSandbox reaches private_hosts only with a network: pass network=Network.all() " +
			"or egress=EgressPolicy.custom(...)")
	}
	for _, host := range d.PrivateHosts {
		if !tailnetHostname.MatchString(strings.ToLower(host)) {
			return fmt.Errorf("BlokhusSandbox reaches private hosts on its tailnet only, each by its full hostname "+
				"'<service>.<tailnet>.ts.net', not %q", host)
		}
	}
	return CheckVolumes(d.Volumes)
}

func sortedInstanceTypes() []string {
	names := make([]string, 0, len(InstanceTypes))
	for name := range InstanceTypes {
		names = append(names, name)
	}
	// sorted by the catalog order of sandbox.InstanceTypes
	order := sandbox.InstanceTypeNames()
	sorted := make([]string, 0, len(names))
	for _, name := range order {
		if _, ok := InstanceTypes[name]; ok {
			sorted = append(sorted, name)
		}
	}
	return sorted
}

// Sandbox is the Blokhus sandbox of one session.
type Sandbox struct {
	def Definition
	// HTTP sends the API requests; nil uses http.DefaultClient.
	HTTP *http.Client
	// APITimeout bounds one API call other than a command; zero is 5 minutes. A command is bounded by its own
	// timeout plus a margin for the server's reply.
	APITimeout time.Duration
	// APIKey returns the credential; nil reads MISTRAL_API_KEY.
	APIKey func(ctx context.Context) (string, error)
	// BaseURL is the Mistral API root; "" reads MISTRAL_API_URL, else DefaultAPIURL.
	BaseURL string
	// Bootstrap configures the Sandbox Proxy; nil uses the API key.
	Bootstrap *sandbox.BootstrapClient
	// VolumeSource issues the credentials of the sandbox's volumes.
	VolumeSource VolumeSourceProvider
	// ExtraEnv is added to the sandbox's environment (Python KoyebSandboxRuntimeSettings.extra_env, read from
	// AGENTS_SDK_MISTRAL_SANDBOX_EXTRA_ENV); nil reads it from the environment.
	ExtraEnv map[string]string
	// Metrics observes creates and executions.
	Metrics sandbox.Metrics
	// Now makes times deterministic in tests.
	Now func() time.Time
	// Sleep waits between two polls; nil uses time.Sleep.
	Sleep func(d time.Duration)
	// DeleteAt is the last moment the session can run.
	DeleteAt *float64
	// RootSessionID names the sandbox after its root session.
	RootSessionID string

	mu    sync.Mutex
	state sandbox.State
	proxy *sandbox.ProxyResource
	// setUp says the sandbox already holds what the setup script does.
	setUp bool
}

// New returns the Blokhus sandbox of definition.
func New(def Definition) (*Sandbox, error) {
	def.FillDefaults()
	if err := def.Validate(); err != nil {
		return nil, err
	}
	return &Sandbox{def: def, Metrics: noopMetrics{}}, nil
}

// Kind names the sandbox in metrics.
func (*Sandbox) Kind() string { return "blokhus" }

// Workspace is the sandbox's workspace.
func (*Sandbox) Workspace() string { return sandbox.DefaultWorkspace }

// State is what a resumed session restores the sandbox from.
func (s *Sandbox) State() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]json.RawMessage(s.state.Clone())
}

// Restore returns the sandbox a resumed session continues.
func Restore(def Definition, state map[string]json.RawMessage) (*Sandbox, error) {
	decoded, err := sandbox.DecodeState(state)
	if err != nil {
		return nil, err
	}
	s, err := New(def)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = decoded
	return s, nil
}

func (s *Sandbox) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sandbox) sleep(d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(d)
		return
	}
	time.Sleep(d)
}

func (s *Sandbox) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	// Each call sets its own deadline: a command may run longer than any fixed client timeout.
	return http.DefaultClient
}

func (s *Sandbox) apiTimeout() time.Duration {
	if s.APITimeout > 0 {
		return s.APITimeout
	}
	return defaultAPITimeout
}

const (
	// defaultAPITimeout bounds one API call other than a command.
	defaultAPITimeout = 5 * time.Minute
	// commandReplyMargin is how long a command's call waits past the command's timeout for the server's reply.
	commandReplyMargin = 30 * time.Second
)

func (s *Sandbox) baseURL() string {
	if s.BaseURL != "" {
		return strings.TrimRight(s.BaseURL, "/")
	}
	if env := strings.TrimSpace(os.Getenv("MISTRAL_API_URL")); env != "" {
		return strings.TrimRight(env, "/")
	}
	return DefaultAPIURL
}

func (s *Sandbox) apiKey(ctx context.Context) (string, error) {
	if s.APIKey != nil {
		return s.APIKey(ctx)
	}
	key := strings.TrimSpace(os.Getenv(EnvAPIKey))
	if key == "" {
		return "", &sandbox.RefusedError{Type: sandbox.RefusalAccessDenied, Message: MissingCredential}
	}
	return key, nil
}

// Start creates the sandbox, or reattaches the one State names.
func (s *Sandbox) Start(ctx context.Context, identity sandbox.ProvisioningIdentity) error {
	return s.start(ctx, identity, "")
}

// StartFromCheckpoint creates the sandbox from a checkpoint.
func (s *Sandbox) StartFromCheckpoint(ctx context.Context, identity sandbox.ProvisioningIdentity, checkpointID string) error {
	return s.start(ctx, identity, checkpointID)
}

func (s *Sandbox) start(ctx context.Context, identity sandbox.ProvisioningIdentity, checkpointID string) error {
	s.mu.Lock()
	if s.state.String("sandbox_id") != "" {
		s.mu.Unlock()
		return s.attach(ctx)
	}
	s.mu.Unlock()
	requestedAt := float64(s.now().Unix())
	ttl := sandbox.SandboxTTLSeconds(s.def.TTLSeconds, s.DeleteAt, requestedAt)
	if checkpointID != "" && len(s.def.Volumes) > 0 {
		// A restore remounts the checkpoint's volumes with credentials the volume source must issue anew; until
		// that is built, a sandbox with volumes starts empty.
		checkpointID = ""
	}
	startsFromTag := checkpointID == "" && s.def.CheckpointTag != ""
	if startsFromTag {
		checkpointID = CheckpointTagPrefix + s.def.CheckpointTag
	}
	started := s.now()
	result, err := s.create(ctx, identity, checkpointID, ttl)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.Metrics.RecordSandboxCreate("blokhus", "unknown", "failure", sandbox.CreateFailureReason(err),
				identity.Generation > 1, s.now().Sub(started).Seconds())
		}
		return err
	}
	s.Metrics.RecordSandboxCreate("blokhus", createSource(result, startsFromTag), "success", "none",
		identity.Generation > 1, s.now().Sub(started).Seconds())
	s.mu.Lock()
	s.state = result.state
	if startsFromTag {
		s.setUp = sandbox.RestoredFrom(result.state) != ""
		s.state.Set(sandbox.RestoredFromStateKey, nil)
		delete(s.state, sandbox.RestoredFromStateKey)
	} else {
		s.setUp = result.claimed
	}
	s.mu.Unlock()
	return nil
}

type createResult struct {
	state   sandbox.State
	claimed bool
}

func createSource(result createResult, startsFromTag bool) string {
	restored := sandbox.RestoredFrom(result.state) != ""
	switch {
	case startsFromTag && restored:
		return "checkpoint_tag"
	case startsFromTag:
		return "checkpoint_tag_fallback"
	case restored:
		return "checkpoint"
	case result.claimed:
		return "pool"
	}
	return "fresh"
}

func (s *Sandbox) create(ctx context.Context, identity sandbox.ProvisioningIdentity, checkpointID string,
	ttl int) (createResult, error) {
	if checkpointID == "" && s.def.PreProvisionedSandboxID != "" {
		claimed, err := s.claimPreProvisioned(ctx)
		if err != nil {
			return createResult{}, err
		}
		if claimed != nil {
			return *claimed, nil
		}
	}
	name := sandbox.SandboxName(s.def.NamePrefix, identity, s.RootSessionID, SandboxNameMaxLength)
	mounts, err := s.volumeMounts(ctx)
	if err != nil {
		return createResult{}, err
	}
	restored := checkpointID
	sandboxID, err := s.createSandbox(ctx, name, restored, ttl, mounts)
	if err != nil && restored != "" && (isMissingCheckpoint(err) || refusalOf(err) != nil) {
		// The checkpoint or tag expired, was deleted, or cannot be restored: the session goes on in an empty
		// sandbox. A key of its own, so a retry repeats this fallback, not the failed restore.
		if strings.HasPrefix(restored, CheckpointTagPrefix) {
			slog.Warn("blokhus_checkpoint_tag_unusable", "checkpoint_id", restored)
		} else {
			slog.Warn("blokhus_restore_refused", "checkpoint_id", restored)
		}
		restored = ""
		sandboxID, err = s.createSandbox(ctx, name+"-empty", "", ttl, mounts)
	}
	if err != nil {
		// Another attempt would send the same refused request, or wait on the same failed sandbox.
		if refused := volumeMountRefusal(err, s.def.Volumes); refused != nil {
			return createResult{}, refused
		}
		if refused := refusalOf(err); refused != nil {
			return createResult{}, refused
		}
		return createResult{}, err
	}
	// Not killed on failure: a retry reuses it through the same key and repeats these idempotent checks.
	if strings.HasPrefix(restored, CheckpointTagPrefix) {
		if err := s.ensureWorkspaceWithoutProxyState(ctx, sandboxID, restored); err != nil {
			return createResult{}, err
		}
		if s.def.DockerDaemonEnabled {
			ready, err := s.dockerReady(ctx, sandboxID)
			if err != nil {
				return createResult{}, err
			}
			if !ready {
				// A checkpoint saved without Docker boots without it. Paused, not deleted, so a retry finds it
				// through the same key; a pause that fails is only logged.
				s.pauseBestEffort(ctx, sandboxID)
				slog.Warn("blokhus_checkpoint_tag_unusable", "checkpoint_id", restored,
					"error", "Docker is not running in a sandbox started from the tag")
				restored = ""
				sandboxID, err = s.createSandbox(ctx, name+"-empty", "", ttl, mounts)
				if err != nil {
					return createResult{}, err
				}
				if err := s.prepareEmpty(ctx, sandboxID); err != nil {
					return createResult{}, err
				}
			}
		}
		if restored != "" {
			slog.Info("blokhus_started_from_checkpoint_tag", "checkpoint_id", restored, "sandbox_id", sandboxID)
		}
	} else if err := s.prepareEmpty(ctx, sandboxID); err != nil {
		return createResult{}, err
	}
	if err := s.setTTL(ctx, sandboxID, ttl, mounts); err != nil {
		return createResult{}, err
	}
	state := sandbox.State{}
	state.Set("sandbox_id", sandboxID)
	if restored != "" {
		state.Set(sandbox.RestoredFromStateKey, restored)
	}
	return createResult{state: state}, nil
}

// prepareEmpty creates the workspace of a sandbox that started without a checkpoint, and waits for its Docker.
func (s *Sandbox) prepareEmpty(ctx context.Context, sandboxID string) error {
	if err := s.runChecked(ctx, sandboxID, "mkdir -p "+sandbox.ShellQuote(sandbox.DefaultWorkspace), 60,
		"workspace setup"); err != nil {
		return err
	}
	if s.def.DockerDaemonEnabled {
		return s.runChecked(ctx, sandboxID, dockerReadyCommand, 90, "Docker readiness probe")
	}
	return nil
}

// dockerReady reports whether Docker runs in the sandbox (Python _docker_ready): a probe that waited its full minute
// says no; a timeout or a broken shell fails the attempt.
func (s *Sandbox) dockerReady(ctx context.Context, sandboxID string) (bool, error) {
	result, err := s.exec(ctx, sandboxID, dockerReadyCommand, "/", nil, 90)
	if err != nil {
		return false, err
	}
	switch result.ExitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	}
	output := strings.TrimSpace(result.Stderr)
	if output == "" {
		output = strings.TrimSpace(result.Stdout)
	}
	if output == "" {
		output = "<empty output>"
	}
	return false, fmt.Errorf("Blokhus Docker readiness probe failed: %s", output)
}

// pauseBestEffort pauses a sandbox without waiting, within FallbackPauseTimeoutSeconds; a failure is only logged.
func (s *Sandbox) pauseBestEffort(ctx context.Context, sandboxID string) {
	err := s.apiWithin(ctx, FallbackPauseTimeoutSeconds*time.Second, http.MethodPost,
		"/v1/blokhus/sandboxes/"+sandboxID+"/pause", map[string]any{"wait": false,
			"ttl_seconds": ProvisionalTTLOutlivesRetries}, nil)
	if err != nil {
		slog.Warn("blokhus_checkpoint_tag_pause_failed", "sandbox_id", sandboxID, "error", err.Error())
	}
}

// volumeMountRefusal is the final refusal of a mount that failed for good, or nil (Python volume_mount_refusal):
// a 409 volume_source_unauthorized, or a 503 volume_mount_failed that did not time out.
func volumeMountRefusal(err error, volumes []Volume) error {
	if len(volumes) == 0 {
		return nil
	}
	var api *APIError
	if !errors.As(err, &api) {
		return nil
	}
	names := strings.Join(volumeNames(volumes), ", ")
	if strings.Contains(api.Body, "volume_source_unauthorized") {
		return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf(
			"The volume source refused the sandbox's credentials for %s (volume_source_unauthorized)", names)}
	}
	if api.StatusCode == 503 && strings.Contains(api.Body, MountFailedMessage) &&
		!strings.Contains(api.Body, MountTimedOutMessage) {
		return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf(
			"Blokhus could not mount %s: check that each volume exists (volume_mount_failed)", names)}
	}
	return nil
}

// refusalOf is the refusal of a request Blokhus refused for good, or nil (Python _refusal): a 404 the API kept as
// an error is one too.
func refusalOf(err error) error {
	if sandbox.IsRefusal(err) {
		return err
	}
	var api *APIError
	if errors.As(err, &api) && api.StatusCode == 404 {
		return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: "Blokhus refused the request: " +
			sandbox.FirstNonEmpty(api.Message, "HTTP 404")}
	}
	return nil
}

func isMissingCheckpoint(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.StatusCode == 404 && strings.Contains(api.Message+api.Body, "snapshot not found")
}

// volumeMounts issues the credentials of the sandbox's volumes (Python volume_mounts).
func (s *Sandbox) volumeMounts(ctx context.Context) (*volumeMounts, error) {
	if len(s.def.Volumes) == 0 {
		return nil, nil
	}
	if s.VolumeSource == nil {
		return nil, &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf(
			"This worker has no volume source to mount %s with", strings.Join(volumeNames(s.def.Volumes), ", "))}
	}
	source, err := s.VolumeSource(ctx, s.def.Volumes)
	if err != nil {
		return nil, err
	}
	return &volumeMounts{source: source, expiresAt: source.ExpiresAt}, nil
}

// volumeNames are the distinct names of volumes, sorted (Python volume_names).
func volumeNames(volumes []Volume) []string {
	seen := map[string]bool{}
	var names []string
	for _, volume := range volumes {
		if !seen[volume.Volume] {
			seen[volume.Volume] = true
			names = append(names, volume.Volume)
		}
	}
	sort.Strings(names)
	return names
}

type volumeMounts struct {
	source    VolumeSource
	expiresAt int
}

// volumeTTLSeconds cuts the sandbox's lifetime to end before its credentials expire (Python volume_ttl_seconds).
func volumeTTLSeconds(ttl int, expiresAt int, now time.Time) (int, error) {
	remaining := expiresAt - int(now.Unix()) - VolumeCredentialMarginSeconds
	if remaining < 60 {
		return 0, &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused,
			Message: "The sandbox's volume credentials expire too soon to use it"}
	}
	return min(ttl, remaining), nil
}

// createSandbox creates the sandbox through the Blokhus route (Python Sandbox.create).
func (s *Sandbox) createSandbox(ctx context.Context, name, checkpointID string, ttl int,
	mounts *volumeMounts) (string, error) {
	size := InstanceTypes[s.def.InstanceType]
	cpu, memory, disk := size[0], size[1], size[2]
	body := map[string]any{
		"idempotency_key": name,
		"resources":       map[string]any{"cpu_limit": cpu, "memory_limit": memory, "disk_limit": disk},
		"metadata":        map[string]any{"name": name},
	}
	if checkpointID == "" {
		body["image"] = s.def.Image
		if s.def.DockerDaemonEnabled {
			body["docker"] = true
		}
	} else {
		body["snapshot_id"] = checkpointID
		body["restore_memory"] = false
	}
	createTTL := ttl
	if mounts != nil {
		capped, err := volumeTTLSeconds(ttl, mounts.expiresAt, s.now())
		if err != nil {
			return "", err
		}
		createTTL = capped
	}
	if createTTL > 0 {
		body["ttl_seconds"] = min(createTTL, ProvisionalTTLOutlivesRetries)
	}
	env, err := s.extraEnv()
	if err != nil {
		return "", err
	}
	if s.def.LimitRuntimeMemory {
		env = sandbox.WithRuntimeMemoryLimits(env, s.def.InstanceType)
	}
	if len(env) > 0 {
		body["env"] = env
	}
	if s.def.IdleTimeoutSeconds > 0 {
		body["pause_after_idle_s"] = s.def.IdleTimeoutSeconds
	}
	if s.def.Egress.Mode == "block_all" {
		body["block_network"] = true
	} else if s.def.Egress.Mode == "custom" {
		body["outbound_cidr_allowlist"] = s.def.Egress.AllowCIDRs
	}
	if len(s.def.PrivateHosts) > 0 {
		body["tailnet_services"] = s.def.PrivateHosts
	}
	if mounts != nil {
		volumes := make([]map[string]any, 0, len(s.def.Volumes))
		for _, volume := range s.def.Volumes {
			volumes = append(volumes, map[string]any{"volume": volume.Volume, "path": volume.Path, "ref": volume.Ref,
				"read_only": volume.ReadOnly, "source": map[string]any{"url": mounts.source.URL,
					"token_value": mounts.source.Token, "proxy_value": mounts.source.Proxy,
					"ca_bundle": mounts.source.CABundle}})
		}
		body["volumes"] = volumes
		body["metadata"].(map[string]any)[VolumesExpireAtMetadata] = fmt.Sprint(mounts.expiresAt)
	}
	var reply struct {
		Sandbox string `json:"sandbox_id"`
	}
	timeout := s.apiTimeout()
	if mounts != nil {
		// Only this deadline is final: a mount whose upstream never answers leaves the sandbox starting with no error.
		timeout = VolumeCreateDeadlineSeconds * time.Second
	}
	createCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := s.apiWithin(createCtx, timeout, http.MethodPost, "/v1/blokhus/sandboxes", body, &reply); err != nil {
		if mounts != nil && ctx.Err() == nil && errors.Is(createCtx.Err(), context.DeadlineExceeded) {
			return "", &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf(
				"Blokhus did not start the sandbox that mounts %s within %d s",
				strings.Join(volumeNames(s.def.Volumes), ", "), VolumeCreateDeadlineSeconds)}
		}
		return "", err
	}
	if reply.Sandbox == "" {
		return "", fmt.Errorf("Blokhus returned no sandbox")
	}
	return reply.Sandbox, nil
}

// extraEnv is the environment every sandbox gets.
func (s *Sandbox) extraEnv() (map[string]string, error) {
	env := map[string]string{}
	if s.ExtraEnv != nil {
		for key, value := range s.ExtraEnv {
			env[key] = value
		}
		return env, nil
	}
	for _, name := range []string{"AGENTS_SDK_MISTRAL_SANDBOX_EXTRA_ENV", "AGENTS_SDK_KOYEB_SANDBOX_EXTRA_ENV",
		"AGENTS_SDK_SANDBOX_EXTRA_ENV", "NUAGE_SANDBOX_EXTRA_ENV"} {
		raw, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &env); err != nil {
				return nil, fmt.Errorf("AGENTS_SDK_MISTRAL_SANDBOX_EXTRA_ENV must be a JSON object of strings: %w", err)
			}
		}
		break
	}
	return env, nil
}

// claimPreProvisioned claims the sandbox the definition names (Python _claim_blokhus_sandbox).
func (s *Sandbox) claimPreProvisioned(ctx context.Context) (*createResult, error) {
	status, err := s.status(ctx, s.def.PreProvisionedSandboxID)
	if err != nil {
		return nil, err
	}
	if status.Phase == "TERMINATED" || status.Phase == "FAILED" {
		return nil, nil
	}
	if err := s.setTTL(ctx, s.def.PreProvisionedSandboxID, s.def.TTLSeconds, nil); err != nil {
		return nil, err
	}
	state := sandbox.State{}
	state.Set("sandbox_id", s.def.PreProvisionedSandboxID)
	return &createResult{state: state, claimed: true}, nil
}

func (s *Sandbox) runChecked(ctx context.Context, sandboxID, command string, timeout int, stage string) error {
	result, err := s.exec(ctx, sandboxID, command, "", nil, timeout)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		output := strings.TrimSpace(result.Stderr)
		if output == "" {
			output = strings.TrimSpace(result.Stdout)
		}
		if output == "" {
			output = "<empty output>"
		}
		return fmt.Errorf("Blokhus %s failed: %s", stage, output)
	}
	return nil
}

// ensureWorkspaceWithoutProxyState creates the workspace, or fails for good a sandbox whose tagged checkpoint
// holds Sandbox Proxy state (Python _ensure_workspace_without_proxy_state).
func (s *Sandbox) ensureWorkspaceWithoutProxyState(ctx context.Context, sandboxID, restored string) error {
	command := fmt.Sprintf("if test -e %s || git config --global --get-regexp '^http\\.(.*\\.)?(proxy|extraheader)$' "+
		">/dev/null 2>&1; then exit %d; fi\nmkdir -p %s", sandbox.ShellQuote(sandbox.ProxyRuntimeDir),
		ProxyStateFoundExitCode, sandbox.ShellQuote(sandbox.DefaultWorkspace))
	result, err := s.exec(ctx, sandboxID, command, "", nil, 60)
	if err != nil {
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	if result.ExitCode != ProxyStateFoundExitCode {
		return fmt.Errorf("Blokhus Sandbox Proxy check and workspace setup failed: %s", outputOf(result))
	}
	_ = s.kill(ctx, sandboxID)
	return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf("Checkpoint tag %s holds "+
		"Sandbox Proxy files or git http.proxy or http.extraheader settings: the agent's author must take the "+
		"checkpoint from a new sandbox that never ran Sandbox Proxy, never from an agent session's sandbox",
		strings.TrimPrefix(restored, CheckpointTagPrefix))}
}

func outputOf(result sandbox.ExecuteResult) string {
	if out := strings.TrimSpace(result.Stderr); out != "" {
		return out
	}
	if out := strings.TrimSpace(result.Stdout); out != "" {
		return out
	}
	return fmt.Sprintf("exit code %d", result.ExitCode)
}

// attach reconnects to the sandbox State names.
func (s *Sandbox) attach(ctx context.Context) error { return s.openProxy(ctx, false) }

// ConfigureNewProxy configures the Sandbox Proxy on a new sandbox.
func (s *Sandbox) ConfigureNewProxy(ctx context.Context) error { return s.openProxy(ctx, true) }

// RunSetupScript runs the setup script, unless the sandbox already holds what it does.
func (s *Sandbox) RunSetupScript(ctx context.Context) error {
	if s.def.SetupScript == "" {
		return nil
	}
	s.mu.Lock()
	setUp := s.setUp || sandbox.RestoredFrom(s.state) != ""
	s.mu.Unlock()
	if setUp {
		return nil
	}
	result, err := s.execState(ctx, s.def.SetupScript, "", nil, s.def.SetupScriptTimeoutSeconds)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return sandbox.NewSetupScriptFailedError("Blokhus", result.ExitCode, outputOf(result))
	}
	return nil
}

func (s *Sandbox) openProxy(ctx context.Context, configure bool) error {
	if len(s.def.Proxy) == 0 {
		return nil
	}
	s.mu.Lock()
	if s.proxy == nil {
		resource, err := sandbox.NewProxyResource(s.def.Proxy, s, func() int { return int(s.now().Unix()) })
		if err != nil {
			s.mu.Unlock()
			return err
		}
		s.proxy = resource
	}
	proxy := s.proxy
	s.mu.Unlock()
	if configure {
		return proxy.Configure(ctx)
	}
	proxy.AttachExistingSandbox()
	return nil
}

// ConfigureProxy bootstraps integration and runs its setup command in the sandbox.
func (s *Sandbox) ConfigureProxy(ctx context.Context, integration sandbox.ProxyIntegration) (int, error) {
	return s.configureProxy(ctx, integration, sandbox.BootstrapSetup)
}

// RenewProxy bootstraps integration and runs its renewal command in the sandbox.
func (s *Sandbox) RenewProxy(ctx context.Context, integration sandbox.ProxyIntegration) (int, error) {
	return s.configureProxy(ctx, integration, sandbox.BootstrapRenewal)
}

func (s *Sandbox) configureProxy(ctx context.Context, integration sandbox.ProxyIntegration,
	operation string) (int, error) {
	bootstrap, err := s.bootstrapClient().Bootstrap(ctx, integration)
	if err != nil {
		return 0, err
	}
	command, env := sandbox.BootstrapCommand(integration, bootstrap, operation)
	result, err := s.execState(ctx, command, sandbox.DefaultWorkspace, env, sandbox.ProxySetupTimeoutSeconds)
	if err != nil {
		return 0, err
	}
	if result.ExitCode != 0 {
		return 0, &sandbox.BootstrapError{Message: fmt.Sprintf("Sandbox Proxy %s command failed in the sandbox",
			operation)}
	}
	return bootstrap.ExpiresAt, nil
}

func (s *Sandbox) bootstrapClient() *sandbox.BootstrapClient {
	if s.Bootstrap != nil {
		return s.Bootstrap
	}
	client, _ := mistralapi.New(mistralapi.WithServerURL(s.baseURL()))
	return sandbox.NewBootstrapClient(client)
}

// Stop deletes the sandbox.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.state = sandbox.State{}
	s.mu.Unlock()
	if sandboxID == "" {
		return nil
	}
	return s.kill(ctx, sandboxID)
}

// Checkpoint takes a disk checkpoint of the running sandbox (Python _blokhus_snapshot).
func (s *Sandbox) Checkpoint(ctx context.Context, idempotencyKey, sessionID string, changeGeneration int) (string, error) {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.mu.Unlock()
	if sandboxID == "" {
		return "", errors.New("Blokhus sandbox is not created")
	}
	var listed struct {
		Checkpoints []struct {
			ID       string            `json:"checkpoint_id"`
			Metadata map[string]string `json:"metadata"`
		} `json:"checkpoints"`
	}
	if err := s.api(ctx, http.MethodGet, "/v1/blokhus/checkpoints?metadata="+urlQueryEscape(SnapshotMetadataKey)+
		"="+urlQueryEscape(idempotencyKey), nil, &listed); err == nil {
		for _, checkpoint := range listed.Checkpoints {
			if checkpoint.Metadata[SnapshotMetadataKey] == idempotencyKey {
				return checkpoint.ID, nil
			}
		}
	}
	var reply struct {
		CheckpointID string `json:"checkpoint_id"`
	}
	body := map[string]any{"kind": "disk", "metadata": map[string]string{SessionMetadataKey: sessionID,
		GenerationMetadataKey: fmt.Sprint(changeGeneration), SnapshotMetadataKey: idempotencyKey}}
	if err := s.api(ctx, http.MethodPost, "/v1/blokhus/sandboxes/"+sandboxID+"/snapshot", body, &reply); err != nil {
		return "", err
	}
	return reply.CheckpointID, nil
}

// Pause pauses the sandbox on a checkpoint of its files, memory and processes.
func (s *Sandbox) Pause(ctx context.Context) (string, error) {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.mu.Unlock()
	if sandboxID == "" {
		return "", errors.New("Blokhus sandbox is not created")
	}
	var reply struct {
		CheckpointID string `json:"checkpoint_id"`
	}
	if err := s.api(ctx, http.MethodPost, "/v1/blokhus/sandboxes/"+sandboxID+"/pause", nil, &reply); err != nil {
		return "", err
	}
	return reply.CheckpointID, nil
}

// Resume resumes a paused sandbox.
func (s *Sandbox) Resume(ctx context.Context) error {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.mu.Unlock()
	if sandboxID == "" {
		return errors.New("Blokhus sandbox is not created")
	}
	status, err := s.status(ctx, sandboxID)
	if err != nil {
		return err
	}
	if status.Phase != "RUNNING" {
		return s.api(ctx, http.MethodPost, "/v1/blokhus/sandboxes/"+sandboxID+"/resume", nil, nil)
	}
	return nil
}

// Execute runs a command in the sandbox.
func (s *Sandbox) Execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	return sandbox.InstrumentExecute(s.Metrics, "blokhus", s.now, func() (sandbox.ExecuteResult, error) {
		return s.execute(ctx, request)
	})
}

func (s *Sandbox) execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	command := request.Command
	if request.OperationName != "sandbox_proxy" {
		s.mu.Lock()
		proxy := s.proxy
		s.mu.Unlock()
		if proxy != nil {
			if err := proxy.RenewIfNeeded(ctx); err != nil {
				return sandbox.ExecuteResult{}, err
			}
			if len(s.def.PrivateHosts) > 0 {
				command = bypassProxyFor(command, s.def.PrivateHosts)
			}
			command = proxy.PrepareCommand(command)
		}
	}
	timeout := request.TimeoutSeconds
	if timeout <= 0 {
		timeout = s.def.DefaultExecTimeoutSeconds
	}
	return s.execState(ctx, command, request.Cwd, request.Env, timeout)
}

// bypassProxyFor sends the listed tailnet hosts direct instead of to Sandbox Proxy (Python _bypass_proxy_for).
func bypassProxyFor(command string, privateHosts []string) string {
	hosts := sandbox.ShellQuote(strings.Join(privateHosts, ","))
	return fmt.Sprintf("export NO_PROXY=\"${NO_PROXY:+$NO_PROXY,}\"%s no_proxy=\"${no_proxy:+$no_proxy,}\"%s\n%s",
		hosts, hosts, command)
}

func (s *Sandbox) execState(ctx context.Context, command, cwd string, env map[string]string,
	timeout int) (sandbox.ExecuteResult, error) {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.mu.Unlock()
	if sandboxID == "" {
		return sandbox.ExecuteResult{}, errors.New("Blokhus sandbox is not created")
	}
	result, err := s.exec(ctx, sandboxID, command, cwd, env, timeout)
	if err != nil {
		if sandbox.IsLost(err) {
			return sandbox.ExecuteResult{}, err
		}
		if s.confirmAbsence(ctx, sandboxID) {
			return sandbox.ExecuteResult{}, &sandbox.LostError{Message: "Blokhus sandbox no longer exists"}
		}
		return sandbox.ExecuteResult{}, err
	}
	return result, nil
}

// exec runs a command through the Blokhus executor (Python Sandbox.commands.exec).
func (s *Sandbox) exec(ctx context.Context, sandboxID, command, cwd string, env map[string]string,
	timeout int) (sandbox.ExecuteResult, error) {
	body := map[string]any{"command": command, "cwd": cwd, "env": env, "timeout_ms": timeout * 1000}
	var reply struct {
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		ExitCode   *int   `json:"exit_code"`
		StdoutLost int    `json:"stdout_lost_bytes"`
		StderrLost int    `json:"stderr_lost_bytes"`
		Error      string `json:"error"`
		Timeout    bool   `json:"timeout"`
	}
	// The server ends the command at timeout_ms and replies: the call only adds a margin for that reply.
	callTimeout := time.Duration(timeout)*time.Second + commandReplyMargin
	if err := s.apiWithin(ctx, callTimeout, http.MethodPost, "/v1/blokhus/sandboxes/"+sandboxID+"/commands", body,
		&reply); err != nil {
		var api *APIError
		if errors.As(err, &api) && api.Timeout {
			stderr := strings.TrimRight(reply.Stderr, "\n")
			note := fmt.Sprintf("Blokhus sandbox command timed out after %ds", timeout)
			if stderr != "" {
				stderr += "\n" + note
			} else {
				stderr = note
			}
			return sandbox.ExecuteResult{ExitCode: TimeoutExitCode, Stdout: sandbox.MaskProxyTokens(reply.Stdout),
				Stderr: sandbox.MaskProxyTokens(stderr)}, nil
		}
		return sandbox.ExecuteResult{}, err
	}
	if reply.ExitCode == nil {
		return sandbox.ExecuteResult{}, fmt.Errorf("Blokhus command returned an incomplete result")
	}
	return sandbox.ExecuteResult{ExitCode: *reply.ExitCode, Stdout: sandbox.MaskProxyTokens(reply.Stdout),
		Stderr: sandbox.MaskProxyTokens(reply.Stderr), StdoutTruncated: reply.StdoutLost > 0,
		StderrTruncated: reply.StderrLost > 0}, nil
}

func (s *Sandbox) status(ctx context.Context, sandboxID string) (*Status, error) {
	var status Status
	if err := s.api(ctx, http.MethodGet, "/v1/blokhus/sandboxes/"+sandboxID, nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// Status is a Blokhus sandbox's status.
type Status struct {
	Phase    string            `json:"phase"`
	Metadata map[string]string `json:"metadata"`
}

func (s *Sandbox) kill(ctx context.Context, sandboxID string) error {
	err := s.api(ctx, http.MethodDelete, "/v1/blokhus/sandboxes/"+sandboxID, nil, nil)
	var api *APIError
	if errors.As(err, &api) && api.StatusCode == 404 {
		return nil
	}
	return err
}

func (s *Sandbox) setTTL(ctx context.Context, sandboxID string, ttl int, mounts *volumeMounts) error {
	if mounts != nil {
		status, err := s.status(ctx, sandboxID)
		if err != nil {
			return err
		}
		value := status.Metadata[VolumesExpireAtMetadata]
		expiresAt, convErr := strconv.Atoi(value)
		if value == "" || strings.Trim(value, "0123456789") != "" || convErr != nil {
			return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused,
				Message: "The Blokhus sandbox carries no expiry for its volume credentials"}
		}
		ttl, err = volumeTTLSeconds(ttl, expiresAt, s.now())
		if err != nil {
			return err
		}
	}
	return s.api(ctx, http.MethodPut, "/v1/blokhus/sandboxes/"+sandboxID+"/ttl", map[string]any{"ttl_seconds": ttl}, nil)
}

func (s *Sandbox) confirmAbsence(ctx context.Context, sandboxID string) bool {
	status, err := s.status(ctx, sandboxID)
	if err != nil {
		var api *APIError
		return errors.As(err, &api) && api.StatusCode == 404
	}
	return status.Phase == "TERMINATED" || status.Phase == "FAILED"
}

// WriteFiles uploads the files of source under root (Python _write_files).
func (s *Sandbox) WriteFiles(ctx context.Context, request sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.mu.Unlock()
	if sandboxID == "" {
		return sandbox.WriteFilesResult{}, errors.New("Blokhus sandbox is not created")
	}
	root := sandbox.ManagedFilesRoot(request.Root)
	resolved, err := sandbox.ResolveFileSource(ctx, request.Source)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	publication, isPublication := sandbox.FileMaterializationFromSource(request.Source)
	if isPublication && request.Replace {
		return sandbox.WriteFilesResult{}, errors.New("immutable materialization must not replace its shared namespace")
	}
	if isPublication && len(resolved.Files) == 0 {
		return sandbox.WriteFilesResult{Root: root}, nil
	}
	archive, err := sandbox.FilesToTar(resolved.Files)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(archive); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	if err := writer.Close(); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	prefix := sandbox.UploadPrefix()
	var parts []string
	write := func(part string, encoded []byte) error {
		return s.putFile(ctx, sandboxID, part, string(encoded))
	}
	if parts, err = sandbox.UploadParts(ctx, compressed.Bytes(), prefix, write); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	bundleDirectory := ""
	if isPublication {
		bundleDirectory = publication.Directory
	}
	command := sandbox.ExtractFilesCommand(prefix, len(parts), root, request.Replace, bundleDirectory)
	result, err := s.exec(ctx, sandboxID, command, "/", nil, 120)
	if err != nil {
		_, _ = s.exec(ctx, sandboxID, sandbox.ShellJoin(append([]string{"rm", "-f", "--"}, parts...)...), "/", nil, 60)
		return sandbox.WriteFilesResult{}, err
	}
	if result.ExitCode != 0 {
		_, _ = s.exec(ctx, sandboxID, sandbox.ShellJoin(append([]string{"rm", "-f", "--"}, parts...)...), "/", nil, 60)
		return sandbox.WriteFilesResult{}, fmt.Errorf("Blokhus file extraction into %s failed: %s", root,
			sandbox.FirstNonEmpty(result.Stderr, result.Stdout))
	}
	return sandbox.WriteFilesResult{Root: root, SourceResult: resolved.Result}, nil
}

// putFile writes a file through the Blokhus files API (Python sandbox.files.put).
func (s *Sandbox) putFile(ctx context.Context, sandboxID, path, content string) error {
	return s.api(ctx, http.MethodPut, "/v1/blokhus/sandboxes/"+sandboxID+"/files",
		map[string]any{"path": path, "content": content}, nil)
}

// ReadFile reads a file through the sandbox's own python3.
func (s *Sandbox) ReadFile(ctx context.Context, request sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	return sandbox.ReadFileThroughExec(ctx, s, request, sandbox.DefaultWorkspace, s.def.DefaultExecTimeoutSeconds,
		"Blokhus")
}

// ResolveFilesRoot maps a namespace to the folder a managed sandbox writes it to.
func (*Sandbox) ResolveFilesRoot(namespace string) (string, bool) {
	return sandbox.ManagedFilesRoot(namespace), true
}

// APIError is a refused or failed call to the Blokhus API.
type APIError struct {
	StatusCode int
	Body       string
	// Message is the API's detail, or "".
	Message string
	// Timeout says the command outlived its timeout.
	Timeout bool
}

func (e *APIError) Error() string {
	return fmt.Sprintf("blokhus: HTTP %d: %s", e.StatusCode, strings.TrimSpace(e.Body))
}

func (s *Sandbox) api(ctx context.Context, method, path string, body, out any) error {
	return s.apiWithin(ctx, s.apiTimeout(), method, path, body, out)
}

// apiWithin sends one API call bounded by timeout.
func (s *Sandbox) apiWithin(ctx context.Context, timeout time.Duration, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	key, err := s.apiKey(ctx)
	if err != nil {
		return err
	}
	raw, status, err := sandbox.DoJSON(ctx, s.client(), method, s.baseURL()+path, key, body)
	if err != nil {
		return err
	}
	if status >= 400 {
		var detail struct {
			Detail string `json:"detail"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(raw, &detail)
		message := detail.Detail
		if message == "" {
			message = detail.Error
		}
		if status == 401 || status == 403 {
			return &sandbox.RefusedError{Type: sandbox.RefusalAccessDenied, Message: fmt.Sprintf(
				"Your organization has no access to BlokhusSandbox: %s", sandbox.FirstNonEmpty(message, fmt.Sprintf("HTTP %d",
					status)))}
		}
		// A 404 stays an API error: it may say the sandbox is gone (Python _is_gone), which callers check before
		// they treat it as a refusal (refusalOf).
		if status >= 400 && status < 500 && status != 409 && status != 404 {
			return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf(
				"Blokhus refused the request: %s", sandbox.FirstNonEmpty(message, fmt.Sprintf("HTTP %d", status)))}
		}
		return &APIError{StatusCode: status, Body: string(raw), Message: message}
	}
	return sandbox.DecodeJSON(raw, out)
}

func urlQueryEscape(value string) string {
	var b strings.Builder
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' ||
			r == '.' || r == '~' {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "%%%02X", r)
		}
	}
	return b.String()
}

type noopMetrics struct{}

func (noopMetrics) RecordSandboxCreate(string, string, string, string, bool, float64) {}
func (noopMetrics) RecordSandboxExec(string, string, float64)                         {}
