// Package app is the application layer of the `agents` CLI (Python vibe_agents.sdk.app): loading a project's
// agent, the checks a command runs before it starts one, the control-plane operations of `agents list`,
// `agents logs`, `agents deploy` and `agents shutdown`, the terminal chat and the app server. The CLI in
// cmd/agents is only a rendering layer over it.
package app

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
)

// PublicMistralAPI is the root of the public Mistral API (Python SERVERS[SERVER_GLOBAL]).
const PublicMistralAPI = "https://api.mistral.ai"

// MistralAPIURLNames are the variables that name the Mistral API root, in order (Python MISTRAL_API_URL_ENV_VARS).
var MistralAPIURLNames = []string{"MISTRAL_API_URL", "MISTRAL_SERVER_URL"}

// ManagedK8SClusterSentinel is the value of DEPLOYMENT_LOCATION_K8S_CLUSTER on a worker Mistral operates.
const ManagedK8SClusterSentinel = "managed"

// Env reads environment variables; nil is the process's environment.
type Env map[string]string

// ProcessEnv is the process's environment.
func ProcessEnv() Env { return nil }

// lookup is os.LookupEnv on the environment.
func (e Env) lookup(name string) (string, bool) {
	if e == nil {
		return os.LookupEnv(name)
	}
	value, ok := e[name]
	return value, ok
}

func (e Env) get(name string) string {
	if e == nil {
		return os.Getenv(name)
	}
	return e[name]
}

// names returns every variable name the environment sets.
func (e Env) names() []string {
	if e == nil {
		var names []string
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			names = append(names, name)
		}
		sort.Strings(names)
		return names
	}
	names := make([]string, 0, len(e))
	for name := range e {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// MistralAPIURL returns the first non-empty Mistral API root URL among names, without a trailing slash.
func MistralAPIURL(env Env, names ...string) string {
	if len(names) == 0 {
		names = MistralAPIURLNames
	}
	for _, name := range names {
		if value := strings.TrimSpace(env.get(name)); value != "" {
			return strings.TrimRight(value, "/")
		}
	}
	return ""
}

// MistralAPIRoot is the Mistral API root the SDK talks to: MISTRAL_API_URL (or an alias), else the public API.
func MistralAPIRoot(env Env) string {
	if value := MistralAPIURL(env); value != "" {
		return value
	}
	return PublicMistralAPI
}

// IsPublicMistralAPI reports whether rawURL is on the host of the public Mistral API.
func IsPublicMistralAPI(rawURL string) bool {
	return hostOf(rawURL) == hostOf(PublicMistralAPI)
}

// OtherInstallAPIRoot is the API root of the install that names set, or "" on a public Mistral API host. The
// root is returned without "/v1", which MISTRAL_SERVER_URL often names.
func OtherInstallAPIRoot(env Env, names ...string) string {
	if len(names) == 0 {
		names = MistralAPIURLNames
	}
	value := MistralAPIURL(env, names...)
	if value == "" || IsPublicMistralAPI(value) {
		return ""
	}
	return strings.TrimSuffix(value, "/v1")
}

// IsManagedWorker reports whether Mistral operates this worker, as opposed to a self-hosted one.
func IsManagedWorker(env Env) bool {
	return env.get("DEPLOYMENT_LOCATION_K8S_CLUSTER") == ManagedK8SClusterSentinel
}

func hostOf(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

// SettingsError says the environment does not configure a command; the message names what to set (Python
// SettingsError).
type SettingsError struct{ Message string }

func (e *SettingsError) Error() string { return e.Message }

// ControlPlaneSettings are the control plane URL and API key a command that calls the Agents API needs
// (Python ControlPlaneSettings and AuthenticatedControlPlaneSettings).
type ControlPlaneSettings struct {
	// DeployControlPlaneURL is the Agents API route; it defaults to the Mistral API root + "/v2/agents".
	DeployControlPlaneURL string
	// APIKey is MISTRAL_API_KEY (or PROD_MISTRAL_API_KEY), stripped.
	APIKey string
	// CodeVersion is the release of the code `agents serve` runs; "" lets the SDK hash the project.
	CodeVersion string
}

// LoadControlPlaneSettings reads the settings from the environment, or a SettingsError naming what to set.
func LoadControlPlaneSettings(env Env) (*ControlPlaneSettings, error) {
	settings := &ControlPlaneSettings{CodeVersion: strings.TrimSpace(env.get("AGENTS_SDK_CODE_VERSION"))}
	if _, set := env.lookup("AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL"); set {
		settings.DeployControlPlaneURL = strings.TrimSpace(env.get("AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL"))
	} else {
		settings.DeployControlPlaneURL = MistralAPIRoot(env) + "/v2/agents"
	}
	key := strings.TrimSpace(env.get("MISTRAL_API_KEY"))
	if key == "" {
		key = strings.TrimSpace(env.get("PROD_MISTRAL_API_KEY"))
	}
	settings.APIKey = key
	var issues []string
	if strings.TrimSpace(settings.DeployControlPlaneURL) == "" {
		issues = append(issues, "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL must be set")
	}
	if settings.APIKey == "" {
		issues = append(issues, "MISTRAL_API_KEY must be set")
	}
	if len(issues) > 0 {
		return nil, &SettingsError{Message: strings.Join(issues, "; ")}
	}
	return settings, nil
}

// DeploySettings are what a deploy waits on, on top of the control plane settings (Python DeploySettings).
type DeploySettings struct {
	ControlPlaneSettings
	// DeployWaitTimeoutSeconds bounds the wait for the deployment; 300 by default.
	DeployWaitTimeoutSeconds float64
	// DeployPollIntervalSeconds is the time between two status reads; 3 by default.
	DeployPollIntervalSeconds float64
	// DeployWorkflowDeploymentsURL is the Workflows API's deployments, whose /{name}/logs route serves a
	// managed worker's output.
	DeployWorkflowDeploymentsURL string
}

// LoadDeploySettings reads the deploy settings from the environment.
func LoadDeploySettings(env Env) (*DeploySettings, error) {
	control, err := LoadControlPlaneSettings(env)
	if err != nil {
		return nil, err
	}
	settings := &DeploySettings{ControlPlaneSettings: *control, DeployWaitTimeoutSeconds: 300,
		DeployPollIntervalSeconds: 3, DeployWorkflowDeploymentsURL: MistralAPIRoot(env) + "/v1/workflows/deployments"}
	var issues []string
	if value := strings.TrimSpace(env.get("AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS")); value != "" {
		seconds, err := positiveFloat(value)
		if err != nil {
			issues = append(issues, "AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS "+err.Error())
		} else {
			settings.DeployWaitTimeoutSeconds = seconds
		}
	}
	if value := strings.TrimSpace(env.get("AGENTS_SDK_DEPLOY_POLL_INTERVAL_SECONDS")); value != "" {
		seconds, err := positiveFloat(value)
		if err != nil {
			issues = append(issues, "AGENTS_SDK_DEPLOY_POLL_INTERVAL_SECONDS "+err.Error())
		} else {
			settings.DeployPollIntervalSeconds = seconds
		}
	}
	if configured := strings.TrimSpace(env.get("AGENTS_SDK_DEPLOY_WORKFLOW_DEPLOYMENTS_URL")); configured != "" {
		settings.DeployWorkflowDeploymentsURL = configured
	}
	if len(issues) > 0 {
		return nil, &SettingsError{Message: strings.Join(issues, "; ")}
	}
	return settings, nil
}

func positiveFloat(value string) (float64, error) {
	var number float64
	if _, err := fmt.Sscanf(value, "%g", &number); err != nil || number <= 0 {
		return 0, fmt.Errorf("must be greater than 0 (got %s)", pyRepr(value))
	}
	return number, nil
}

// SessionClientSettings are how a client starts a Session (Python SessionClientSettings).
type SessionClientSettings struct {
	// SessionStartupTimeoutSeconds is the readiness budget of a start; 900 by default.
	SessionStartupTimeoutSeconds float64
	// StrictSources is AGENTS_SDK_STRICT_SOURCES: fail a start that leaves out an MCP server or a connector.
	StrictSources bool
}

// LoadSessionClientSettings reads the session client settings from the environment.
func LoadSessionClientSettings(env Env) (*SessionClientSettings, error) {
	settings := &SessionClientSettings{SessionStartupTimeoutSeconds: 900}
	if value := strings.TrimSpace(env.get("AGENTS_SDK_SESSION_STARTUP_TIMEOUT_SECONDS")); value != "" {
		seconds, err := positiveFloat(value)
		if err != nil {
			return nil, &SettingsError{Message: "AGENTS_SDK_SESSION_STARTUP_TIMEOUT_SECONDS " + err.Error()}
		}
		settings.SessionStartupTimeoutSeconds = seconds
	}
	settings.StrictSources = parseBool(env.get("AGENTS_SDK_STRICT_SOURCES"))
	return settings, nil
}

// ErrUnusedEnvironment is the base of UnusedEnvironmentError, for errors.Is.
var ErrUnusedEnvironment = errors.New("unused environment")

// UnusedEnvironmentError is the refusal of AGENTS_SDK_STRICT_SETTINGS (Python UnusedEnvironmentError).
type UnusedEnvironmentError struct{ Message string }

func (e *UnusedEnvironmentError) Error() string { return e.Message }
func (e *UnusedEnvironmentError) Unwrap() error { return ErrUnusedEnvironment }

// readDirectly are the variables read directly, outside any settings.
var readDirectly = map[string]bool{
	"AGENTS_SDK_DEBUG": true, "AGENTS_SDK_EXPERIMENTAL_WARNINGS": true, "AGENTS_SDK_STRICT_SETTINGS": true,
	"AGENTS_SDK_SERVE_SEND_CONFIG": true,
}

// RetiredEnvNames are names the SDK once read, with what to do now.
var RetiredEnvNames = map[string]string{
	"AGENTS_SDK_REMOTE_RUNTIME": "the SDK no longer reads it; remove it",
	"AGENTS_SDK_DEPLOY_RUNTIME_LOGS_URL": "the SDK no longer reads it: logs come from the Workflows API, at " +
		"AGENTS_SDK_DEPLOY_WORKFLOW_DEPLOYMENTS_URL, which follows MISTRAL_API_URL; remove it",
}

// KnownEnvNames are every AGENTS_SDK_ variable a setting of the SDK reads.
var KnownEnvNames = map[string]bool{
	"AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": true, "AGENTS_SDK_CODE_VERSION": true,
	"AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS": true, "AGENTS_SDK_DEPLOY_POLL_INTERVAL_SECONDS": true,
	"AGENTS_SDK_DEPLOY_WORKFLOW_DEPLOYMENTS_URL": true, "AGENTS_SDK_SESSION_STARTUP_TIMEOUT_SECONDS": true,
	"AGENTS_SDK_STRICT_SOURCES": true, "AGENTS_SDK_ENCRYPTION_KEY": true,
	"AGENTS_SDK_ENCRYPTION_PREVIOUS_KEY": true, "AGENTS_SDK_TELEMETRY_ENABLED": true,
	"AGENTS_SDK_TELEMETRY_SERVER_URL": true, "AGENTS_SDK_WEB_FETCH_EGRESS_PROXY_URL": true,
	"AGENTS_SDK_MISTRAL_CLOUD_API_URL": true, "AGENTS_SDK_MISTRAL_SANDBOX_GATEWAY_URL": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_API_HOST": true, "AGENTS_SDK_MISTRAL_SANDBOX_REGISTRY_SECRET": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_EXTRA_ENV": true, "AGENTS_SDK_MISTRAL_SANDBOX_POOL_SCOPE": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_IMAGE": true, "AGENTS_SDK_MISTRAL_SANDBOX_INSTANCE_TYPE": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_REGION": true, "AGENTS_SDK_MISTRAL_SANDBOX_NAME_PREFIX": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_TTL_SECONDS": true, "AGENTS_SDK_MISTRAL_SANDBOX_IDLE_TIMEOUT_SECONDS": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_DEFAULT_EXEC_TIMEOUT_SECONDS": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_PRIVILEGED":                   true, "AGENTS_SDK_MISTRAL_SANDBOX_DOCKER_DAEMON_ENABLED": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_DOCKER_DAEMON_NETWORK_MODE": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_ENABLE_LIGHT_SLEEP":         true, "AGENTS_SDK_MISTRAL_SANDBOX_SETUP_SCRIPT": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_SETUP_SCRIPT_TIMEOUT_SECONDS":    true,
	"AGENTS_SDK_MISTRAL_SANDBOX_READINESS_MAX_RETRIES":           true,
	"AGENTS_SDK_MISTRAL_SANDBOX_READINESS_INTERVAL_SECONDS":      true,
	"AGENTS_SDK_MISTRAL_SANDBOX_READINESS_PROBE_TIMEOUT_SECONDS": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_WAIT_READY_TIMEOUT_SECONDS":      true, "AGENTS_SDK_MISTRAL_SANDBOX_ENABLE_MESH": true,
	"AGENTS_SDK_MISTRAL_SANDBOX_PRE_PROVISIONED_SANDBOX_ID": true,
	"AGENTS_SDK_KOYEB_SANDBOX_API_TOKEN":                    true, "NUAGE_KOYEB_SANDBOX_API_TOKEN": true,
	"VIBE_HARNESS_KOYEB_SANDBOX_API_TOKEN": true, "KOYEB_API_TOKEN": true, "KOYEB_API_KEY": true,
	"AGENTS_SDK_EXECUTION_TIMEOUT_SECONDS": true, "AGENTS_SDK_LIFETIME_LIMIT_SECONDS": true,
	"AGENTS_SDK_IDLE_TIMEOUT_SECONDS": true, "AGENTS_SDK_SANDBOX_RELEASE_AFTER_IDLE_SECONDS": true,
	"AGENTS_SDK_LIMIT_GRACE_SECONDS": true, "AGENTS_SDK_UPGRADE_CHECK_INTERVAL_SECONDS": true,
	"AGENTS_SDK_CONTINUE_AS_NEW_HISTORY_BYTES": true, "AGENTS_SDK_CONTINUE_AS_NEW_HISTORY_EVENTS": true,
	"AGENTS_SDK_AGENT_ON_UPGRADE": true, "AGENTS_SDK_CALLBACK_TIMEOUT_SECONDS": true,
	"AGENTS_SDK_SANDBOX_PROVISIONING_TIMEOUT_SECONDS": true, "AGENTS_SDK_SANDBOX_PICKUP_TIMEOUT_SECONDS": true,
	"AGENTS_SDK_STEER_INPUT_ENABLED": true, "AGENTS_SDK_RUNTIME_METRICS_ENABLED": true,
	"AGENTS_SDK_COMPLETION_GATEWAY_API_BASE": true, "AGENTS_SDK_COMPLETION_GATEWAY_API_KEY_ENV_VAR": true,
	"AGENTS_SDK_COMPLETION_MAX_ATTEMPTS": true, "AGENTS_SDK_USE_IDENTITY_HEADERS": true,
	"AGENTS_SDK_ALBE_API_URL": true, "AGENTS_SDK_ALBE_INTERNAL_SERVICE_NAME": true,
	"AGENTS_SDK_STUDIO_TRACING_ENABLED": true, "AGENTS_SDK_LOCAL_TRACING_ENABLED": true,
	"AGENTS_SDK_STUDIO_TRACING_INCLUDE_CONTENT": true, "AGENTS_SDK_STUDIO_TRACING_REDACTION": true,
	"AGENTS_SDK_RETRY_INITIAL_INTERVAL_MS": true, "AGENTS_SDK_RETRY_MAX_INTERVAL_MS": true,
	"AGENTS_SDK_RETRY_EXPONENT": true, "AGENTS_SDK_RETRY_MAX_ELAPSED_TIME_MS": true,
}

// DeprecatedEnvNames are the variables the SDK still reads but warns about.
var DeprecatedEnvNames = map[string]bool{
	"AGENTS_SDK_KOYEB_SANDBOX_API_TOKEN": true, "NUAGE_KOYEB_SANDBOX_API_TOKEN": true,
	"VIBE_HARNESS_KOYEB_SANDBOX_API_TOKEN": true, "KOYEB_API_TOKEN": true, "KOYEB_API_KEY": true,
}

const deprecatedSandboxTokenAdvice = "remove the sandbox API token, and give the cloud_user role to the Mistral " +
	"identity that creates the sandbox: the user of MISTRAL_API_KEY, or the deployment's service account"

// StrictMode reports whether AGENTS_SDK_STRICT_SETTINGS is on; a value that is not a boolean is refused.
func StrictMode(env Env) (bool, error) {
	value := ""
	for _, name := range env.names() {
		if strings.ToUpper(name) != "AGENTS_SDK_STRICT_SETTINGS" {
			continue
		}
		raw := env.get(name)
		value = strings.ToLower(strings.TrimSpace(raw))
		if !isBoolValue(value) {
			return false, &UnusedEnvironmentError{Message: fmt.Sprintf(
				"%s=%s is not a boolean. Use 1, true, yes or on to refuse unread variables, or 0, false, no or off "+
					"to warn about them.", name, pyRepr(raw))}
		}
	}
	return value == "1" || value == "true" || value == "yes" || value == "on", nil
}

func isBoolValue(value string) bool {
	switch value {
	case "", "1", "true", "yes", "on", "0", "false", "no", "off":
		return true
	}
	return false
}

// UnusedEnvMessages returns one line for each AGENTS_SDK_ variable in env that nothing reads.
func UnusedEnvMessages(env Env, known map[string]bool) []string {
	var messages []string
	for _, name := range env.names() {
		upper := strings.ToUpper(name)
		if !strings.HasPrefix(upper, "AGENTS_SDK_") || strings.HasPrefix(upper, "AGENTS_SDK_E2E_") {
			continue
		}
		if known[upper] || readDirectly[upper] {
			continue
		}
		if advice, retired := RetiredEnvNames[upper]; retired {
			messages = append(messages, fmt.Sprintf("%s: %s", name, advice))
			continue
		}
		messages = append(messages, fmt.Sprintf("%s is not an agents SDK setting%s", name, closeMatch(upper, known)))
	}
	return messages
}

// CheckEnvironment warns, through warn, about each AGENTS_SDK_ variable nothing reads, or refuses them in
// strict mode. It returns an *UnusedEnvironmentError in strict mode.
func CheckEnvironment(env Env, warn func(string)) error {
	strict, err := StrictMode(env)
	if err != nil {
		return err
	}
	for _, name := range env.names() {
		if strings.TrimSpace(env.get(name)) == "" || !DeprecatedEnvNames[strings.ToUpper(name)] {
			continue
		}
		warn("The agents SDK still reads these deprecated environment variables:\n- " + name +
			" is deprecated: " + deprecatedSandboxTokenAdvice)
	}
	messages := UnusedEnvMessages(env, KnownEnvNames)
	if len(messages) == 0 {
		return nil
	}
	listed := ""
	for _, message := range messages {
		listed += "\n- " + message
	}
	if strict {
		return &UnusedEnvironmentError{Message: "AGENTS_SDK_STRICT_SETTINGS is on and the environment sets variables " +
			"the agents SDK does not read:" + listed}
	}
	warn("The agents SDK ignores these environment variables:" + listed)
	return nil
}

// closeMatch names the known setting closest to upper, when one is close enough to be a typo of it.
func closeMatch(upper string, known map[string]bool) string {
	best, bestDistance := "", 3
	for name := range known {
		distance := levenshtein(upper, name)
		if distance < bestDistance {
			best, bestDistance = name, distance
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(" (did you mean %s?)", best)
}

func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	current := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		current[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			current[j] = min(prev[j]+1, current[j-1]+1, prev[j-1]+cost)
		}
		prev, current = current, prev
	}
	return prev[len(br)]
}

func parseBool(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
