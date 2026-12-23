// Package mistral is the managed sandbox Mistral runs for each session (Python koyeb.py, the KoyebSandboxDriver):
// a Koyeb sandbox behind the Mistral Cloud API, reached over its REST API with net/http. It backs
// agents.MistralSandbox.
package mistral

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	mistralapi "github.com/tguidoux/mistralai-agents-go/internal/mistral"
	"github.com/tguidoux/mistralai-agents-go/internal/sandbox"
)

// The Koyeb API and sandbox constants (Python koyeb.py and koyeb-sdk).
const (
	// DefaultAPIHost is the public Koyeb API.
	DefaultAPIHost = "https://app.koyeb.com"
	// DefaultRegion is the region a sandbox is created in when none is set.
	DefaultRegion = "na"
	// DefaultImage is Mistral's public sandbox image.
	DefaultImage = "koyeb/sandbox"
	// DefaultInstanceType is the size of a sandbox that sets none.
	DefaultInstanceType = "medium"
	// DefaultSessionLifetimeSeconds is the lifetime of a sandbox that sets none.
	DefaultSessionLifetimeSeconds = 24 * 3600
	// DefaultExecTimeoutSeconds bounds a command that sets no timeout.
	DefaultExecTimeoutSeconds = 30
	// DefaultSetupTimeoutSeconds bounds the setup script.
	DefaultSetupTimeoutSeconds = 300
	// DefaultWaitReadyTimeoutSeconds bounds the wait for a new sandbox to run commands.
	DefaultWaitReadyTimeoutSeconds = 300
	// DefaultReadinessRetries is how many times readiness is probed.
	DefaultReadinessRetries = 10
	// DefaultReadinessInterval is the time between two readiness probes.
	DefaultReadinessInterval = 2 * time.Second
	// DefaultReadinessProbeTimeout bounds one readiness probe.
	DefaultReadinessProbeTimeout = 5
	// SandboxNameMaxLength leaves room for the app name Koyeb derives from the sandbox name.
	SandboxNameMaxLength = 64 - (len("sandbox-app-") + 1 + 10)
	// TimeoutExitCode is the exit code of a command stopped at its timeout.
	TimeoutExitCode = 124
	// UploadStepTimeoutSeconds bounds the command that extracts uploaded files.
	UploadStepTimeoutSeconds = 120
	// timedOutAbsenceCheckSeconds bounds the check that follows a timed-out command.
	timedOutAbsenceCheckSeconds = 5
	// apiCallTimeout bounds one call to the Koyeb API.
	apiCallTimeout = 10 * time.Second
)

// EnvToken names the variable the Koyeb API token is read from.
const EnvToken = "KOYEB_API_TOKEN"

// EnvAPIHost names the variable that overrides the API host.
const EnvAPIHost = "AGENTS_SDK_KOYEB_SANDBOX_API_HOST"

// EnvGateway names the variable that overrides the sandbox gateway.
const EnvGateway = "KOYEB_SANDBOX_GATEWAY_URL"

// Definition is the Koyeb sandbox as the driver runs it (Python KoyebSandboxDefinition).
type Definition struct {
	Image                        string
	InstanceType                 string
	Region                       string
	NamePrefix                   string
	TTLSeconds                   int
	IdleTimeoutSeconds           int
	DefaultExecTimeoutSeconds    int
	Privileged                   bool
	DockerDaemonEnabled          bool
	DockerDaemonNetworkMode      string
	EnableLightSleep             bool
	SetupScript                  string
	SetupScriptTimeoutSeconds    int
	ReadinessMaxRetries          int
	ReadinessIntervalSeconds     float64
	ReadinessProbeTimeoutSeconds int
	WaitReadyTimeoutSeconds      int
	EnableMesh                   bool
	Egress                       sandbox.EgressPolicy
	PreProvisionedSandboxID      string
	Proxy                        []sandbox.ProxyIntegration
	Entrypoint                   []string
	Cmd                          []string
	LimitRuntimeMemory           bool
}

// FillDefaults sets the defaults of the fields the author left unset.
func (d *Definition) FillDefaults() {
	if d.Image == "" {
		d.Image = DefaultImage
	}
	if d.InstanceType == "" {
		d.InstanceType = DefaultInstanceType
	}
	if d.Region == "" {
		d.Region = DefaultRegion
	}
	if d.NamePrefix == "" {
		d.NamePrefix = "unknown"
	}
	if d.TTLSeconds <= 0 {
		d.TTLSeconds = DefaultSessionLifetimeSeconds
	}
	if d.DefaultExecTimeoutSeconds <= 0 {
		d.DefaultExecTimeoutSeconds = DefaultExecTimeoutSeconds
	}
	if d.SetupScriptTimeoutSeconds <= 0 {
		d.SetupScriptTimeoutSeconds = DefaultSetupTimeoutSeconds
	}
	if d.ReadinessMaxRetries <= 0 {
		d.ReadinessMaxRetries = DefaultReadinessRetries
	}
	if d.ReadinessIntervalSeconds <= 0 {
		d.ReadinessIntervalSeconds = DefaultReadinessInterval.Seconds()
	}
	if d.ReadinessProbeTimeoutSeconds <= 0 {
		d.ReadinessProbeTimeoutSeconds = DefaultReadinessProbeTimeout
	}
	if d.WaitReadyTimeoutSeconds <= 0 {
		d.WaitReadyTimeoutSeconds = DefaultWaitReadyTimeoutSeconds
	}
	if d.DockerDaemonNetworkMode == "" {
		d.DockerDaemonNetworkMode = "auto"
	}
	if d.Egress.Mode == "" {
		d.Egress.Mode = "block_all"
	}
}

// Settings are the runtime settings of the Koyeb backend (Python KoyebSandboxRuntimeSettings).
type Settings struct {
	// Token is the API token; "" reads EnvToken.
	Token string
	// Host is the API host; "" reads EnvAPIHost, else DefaultAPIHost.
	Host string
	// GatewayURL overrides the sandbox gateway.
	GatewayURL string
	// RegistrySecret names the Koyeb secret that pulls a private image.
	RegistrySecret string
	// ExtraEnv is added to every sandbox's environment.
	ExtraEnv map[string]string
	// ServicePoolScope enables claiming sandboxes from a service pool of that scope; "" claims none.
	ServicePoolScope string
	// SelfHosted says the Cloud Runtime is self-hosted, which changes the egress policy rules.
	SelfHosted bool
}

// APIAccess is one request's credential and host.
type APIAccess struct {
	Token string
	Host  string
}

// APIAccess returns the credential and host of a call, optionally on a sandbox's own host.
func (s Settings) APIAccess(host string) (APIAccess, error) {
	token := strings.TrimSpace(s.Token)
	if token == "" {
		token = strings.TrimSpace(os.Getenv(EnvToken))
	}
	if token == "" {
		return APIAccess{}, &sandbox.RefusedError{Type: sandbox.RefusalAccessDenied,
			Message: "MistralSandbox needs a sandbox API token: set KOYEB_API_TOKEN or pass one"}
	}
	if host == "" {
		host = s.Host
	}
	if host == "" {
		host = strings.TrimSpace(os.Getenv(EnvAPIHost))
	}
	if host == "" {
		host = DefaultAPIHost
	}
	return APIAccess{Token: token, Host: strings.TrimRight(host, "/")}, nil
}

// Sandbox is the Koyeb sandbox of one session.
type Sandbox struct {
	def      Definition
	settings Settings
	// HTTP sends the API and executor requests; nil uses http.DefaultClient.
	HTTP *http.Client
	// APITimeout bounds one Koyeb API call; zero is 10 seconds. A command is bounded by its own timeout only.
	APITimeout time.Duration
	// Bootstrap configures the Sandbox Proxy; nil uses the Mistral API key.
	Bootstrap *sandbox.BootstrapClient
	// Metrics observes creates and executions.
	Metrics sandbox.Metrics
	// Now makes times deterministic in tests.
	Now func() time.Time
	// Sleep waits between two readiness probes; nil uses time.Sleep.
	Sleep func(d time.Duration)
	// DeleteAt is the last moment the session can run; a sandbox without an explicit lifetime ends there.
	DeleteAt *float64
	// RootSessionID names the sandbox after its root session.
	RootSessionID string

	mu      sync.Mutex
	state   sandbox.State
	proxy   *sandbox.ProxyResource
	claimed bool
}

// New returns the Koyeb sandbox of definition.
func New(def Definition, settings Settings) *Sandbox {
	def.FillDefaults()
	return &Sandbox{def: def, settings: settings, Metrics: noopMetrics{}}
}

// Kind names the sandbox in metrics.
func (*Sandbox) Kind() string { return "mistral" }

// Workspace is the sandbox's workspace.
func (*Sandbox) Workspace() string { return sandbox.DefaultWorkspace }

// State is what a resumed session restores the sandbox from; it never holds the sandbox secret.
func (s *Sandbox) State() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]json.RawMessage(s.state.Clone())
}

// Restore returns the sandbox a resumed session continues.
func Restore(def Definition, settings Settings, state map[string]json.RawMessage) (*Sandbox, error) {
	decoded, err := sandbox.DecodeState(state)
	if err != nil {
		return nil, err
	}
	s := New(def, settings)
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
	return apiCallTimeout
}

func (s *Sandbox) access() (APIAccess, error) {
	s.mu.Lock()
	host := s.state.String("api_host")
	s.mu.Unlock()
	return s.settings.APIAccess(host)
}

// Start creates the sandbox, or reattaches the one State names.
func (s *Sandbox) Start(ctx context.Context, identity sandbox.ProvisioningIdentity) error {
	s.mu.Lock()
	if s.state.String("sandbox_id") != "" {
		s.mu.Unlock()
		return s.attach(ctx)
	}
	s.mu.Unlock()
	requestedAt := float64(s.now().Unix())
	ttl := sandbox.SandboxTTLSeconds(s.def.TTLSeconds, s.DeleteAt, requestedAt)
	started := s.now()
	result, err := s.create(ctx, identity, ttl)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.Metrics.RecordSandboxCreate("mistral", "unknown", "failure", sandbox.CreateFailureReason(err),
				identity.Generation > 1, s.now().Sub(started).Seconds())
		}
		return err
	}
	source := "fresh"
	if result.claimed {
		source = "pool"
	}
	s.Metrics.RecordSandboxCreate("mistral", source, "success", "none", identity.Generation > 1,
		s.now().Sub(started).Seconds())
	s.mu.Lock()
	s.state = result.state
	s.state.Set("lease_deadline", requestedAt+float64(ttl))
	s.claimed = result.claimed
	s.mu.Unlock()
	return nil
}

type createResult struct {
	state   sandbox.State
	claimed bool
}

func (s *Sandbox) create(ctx context.Context, identity sandbox.ProvisioningIdentity, ttl int) (createResult, error) {
	access, err := s.access()
	if err != nil {
		return createResult{}, err
	}
	if s.def.PreProvisionedSandboxID != "" {
		claimed, err := s.claimPreProvisioned(ctx, access)
		if err != nil {
			return createResult{}, err
		}
		if claimed != nil {
			return *claimed, nil
		}
	}
	name := sandbox.SandboxName(s.def.NamePrefix, identity, s.RootSessionID, SandboxNameMaxLength)
	service, err := s.createService(ctx, access, name, ttl)
	if err != nil {
		return createResult{}, err
	}
	if err := s.prepare(ctx, access, service); err != nil {
		_ = s.deleteService(ctx, access, service)
		return createResult{}, err
	}
	state := sandbox.State{}
	state.Set("sandbox_id", name)
	state.Set("app_id", service.appID)
	state.Set("service_id", service.serviceID)
	state.Set("sandbox_url", service.sandboxURL)
	state.Set("api_host", access.Host)
	return createResult{state: state}, nil
}

type koyebService struct {
	appID        string
	serviceID    string
	sandboxURL   []string
	secret       string
	deploymentID string
}

// createService creates the app and the service of a new sandbox (Python AsyncSandbox.create).
func (s *Sandbox) createService(ctx context.Context, access APIAccess, name string, ttl int) (*koyebService, error) {
	appName := fmt.Sprintf("sandbox-app-%s-%d", name, s.now().Unix())
	var app struct {
		App struct {
			ID string `json:"id"`
		} `json:"app"`
	}
	if err := s.api(ctx, access, http.MethodPost, "/v1/apps", map[string]any{
		"name": appName, "life_cycle": map[string]any{"delete_when_empty": true}}, &app); err != nil {
		return nil, s.createRefusal(ctx, access, err)
	}
	secret, err := newSecret()
	if err != nil {
		return nil, err
	}
	env := map[string]string{"SANDBOX_SECRET": secret}
	for key, value := range s.settings.ExtraEnv {
		env[key] = value
	}
	if s.def.LimitRuntimeMemory {
		env = sandbox.WithRuntimeMemoryLimits(env, s.def.InstanceType)
	}
	definition := s.deploymentDefinition(env)
	var service struct {
		Service struct {
			ID string `json:"id"`
		} `json:"service"`
	}
	if err := s.api(ctx, access, http.MethodPost, "/v1/services", map[string]any{
		"app_id": app.App.ID, "definition": definition, "name": name,
		"life_cycle": map[string]any{"delete_after_create": ttl}}, &service); err != nil {
		return nil, s.createRefusal(ctx, access, err)
	}
	return &koyebService{appID: app.App.ID, serviceID: service.Service.ID, secret: secret}, nil
}

// deploymentDefinition is the Koyeb deployment definition of the sandbox (Python create_deployment_definition).
func (s *Sandbox) deploymentDefinition(env map[string]string) map[string]any {
	envVars := make([]map[string]string, 0, len(env))
	for key, value := range env {
		envVars = append(envVars, map[string]string{"key": key, "value": value})
	}
	ports := []map[string]any{{"port": 3030, "protocol": "http"}, {"port": 3031, "protocol": "http"}}
	routes := []map[string]any{{"port": 3030, "path": "/koyeb-sandbox/"}, {"port": 3031, "path": "/"}}
	minScale := 1
	var targets []map[string]any
	if s.def.IdleTimeoutSeconds > 0 {
		minScale = 0
		delay := map[string]any{"deep_sleep_value": s.def.IdleTimeoutSeconds}
		if s.def.EnableLightSleep {
			delay = map[string]any{"light_sleep_value": s.def.IdleTimeoutSeconds, "deep_sleep_value": 3900}
		}
		targets = []map[string]any{{"sleep_idle_delay": delay}}
	}
	scalings := []map[string]any{{"min": minScale, "max": 1}}
	if targets != nil {
		scalings[0]["targets"] = targets
	}
	mesh := "auto"
	switch s.def.EnableMesh {
	case true:
		mesh = "enabled"
	case false:
		mesh = "disabled"
	}
	docker := map[string]any{"image": s.def.Image}
	if s.def.Privileged || s.def.DockerDaemonEnabled {
		docker["privileged"] = true
	}
	if s.settings.RegistrySecret != "" {
		docker["image_registry_secret"] = s.settings.RegistrySecret
	}
	if s.def.Entrypoint != nil {
		docker["entrypoint"] = s.def.Entrypoint
	}
	if s.def.Cmd != nil {
		docker["args"] = s.def.Cmd
	}
	definition := map[string]any{
		"name": s.def.NamePrefix + "-" + hex.EncodeToString([]byte(s.def.Image))[:8], "type": "SANDBOX",
		"docker": docker, "env": envVars, "ports": ports, "routes": routes,
		"instance_types": []map[string]any{{"type": s.def.InstanceType}}, "scalings": scalings,
		"regions": []string{s.def.Region}, "mesh": mesh,
	}
	if s.def.Egress.Mode != "allow_all" {
		network := map[string]any{"egress": map[string]any{"mode": "EGRESS_POLICY_MODE_DENY_ALL"}}
		if s.def.Egress.Mode == "custom" {
			allow := make([]map[string]any, 0, len(s.def.Egress.AllowCIDRs))
			for _, cidr := range s.def.Egress.AllowCIDRs {
				allow = append(allow, map[string]any{"cidr": cidr})
			}
			network["egress"].(map[string]any)["allow_list"] = allow
		}
		definition["network_policy"] = network
	}
	return definition
}

// createRefusal turns a refused create into the refusal the session ends with (Python _raise_if_koyeb_*).
func (s *Sandbox) createRefusal(ctx context.Context, access APIAccess, err error) error {
	var status *APIError
	if !errors.As(err, &status) {
		return err
	}
	switch {
	case status.StatusCode == 401 || status.StatusCode == 403:
		return &sandbox.RefusedError{Type: sandbox.RefusalAccessDenied, Message: fmt.Sprintf(
			"The sandbox API refused to create the sandbox (HTTP %d): the sandbox API token is invalid or may not "+
				"create sandboxes. Use a Mistral identity with the cloud_user role, then start the session again.",
			status.StatusCode)}
	case status.StatusCode == 404 && status.Body == "":
		return &sandbox.RefusedError{Type: sandbox.RefusalCreateRefused, Message: fmt.Sprintf(
			"No sandbox API answers at %s: creating the sandbox got HTTP 404 from that host. Set "+
				"AGENTS_SDK_KOYEB_SANDBOX_API_HOST to the URL of the sandbox API, then start the session again.",
			access.Host)}
	case status.StatusCode >= 400 && status.StatusCode < 500:
		if reason := s.quotaExhausted(ctx, access); reason != "" {
			return &sandbox.RefusedError{Type: sandbox.RefusalQuotaExceeded, Message: reason}
		}
	}
	return err
}

// quotaExhausted reads the organization's quota usage after a refusal (Python _raise_if_koyeb_quota_exhausted).
func (s *Sandbox) quotaExhausted(ctx context.Context, access APIAccess) string {
	var apps struct {
		Apps []struct {
			OrganizationID string `json:"organization_id"`
		} `json:"apps"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/apps?limit=1", nil, &apps); err != nil || len(apps.Apps) == 0 {
		return ""
	}
	var usage struct {
		Usage struct {
			AppsUsed        int `json:"apps_used"`
			AppsLimit       int `json:"apps_limit"`
			ServicesUsed    int `json:"services_used"`
			ServicesLimit   int `json:"services_limit"`
			MemoryMBUsed    int `json:"memory_mb_used"`
			MemoryMBLimit   int `json:"memory_mb_limit"`
			InstancesByType []struct {
				InstanceType string `json:"instance_type"`
				Used         int    `json:"used"`
				Limit        int    `json:"limit"`
			} `json:"instances_by_type"`
		} `json:"usage"`
	}
	path := "/v1/quotas/organizations/" + apps.Apps[0].OrganizationID + "/usage"
	if err := s.api(ctx, access, http.MethodGet, path, nil, &usage); err != nil {
		return ""
	}
	var exhausted []string
	if limit := usage.Usage.AppsLimit; limit > 0 && usage.Usage.AppsUsed >= limit {
		exhausted = append(exhausted, fmt.Sprintf("apps (%d of %d used)", usage.Usage.AppsUsed, limit))
	}
	if limit := usage.Usage.ServicesLimit; limit > 0 && usage.Usage.ServicesUsed >= limit {
		exhausted = append(exhausted, fmt.Sprintf("services (%d of %d used)", usage.Usage.ServicesUsed, limit))
	}
	for _, instance := range usage.Usage.InstancesByType {
		if instance.InstanceType == s.def.InstanceType && instance.Limit > 0 && instance.Used >= instance.Limit {
			exhausted = append(exhausted, fmt.Sprintf("%s instances (%d of %d used)", instance.InstanceType,
				instance.Used, instance.Limit))
		}
	}
	if len(exhausted) == 0 {
		return ""
	}
	return fmt.Sprintf("The sandbox API refused to create the sandbox: the organization has reached its quota of %s. "+
		"Delete the sandboxes and apps you no longer need, or ask for a higher quota, then start the session again.",
		strings.Join(exhausted, ", "))
}

// claimPreProvisioned claims the sandbox the definition names (Python _claim_koyeb_sandbox).
func (s *Sandbox) claimPreProvisioned(ctx context.Context, access APIAccess) (*createResult, error) {
	service, err := s.getService(ctx, access, s.def.PreProvisionedSandboxID)
	if err != nil {
		return nil, err
	}
	if err := s.extendLifecycle(ctx, access, service.serviceID, s.def.TTLSeconds); err != nil {
		return nil, err
	}
	state := sandbox.State{}
	state.Set("sandbox_id", s.def.PreProvisionedSandboxID)
	state.Set("app_id", service.appID)
	state.Set("service_id", service.serviceID)
	state.Set("sandbox_url", service.sandboxURL)
	state.Set("api_host", access.Host)
	return &createResult{state: state, claimed: true}, nil
}

// prepare waits until a new sandbox runs commands and starts what its definition asks for (Python
// _prepare_new_koyeb_sandbox).
func (s *Sandbox) prepare(ctx context.Context, access APIAccess, service *koyebService) error {
	if err := s.waitReady(ctx, access, service); err != nil {
		return s.deploymentFailure(ctx, access, service, err)
	}
	if err := s.probe(ctx, service, false); err != nil {
		return err
	}
	if _, err := s.exec(ctx, service, "mkdir -p "+sandbox.ShellQuote(sandbox.DefaultWorkspace), "", nil,
		s.def.ReadinessProbeTimeoutSeconds); err != nil {
		return fmt.Errorf("MistralSandbox workspace setup failed: %w", err)
	}
	if s.def.DockerDaemonEnabled {
		command := "sudo -n start-dockerd " + sandbox.ShellQuote(s.def.DockerDaemonNetworkMode)
		result, err := s.exec(ctx, service, command, "", nil, s.def.SetupScriptTimeoutSeconds)
		if err != nil {
			return err
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("MistralSandbox Docker daemon startup failed: %s", outputOf(result))
		}
		if err := s.probe(ctx, service, true); err != nil {
			return err
		}
	}
	return nil
}

// waitReady waits for the deployment to be healthy and the executor to answer (Python wait_ready).
func (s *Sandbox) waitReady(ctx context.Context, access APIAccess, service *koyebService) error {
	deadline := s.now().Add(time.Duration(s.def.WaitReadyTimeoutSeconds) * time.Second)
	interval := 100 * time.Millisecond
	for s.now().Before(deadline) {
		deployment, err := s.latestDeployment(ctx, access, service.serviceID)
		if err != nil {
			return err
		}
		if deployment != nil {
			if deployment.Status == "ERROR" || deployment.Status == "ERRORING" {
				return fmt.Errorf("deployment reached status %s", deployment.Status)
			}
			if deployment.Status == "HEALTHY" {
				if deployment.SandboxURL != "" {
					service.sandboxURL = []string{deployment.SandboxURL + "/koyeb-sandbox", deployment.RoutingKey}
				}
				if s.executorHealthy(ctx, service) {
					return nil
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.sleep(interval)
		interval = min(interval*2, time.Duration(s.def.ReadinessIntervalSeconds*float64(time.Second)))
	}
	return fmt.Errorf("MistralSandbox wait_ready timed out")
}

// deploymentFailure stops the create for good when Koyeb reports the deployment failed (Python
// _raise_if_koyeb_deployment_failed).
func (s *Sandbox) deploymentFailure(ctx context.Context, access APIAccess, service *koyebService, cause error) error {
	deployment, err := s.latestDeployment(ctx, access, service.serviceID)
	if err != nil || deployment == nil || (deployment.Status != "ERROR" && deployment.Status != "ERRORING") {
		return cause
	}
	reason := strings.Join(deployment.Messages, "; ")
	if reason == "" {
		reason = "no reason given"
	}
	message := fmt.Sprintf("The sandbox deployment failed with status %s: %s.", deployment.Status, reason)
	if s.settings.RegistrySecret == "" {
		message += fmt.Sprintf(" If the sandbox could not pull %s, make the image public or set "+
			"AGENTS_SDK_MISTRAL_SANDBOX_REGISTRY_SECRET to a registry secret that can pull it.", s.def.Image)
	}
	return &sandbox.RefusedError{Type: sandbox.RefusalDeploymentFailed, Message: message}
}

type deploymentInfo struct {
	Status     string
	Messages   []string
	SandboxURL string
	RoutingKey string
}

func (s *Sandbox) latestDeployment(ctx context.Context, access APIAccess, serviceID string) (*deploymentInfo, error) {
	var service struct {
		Service struct {
			ActiveDeploymentID string `json:"active_deployment_id"`
			LatestDeploymentID string `json:"latest_deployment_id"`
		} `json:"service"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/services/"+serviceID, nil, &service); err != nil {
		return nil, err
	}
	deploymentID := service.Service.ActiveDeploymentID
	if deploymentID == "" {
		deploymentID = service.Service.LatestDeploymentID
	}
	if deploymentID == "" {
		return nil, nil
	}
	var deployment struct {
		Deployment struct {
			Status   string   `json:"status"`
			Messages []string `json:"messages"`
			Metadata *struct {
				Sandbox *struct {
					PublicURL  string  `json:"public_url"`
					RoutingKey *string `json:"routing_key"`
				} `json:"sandbox"`
			} `json:"metadata"`
		} `json:"deployment"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/deployments/"+deploymentID, nil, &deployment); err != nil {
		return nil, err
	}
	info := &deploymentInfo{Status: deployment.Deployment.Status, Messages: deployment.Deployment.Messages}
	if deployment.Deployment.Metadata != nil && deployment.Deployment.Metadata.Sandbox != nil {
		info.SandboxURL = deployment.Deployment.Metadata.Sandbox.PublicURL
		if deployment.Deployment.Metadata.Sandbox.RoutingKey != nil {
			info.RoutingKey = *deployment.Deployment.Metadata.Sandbox.RoutingKey
		}
	}
	return info, nil
}

// executorHealthy checks the sandbox executor's health endpoint.
func (s *Sandbox) executorHealthy(ctx context.Context, service *koyebService) bool {
	if len(service.sandboxURL) == 0 || service.sandboxURL[0] == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, s.apiTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(service.sandboxURL[0], "/")+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

// probe runs the readiness probes until one attempt passes (Python _wait_until_koyeb_sandbox_ready).
func (s *Sandbox) probe(ctx context.Context, service *koyebService, docker bool) error {
	probes := [][2]string{{"echo ok", "ok"}}
	if docker {
		probes = append(probes, [2]string{"test -S /var/run/docker.sock && docker info >/dev/null && echo docker-ok",
			"docker-ok"})
	}
	for attempt := 1; attempt <= s.def.ReadinessMaxRetries; attempt++ {
		passed := true
		for _, probe := range probes {
			result, err := s.exec(ctx, service, probe[0], "", nil, s.def.ReadinessProbeTimeoutSeconds)
			if err != nil || result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != probe[1] {
				passed = false
				break
			}
		}
		if passed {
			return nil
		}
		if attempt < s.def.ReadinessMaxRetries {
			s.sleep(time.Duration(s.def.ReadinessIntervalSeconds * float64(time.Second)))
		}
	}
	name := "MistralSandbox readiness"
	if docker {
		name = "Docker readiness"
	}
	return fmt.Errorf("%s probe failed", name)
}

// attach reconnects to the sandbox State names; it never creates one.
func (s *Sandbox) attach(ctx context.Context) error {
	return s.openProxy(ctx, false)
}

// ConfigureNewProxy is the provisioning step that configures the Sandbox Proxy on a new sandbox.
func (s *Sandbox) ConfigureNewProxy(ctx context.Context) error { return s.openProxy(ctx, true) }

// RunSetupScript is the provisioning step that runs the setup script; a claimed pool sandbox already ran it.
func (s *Sandbox) RunSetupScript(ctx context.Context) error {
	if s.def.SetupScript == "" {
		return nil
	}
	s.mu.Lock()
	claimed := s.claimed
	s.mu.Unlock()
	if claimed {
		return nil
	}
	result, err := s.execState(ctx, s.def.SetupScript, "", nil, s.def.SetupScriptTimeoutSeconds)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return sandbox.NewSetupScriptFailedError("MistralSandbox", result.ExitCode, outputOf(result))
	}
	return nil
}

func firstNonEmpty(first, second string) string {
	if first != "" {
		return first
	}
	return second
}

func outputOf(result sandbox.ExecuteResult) string {
	if out := strings.TrimSpace(result.Stderr); out != "" {
		return out
	}
	if out := strings.TrimSpace(result.Stdout); out != "" {
		return out
	}
	return "<empty output>"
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
	client, _ := mistralapi.New()
	return sandbox.NewBootstrapClient(client)
}

// Stop deletes the sandbox.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.mu.Lock()
	appID := s.state.String("app_id")
	s.state = sandbox.State{}
	s.mu.Unlock()
	if appID == "" {
		return nil
	}
	access, err := s.access()
	if err != nil {
		return err
	}
	return s.api(ctx, access, http.MethodDelete, "/v1/apps/"+appID, nil, nil)
}

// Execute runs a command in the sandbox.
func (s *Sandbox) Execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	started := s.now()
	result, err := s.execute(ctx, request)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.Metrics.RecordSandboxExec("mistral", "error", s.now().Sub(started).Seconds())
		}
		return sandbox.ExecuteResult{}, err
	}
	outcome := "success"
	if result.ExitCode != 0 {
		outcome = "nonzero_exit"
	}
	s.Metrics.RecordSandboxExec("mistral", outcome, s.now().Sub(started).Seconds())
	return result, nil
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
			command = proxy.PrepareCommand(command)
		}
	}
	timeout := request.TimeoutSeconds
	if timeout <= 0 {
		timeout = s.def.DefaultExecTimeoutSeconds
	}
	return s.execState(ctx, command, request.Cwd, request.Env, timeout)
}

// execState runs a command on the sandbox State names.
func (s *Sandbox) execState(ctx context.Context, command, cwd string, env map[string]string,
	timeout int) (sandbox.ExecuteResult, error) {
	s.mu.Lock()
	state := s.state.Clone()
	s.mu.Unlock()
	service := &koyebService{appID: state.String("app_id"), serviceID: state.String("service_id"),
		sandboxURL: state.Strings("sandbox_url")}
	secret, err := s.secret(ctx, state.String("service_id"))
	if err != nil {
		return sandbox.ExecuteResult{}, err
	}
	service.secret = secret
	result, err := s.exec(ctx, service, command, cwd, env, timeout)
	if err != nil {
		if s.confirmAbsence(ctx, state) {
			return sandbox.ExecuteResult{}, &sandbox.LostError{Message: "MistralSandbox no longer exists"}
		}
		return sandbox.ExecuteResult{}, err
	}
	return result, nil
}

// exec runs a command on the sandbox's executor, streaming its output over SSE (Python _exec_within_timeout).
func (s *Sandbox) exec(ctx context.Context, service *koyebService, command, cwd string, env map[string]string,
	timeout int) (sandbox.ExecuteResult, error) {
	if len(service.sandboxURL) == 0 || service.sandboxURL[0] == "" {
		return sandbox.ExecuteResult{}, &sandbox.LostError{Message: "Sandbox URL is not available"}
	}
	body, _ := json.Marshal(map[string]any{"cmd": command, "cwd": cwd, "env": env})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(service.sandboxURL[0], "/")+
		"/run_streaming", bytes.NewReader(body))
	if err != nil {
		return sandbox.ExecuteResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+service.secret)
	if len(service.sandboxURL) > 1 && service.sandboxURL[1] != "" {
		req.Header.Set("X-Routing-Key", service.sandboxURL[1])
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	resp, err := s.client().Do(req.WithContext(runCtx))
	if err != nil {
		if runCtx.Err() != nil {
			return timedOut(timeout, "", ""), nil
		}
		return sandbox.ExecuteResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		raw, _ := io.ReadAll(resp.Body)
		return sandbox.ExecuteResult{}, &APIError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(resp.Body)
		return sandbox.ExecuteResult{}, &APIError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	var stdout, stderr strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var event struct {
			Stream string `json:"stream"`
			Data   string `json:"data"`
			Code   *int   `json:"code"`
			Error  any    `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(line[5:])), &event); err != nil {
			continue
		}
		switch {
		case event.Stream == "stdout":
			stdout.WriteString(event.Data)
		case event.Stream == "stderr":
			stderr.WriteString(event.Data)
		case event.Code != nil:
			return sandbox.ExecuteResult{ExitCode: *event.Code, Stdout: sandbox.MaskProxyTokens(stdout.String()),
				Stderr: sandbox.MaskProxyTokens(stderr.String())}, nil
		case event.Error != nil:
			return sandbox.ExecuteResult{ExitCode: 1, Stderr: fmt.Sprint(event.Error)}, nil
		}
	}
	if runCtx.Err() != nil {
		return timedOut(timeout, stdout.String(), stderr.String()), nil
	}
	if err := scanner.Err(); err != nil {
		if runCtx.Err() != nil {
			return timedOut(timeout, stdout.String(), stderr.String()), nil
		}
		return sandbox.ExecuteResult{}, err
	}
	return sandbox.ExecuteResult{}, fmt.Errorf("MistralSandbox command returned an incomplete result")
}

func timedOut(timeout int, stdout, stderr string) sandbox.ExecuteResult {
	note := fmt.Sprintf("MistralSandbox command timed out after %ds", timeout)
	printed := strings.TrimRight(stderr, "\n")
	if printed != "" {
		return sandbox.ExecuteResult{ExitCode: TimeoutExitCode, Stdout: stdout, Stderr: printed + "\n" + note}
	}
	return sandbox.ExecuteResult{ExitCode: TimeoutExitCode, Stdout: stdout, Stderr: note}
}

// secret returns the sandbox secret, looking it up from Koyeb when the process does not hold it.
func (s *Sandbox) secret(ctx context.Context, serviceID string) (string, error) {
	secretsMu.Lock()
	cached, ok := secrets[serviceID]
	secretsMu.Unlock()
	if ok {
		return cached, nil
	}
	access, err := s.access()
	if err != nil {
		return "", err
	}
	service, err := s.getService(ctx, access, serviceID)
	if err != nil {
		return "", err
	}
	if service.secret == "" {
		return "", fmt.Errorf("MistralSandbox lookup returned no secret")
	}
	secretsMu.Lock()
	secrets[serviceID] = service.secret
	secretsMu.Unlock()
	return service.secret, nil
}

// getService looks a sandbox up by its service ID (Python AsyncSandbox.get_from_id).
func (s *Sandbox) getService(ctx context.Context, access APIAccess, serviceID string) (*koyebService, error) {
	var service struct {
		Service struct {
			ID                 string `json:"id"`
			AppID              string `json:"app_id"`
			Name               string `json:"name"`
			ActiveDeploymentID string `json:"active_deployment_id"`
			LatestDeploymentID string `json:"latest_deployment_id"`
		} `json:"service"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/services/"+serviceID, nil, &service); err != nil {
		return nil, err
	}
	out := &koyebService{serviceID: service.Service.ID, appID: service.Service.AppID}
	deploymentID := service.Service.ActiveDeploymentID
	if deploymentID == "" {
		deploymentID = service.Service.LatestDeploymentID
	}
	if deploymentID == "" {
		return out, nil
	}
	var deployment struct {
		Deployment struct {
			Definition *struct {
				Env []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"env"`
			} `json:"definition"`
			Metadata *struct {
				Sandbox *struct {
					PublicURL  string  `json:"public_url"`
					RoutingKey *string `json:"routing_key"`
				} `json:"sandbox"`
			} `json:"metadata"`
		} `json:"deployment"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/deployments/"+deploymentID, nil, &deployment); err != nil {
		return out, nil
	}
	for _, env := range deployment.Deployment.Definition.Env {
		if env.Key == "SANDBOX_SECRET" {
			out.secret = env.Value
		}
	}
	if deployment.Deployment.Metadata != nil && deployment.Deployment.Metadata.Sandbox != nil {
		url := []string{deployment.Deployment.Metadata.Sandbox.PublicURL + "/koyeb-sandbox"}
		if deployment.Deployment.Metadata.Sandbox.RoutingKey != nil {
			url = append(url, *deployment.Deployment.Metadata.Sandbox.RoutingKey)
		}
		out.sandboxURL = url
	}
	return out, nil
}

// extendLifecycle sets the sandbox's lifetime (Python update_lifecycle).
func (s *Sandbox) extendLifecycle(ctx context.Context, access APIAccess, serviceID string, ttl int) error {
	var service struct {
		Service struct {
			LatestDeploymentID string `json:"latest_deployment_id"`
			LifeCycle          *struct {
				DeleteAfterSleep int `json:"delete_after_sleep"`
			} `json:"life_cycle"`
		} `json:"service"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/services/"+serviceID, nil, &service); err != nil {
		return err
	}
	var deployment struct {
		Deployment struct {
			Definition map[string]any `json:"definition"`
		} `json:"deployment"`
	}
	if err := s.api(ctx, access, http.MethodGet, "/v1/deployments/"+service.Service.LatestDeploymentID, nil,
		&deployment); err != nil {
		return err
	}
	lifeCycle := map[string]any{"delete_after_create": ttl}
	if service.Service.LifeCycle != nil {
		lifeCycle["delete_after_sleep"] = service.Service.LifeCycle.DeleteAfterSleep
	}
	return s.api(ctx, access, http.MethodPut, "/v1/services/"+serviceID, map[string]any{
		"definition": deployment.Deployment.Definition, "life_cycle": lifeCycle}, nil)
}

// confirmAbsence asks Koyeb's control plane whether the sandbox is gone (Python _confirm_koyeb_sandbox_absence).
func (s *Sandbox) confirmAbsence(ctx context.Context, state sandbox.State) bool {
	serviceID := state.String("service_id")
	if serviceID == "" {
		return false
	}
	access, err := s.settings.APIAccess(state.String("api_host"))
	if err != nil {
		return false
	}
	checkCtx, cancel := context.WithTimeout(ctx, timedOutAbsenceCheckSeconds*time.Second)
	defer cancel()
	resources := []string{"/v1/services/" + serviceID}
	if appID := state.String("app_id"); appID != "" {
		resources = append(resources, "/v1/apps/"+appID)
	}
	for _, resource := range resources {
		raw, status, err := s.rawAPI(checkCtx, access, http.MethodGet, resource, nil)
		if err != nil {
			continue
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(raw, &body) != nil {
			continue
		}
		if status == http.StatusNotFound && string(body["code"]) == `"not_found"` {
			return true
		}
		if status >= 200 && status < 300 {
			kind := "service"
			if strings.Contains(resource, "/apps/") {
				kind = "app"
			}
			var entry struct {
				Status string `json:"status"`
			}
			if json.Unmarshal(body[kind], &entry) == nil && (entry.Status == "DELETING" || entry.Status == "DELETED") {
				return true
			}
		}
	}
	return false
}

// WriteFiles uploads the files of source under root (Python _koyeb_write_files).
func (s *Sandbox) WriteFiles(ctx context.Context, request sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	s.mu.Lock()
	state := s.state.Clone()
	s.mu.Unlock()
	if state.String("sandbox_id") == "" {
		return sandbox.WriteFilesResult{}, errors.New("MistralSandbox is not created")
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
	secret, err := s.secret(ctx, state.String("service_id"))
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	service := &koyebService{serviceID: state.String("service_id"), sandboxURL: state.Strings("sandbox_url"), secret: secret}
	prefix := sandbox.UploadPrefix()
	var parts []string
	write := func(part string, encoded []byte) error {
		return s.writeFile(service, ctx, part, string(encoded))
	}
	if parts, err = sandbox.UploadParts(ctx, compressed.Bytes(), prefix, write); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	bundleDirectory := ""
	if isPublication {
		bundleDirectory = publication.Directory
	}
	command := sandbox.ExtractFilesCommand(prefix, len(parts), root, request.Replace, bundleDirectory)
	result, err := s.exec(ctx, service, command, "/", nil, UploadStepTimeoutSeconds)
	if err != nil {
		_, _ = s.exec(ctx, service, sandbox.ShellJoin(append([]string{"rm", "-f", "--"}, parts...)...), "/", nil, 60)
		return sandbox.WriteFilesResult{}, err
	}
	if result.ExitCode != 0 {
		_, _ = s.exec(ctx, service, sandbox.ShellJoin(append([]string{"rm", "-f", "--"}, parts...)...), "/", nil, 60)
		return sandbox.WriteFilesResult{}, fmt.Errorf("MistralSandbox file extraction into %s failed: %s", root,
			sandbox.MaskProxyTokens(firstNonEmpty(result.Stderr, result.Stdout)))
	}
	return sandbox.WriteFilesResult{Root: root, SourceResult: resolved.Result}, nil
}

// writeFile writes a file through the executor's filesystem API (Python sandbox.filesystem.write_file).
func (s *Sandbox) writeFile(service *koyebService, ctx context.Context, path, content string) error {
	if len(service.sandboxURL) == 0 || service.sandboxURL[0] == "" {
		return &sandbox.LostError{Message: "Sandbox URL is not available"}
	}
	ctx, cancel := context.WithTimeout(ctx, s.apiTimeout())
	defer cancel()
	body, _ := json.Marshal(map[string]any{"path": path, "content": content})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(service.sandboxURL[0], "/")+
		"/write_file", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+service.secret)
	if len(service.sandboxURL) > 1 && service.sandboxURL[1] != "" {
		req.Header.Set("X-Routing-Key", service.sandboxURL[1])
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return &APIError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	var reply struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &reply) == nil && !reply.Success {
		return fmt.Errorf("Failed to write file: %s", reply.Error)
	}
	return nil
}

// ReadFile reads a file through the sandbox's own python3.
func (s *Sandbox) ReadFile(ctx context.Context, request sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	return sandbox.ReadFileThroughExec(ctx, s, request, sandbox.DefaultWorkspace, s.def.DefaultExecTimeoutSeconds,
		"Mistral")
}

// ResolveFilesRoot maps a namespace to the folder a managed sandbox writes it to.
func (*Sandbox) ResolveFilesRoot(namespace string) (string, bool) {
	return sandbox.ManagedFilesRoot(namespace), true
}

// APIError is a refused or failed call to the Koyeb API.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("koyeb: HTTP %d: %s", e.StatusCode, strings.TrimSpace(e.Body))
}

func (s *Sandbox) api(ctx context.Context, access APIAccess, method, path string, body, out any) error {
	raw, status, err := s.rawAPI(ctx, access, method, path, body)
	if err != nil {
		return err
	}
	if status >= 400 {
		return &APIError{StatusCode: status, Body: string(raw)}
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (s *Sandbox) rawAPI(ctx context.Context, access APIAccess, method, path string, body any) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, s.apiTimeout())
	defer cancel()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, access.Host+path, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+access.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	return raw, resp.StatusCode, nil
}

// secrets caches each sandbox's secret by service ID (Python koyeb_secrets): the secret plus the sandbox URL is
// enough to run any command, so it never travels through a session's state.
var (
	secretsMu sync.Mutex
	secrets   = map[string]string{}
)

func newSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func (s *Sandbox) deleteService(ctx context.Context, access APIAccess, service *koyebService) error {
	return s.api(ctx, access, http.MethodDelete, "/v1/apps/"+service.appID, nil, nil)
}

type noopMetrics struct{}

func (noopMetrics) RecordSandboxCreate(string, string, string, string, bool, float64) {}
func (noopMetrics) RecordSandboxExec(string, string, float64)                         {}
