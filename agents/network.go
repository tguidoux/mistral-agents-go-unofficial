package agents

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Network and the header bindings mirror vibe_agents.session_workflow.agent_settings (Network, EgressPolicy),
// settings_rules (their validation) and vibe_agents.sdk.authoring.sandbox_policy.

// NetworkMode is what a sandbox reaches: "none", "all", or "allow" for the listed hosts.
type NetworkMode string

// The network modes.
const (
	NetworkNone  NetworkMode = "none"
	NetworkAll   NetworkMode = "all"
	NetworkAllow NetworkMode = "allow"
)

// Network is the network a sandbox reaches. Build it with NoNetwork, AllNetwork or AllowNetwork.
type Network struct {
	Mode  NetworkMode `json:"mode"`
	Hosts []string    `json:"hosts"`
}

// NoNetwork is Network.none(): the sandbox has no network.
func NoNetwork() Network { return Network{Mode: NetworkNone} }

// AllNetwork is Network.all(): the sandbox reaches every host.
func AllNetwork() Network { return Network{Mode: NetworkAll} }

// AllowNetwork is Network.allow(hosts=...): the sandbox reaches the hosts, each a host name or IP address with an
// optional :port.
func AllowNetwork(hosts ...string) (Network, error) {
	network := Network{Mode: NetworkAllow, Hosts: hosts}
	return network, network.normalize()
}

// Reaches reports whether the network reaches host.
func (n Network) Reaches(host string) bool {
	if n.Mode == NetworkAll {
		return true
	}
	if n.Mode != NetworkAllow {
		return false
	}
	normalized, err := normalizeHost(host)
	return err == nil && slices.Contains(n.Hosts, normalized)
}

// normalize validates the network and normalizes its hosts in place.
func (n *Network) normalize() error {
	if n.Mode == "" {
		n.Mode = NetworkNone
	}
	if n.Mode != NetworkNone && n.Mode != NetworkAll && n.Mode != NetworkAllow {
		return sdkErrorf("Network mode must be 'none', 'all' or 'allow', not %s", pyfmt.Repr(string(n.Mode)))
	}
	hosts, err := normalizeNetworkHosts(n.Hosts)
	if err != nil {
		return err
	}
	n.Hosts = hosts
	if n.Mode == NetworkAllow && len(n.Hosts) == 0 {
		return NewSdkError("Network.allow needs at least one host; use Network.none() instead")
	}
	if n.Mode != NetworkAllow && len(n.Hosts) > 0 {
		return sdkErrorf("hosts is only valid with Network.allow, not Network.%s()", n.Mode)
	}
	return nil
}

// Validate checks the network as Python's Network model does.
func (n Network) Validate() error { return n.normalize() }

// MarshalJSON writes hosts as a list, never null.
func (n Network) MarshalJSON() ([]byte, error) {
	mode := n.Mode
	if mode == "" {
		mode = NetworkNone
	}
	hosts := n.Hosts
	if hosts == nil {
		hosts = []string{}
	}
	return json.Marshal(struct {
		Mode  NetworkMode `json:"mode"`
		Hosts []string    `json:"hosts"`
	}{mode, hosts})
}

var hostLabel = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

// normalizeHost returns entry as a lowercase host name or IP address with an optional :port.
func normalizeHost(entry string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(entry))
	invalid := sdkErrorf("Invalid host %s: expected a host name or IP address, with an optional :port", pyfmt.Repr(entry))
	if host == "" || strings.ContainsAny(host, "/?#@*\\ ") || strings.HasSuffix(host, ":") {
		return "", invalid
	}
	parsed, err := url.Parse("//" + host)
	if err != nil || parsed.Host != host {
		return "", invalid
	}
	hostname := parsed.Hostname()
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number <= 0 || number > 65535 {
			return "", invalid
		}
	}
	if hostname == "" {
		return "", invalid
	}
	if _, err := netip.ParseAddr(hostname); err == nil {
		return host, nil
	}
	if strings.HasPrefix(host, "[") {
		return "", invalid
	}
	if len(hostname) > 253 {
		return "", invalid
	}
	for _, label := range strings.Split(hostname, ".") {
		if !hostLabel.MatchString(label) || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", invalid
		}
	}
	return host, nil
}

func normalizeNetworkHosts(hosts []string) ([]string, error) {
	normalized := make([]string, 0, len(hosts))
	for _, host := range hosts {
		value, err := normalizeHost(host)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(normalized, value) {
			normalized = append(normalized, value)
		}
	}
	return normalized, nil
}

// EgressMode is "block_all", "allow_all" or "custom".
type EgressMode string

// The egress modes.
const (
	EgressBlockAll EgressMode = "block_all"
	EgressAllowAll EgressMode = "allow_all"
	EgressCustom   EgressMode = "custom"
)

// EgressPolicy is the outbound connections a MistralSandbox opens on top of NoNetwork.
type EgressPolicy struct {
	Mode       EgressMode `json:"mode"`
	AllowCIDRs []string   `json:"allow_cidrs"`
}

// EgressBlockAllPolicy blocks every outbound connection.
func EgressBlockAllPolicy() EgressPolicy { return EgressPolicy{Mode: EgressBlockAll} }

// EgressAllowAllPolicy allows every outbound connection.
func EgressAllowAllPolicy() EgressPolicy { return EgressPolicy{Mode: EgressAllowAll} }

// EgressCustomPolicy allows the listed IP addresses or CIDRs.
func EgressCustomPolicy(allowCIDRs ...string) (EgressPolicy, error) {
	policy := EgressPolicy{Mode: EgressCustom, AllowCIDRs: allowCIDRs}
	return policy, policy.normalize()
}

func (e *EgressPolicy) normalize() error {
	if e.Mode == "" {
		e.Mode = EgressBlockAll
	}
	if e.Mode != EgressBlockAll && e.Mode != EgressAllowAll && e.Mode != EgressCustom {
		return sdkErrorf("EgressPolicy mode must be 'block_all', 'allow_all' or 'custom', not %s", pyfmt.Repr(string(e.Mode)))
	}
	stripped := make([]string, len(e.AllowCIDRs))
	for i, entry := range e.AllowCIDRs {
		entry = strings.TrimSpace(entry)
		if strings.Contains(entry, "%") {
			return sdkErrorf("Invalid allow_cidrs entry %s: zone-ID addresses are not allowed", pyfmt.Repr(entry))
		}
		if _, err := parseNetwork(entry); err != nil {
			return sdkErrorf("Invalid allow_cidrs entry %s: expected an IP address or CIDR", pyfmt.Repr(entry))
		}
		stripped[i] = entry
	}
	e.AllowCIDRs = stripped
	if e.Mode == EgressCustom && len(e.AllowCIDRs) == 0 {
		return NewSdkError("EgressPolicy.custom needs at least one CIDR; use Network.none() instead")
	}
	if e.Mode != EgressCustom && len(e.AllowCIDRs) > 0 {
		return sdkErrorf("allow_cidrs is only valid with mode 'custom', not %s", pyfmt.Repr(string(e.Mode)))
	}
	return nil
}

// Validate checks the policy as Python's EgressPolicy model does.
func (e EgressPolicy) Validate() error { return e.normalize() }

// MarshalJSON writes allow_cidrs as a list, never null.
func (e EgressPolicy) MarshalJSON() ([]byte, error) {
	mode := e.Mode
	if mode == "" {
		mode = EgressBlockAll
	}
	cidrs := e.AllowCIDRs
	if cidrs == nil {
		cidrs = []string{}
	}
	return json.Marshal(struct {
		Mode       EgressMode `json:"mode"`
		AllowCIDRs []string   `json:"allow_cidrs"`
	}{mode, cidrs})
}

// parseNetwork parses an IP address or a CIDR, as Python's ipaddress.ip_network(strict=False).
func parseNetwork(entry string) (netip.Prefix, error) {
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return netip.Prefix{}, err
		}
		return prefix.Masked(), nil
	}
	addr, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func checkMistralSandboxNetwork(mode NetworkMode, egress *EgressPolicy) error {
	if mode != NetworkNone && mode != NetworkAll {
		return sdkErrorf("MistralSandbox does not support Network.%s(); pass network=Network.none() or "+
			"network=Network.all()", mode)
	}
	if egress == nil {
		return nil
	}
	if egress.Mode != EgressCustom {
		return NewSdkError("MistralSandbox(egress=...) takes only EgressPolicy.custom(allow_cidrs=...); " +
			"pass network=Network.none() or network=Network.all() instead")
	}
	if mode != NetworkNone {
		return sdkErrorf("MistralSandbox(egress=EgressPolicy.custom(...)) opens the listed addresses on top of "+
			"Network.none(); it cannot be combined with Network.%s()", mode)
	}
	for _, cidr := range egress.AllowCIDRs {
		if prefix, err := parseNetwork(cidr); err == nil && prefix.Bits() == 0 {
			return NewSdkError("MistralSandbox(egress=EgressPolicy.custom(...)) cannot open every address; " +
				"pass network=Network.all() instead")
		}
	}
	return nil
}

var headerName = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")

var forbiddenHeaders = []string{"connection", "content-length", "host", "keep-alive", "proxy-authenticate",
	"proxy-authorization", "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade"}

func checkSecretHeader(header string) error {
	if !headerName.MatchString(header) {
		return sdkErrorf("Invalid header name %s", pyfmt.Repr(header))
	}
	if slices.Contains(forbiddenHeaders, strings.ToLower(header)) {
		return sdkErrorf("Header %s frames the request or is hop-by-hop; it cannot carry a secret", pyfmt.Repr(header))
	}
	return nil
}

func checkHeaderAffix(affix string) error {
	for _, r := range affix {
		if r < 32 || r == 127 {
			return NewSdkError("prefix and suffix must not contain control characters")
		}
	}
	return nil
}

const maxPathPrefixLength = 1024

func checkPathPrefix(pathPrefix string) error {
	if len([]rune(pathPrefix)) > maxPathPrefixLength {
		return sdkErrorf("Invalid path_prefix: it must be at most %d characters", maxPathPrefixLength)
	}
	if !strings.HasPrefix(pathPrefix, "/") || strings.ContainsAny(pathPrefix, "?#") {
		return sdkErrorf("Invalid path_prefix %s: it must start with / and have no query", pyfmt.Repr(pathPrefix))
	}
	if hasDotSegments(pathPrefix) {
		return sdkErrorf("Invalid path_prefix %s: it must not contain . or .. segments", pyfmt.Repr(pathPrefix))
	}
	return nil
}

func hasDotSegments(path string) bool {
	seen := map[string]bool{}
	for !seen[path] {
		for _, segment := range strings.Split(path, "/") {
			if segment == "." || segment == ".." {
				return true
			}
		}
		seen[path] = true
		unquoted, err := url.PathUnescape(path)
		if err != nil {
			return false
		}
		path = unquoted
	}
	return false
}

// SandboxHeaderBinding is a header a sandbox's proxy adds to its outbound requests: HeaderBinding, GitHubBinding,
// MistralApiBinding or WorkspaceHeaderBindings.
type SandboxHeaderBinding interface {
	// BindingKind is the binding's wire "kind".
	BindingKind() string
	validate() error
	// blockedBy is what the binding needs that network blocks, or "".
	blockedBy(network Network) string
}

// HeaderBinding sets header on the requests to host under PathPrefix to Prefix + the secret + Suffix. The secret
// is named, never given: declare it in the agent's secrets.
type HeaderBinding struct {
	Host       string `json:"host"`
	Header     string `json:"header"`
	SecretName string `json:"secret_name"`
	// PathPrefix defaults to "/".
	PathPrefix string `json:"path_prefix"`
	Prefix     string `json:"prefix"`
	Suffix     string `json:"suffix"`
}

// GitHubBinding gives the sandbox the session user's GitHub access to Repos, or "all" with AllRepos.
type GitHubBinding struct {
	// Repos are the repositories, as "owner/name"; empty with AllRepos.
	Repos []string `json:"-"`
	// AllRepos grants every repository the user reaches.
	AllRepos bool `json:"-"`
	// TTLSeconds is how long a token lives; zero is 3600.
	TTLSeconds int `json:"ttl_seconds"`
	// Host is always "github.com"; empty is "github.com".
	Host string `json:"host"`
}

// MistralApiBinding gives the sandbox the session user's Mistral API access.
type MistralApiBinding struct {
	// RunAs is always "auto", the session user; empty is "auto".
	RunAs string `json:"run_as"`
	// TTLSeconds is how long a token lives; zero is 3600.
	TTLSeconds int `json:"ttl_seconds"`
}

// WorkspaceHeaderBindings applies the workspace's Sandbox Proxy rules to outbound connections.
type WorkspaceHeaderBindings struct{}

// sandboxProxyRenewalMarginSeconds is the shortest TTL a proxy token may have: the margin it is renewed before.
const sandboxProxyRenewalMarginSeconds = 5 * 60

func (HeaderBinding) BindingKind() string           { return "header_binding" }
func (GitHubBinding) BindingKind() string           { return "github" }
func (MistralApiBinding) BindingKind() string       { return "mistral_api" }
func (WorkspaceHeaderBindings) BindingKind() string { return "workspace_header_bindings" }

func (b *HeaderBinding) normalize() error {
	host, err := normalizeHost(b.Host)
	if err != nil {
		return err
	}
	b.Host = host
	if err := checkSecretHeader(b.Header); err != nil {
		return err
	}
	if err := validateSecretName(b.SecretName); err != nil {
		return err
	}
	if b.PathPrefix == "" {
		b.PathPrefix = "/"
	}
	if err := checkPathPrefix(b.PathPrefix); err != nil {
		return err
	}
	if err := checkHeaderAffix(b.Prefix); err != nil {
		return err
	}
	return checkHeaderAffix(b.Suffix)
}

func (b HeaderBinding) validate() error { return b.normalize() }

func (b GitHubBinding) validate() error {
	if !b.AllRepos && len(b.Repos) == 0 {
		return NewSdkError(`repos needs at least one repository; pass repos="all" for every repository`)
	}
	if b.AllRepos && len(b.Repos) > 0 {
		return NewSdkError(`repos takes a sequence of repositories or "all", not both`)
	}
	if host := strings.TrimSpace(b.Host); host != "" && host != "github.com" {
		return sdkErrorf("GitHubBinding supports only github.com, not %s", pyfmt.Repr(b.Host))
	}
	if b.TTLSeconds != 0 && b.TTLSeconds <= sandboxProxyRenewalMarginSeconds {
		return sdkErrorf("GitHubBinding ttl_seconds: Input should be greater than %d", sandboxProxyRenewalMarginSeconds)
	}
	return nil
}

func (b MistralApiBinding) validate() error {
	if b.RunAs == "deployment" {
		return NewSdkError(`MistralApiBinding(run_as="deployment") is not supported: Sandbox Proxy gives a ` +
			`service account no Mistral API access yet. Use run_as="auto", the session user.`)
	}
	if b.RunAs != "" && b.RunAs != "auto" {
		return sdkErrorf("MistralApiBinding run_as must be 'auto', not %s", pyfmt.Repr(b.RunAs))
	}
	if b.TTLSeconds != 0 && b.TTLSeconds <= sandboxProxyRenewalMarginSeconds {
		return sdkErrorf("MistralApiBinding ttl_seconds: Input should be greater than %d", sandboxProxyRenewalMarginSeconds)
	}
	return nil
}

func (WorkspaceHeaderBindings) validate() error { return nil }

var githubHosts = []string{"github.com", "api.github.com"}

func (b HeaderBinding) blockedBy(network Network) string {
	if network.Reaches(b.Host) {
		return ""
	}
	return "needs network access to " + b.Host
}

func (GitHubBinding) blockedBy(network Network) string {
	var blocked []string
	for _, host := range githubHosts {
		if !network.Reaches(host) {
			blocked = append(blocked, host)
		}
	}
	if len(blocked) == 0 {
		return ""
	}
	return "needs network access to " + strings.Join(blocked, ", ")
}

func (MistralApiBinding) blockedBy(network Network) string {
	if network.Mode != NetworkNone {
		return ""
	}
	return "needs network access to the Mistral API"
}

func (WorkspaceHeaderBindings) blockedBy(network Network) string {
	if network.Mode != NetworkNone {
		return ""
	}
	return "applies rules to outbound connections"
}

// MarshalJSON writes the binding with its "kind".
func (b HeaderBinding) MarshalJSON() ([]byte, error) {
	type plain HeaderBinding
	if b.PathPrefix == "" {
		b.PathPrefix = "/"
	}
	return marshalTagged("kind", b.BindingKind(), plain(b))
}

// MarshalJSON writes the binding with its "kind", repos as a list or "all".
func (b GitHubBinding) MarshalJSON() ([]byte, error) {
	var repos any = b.Repos
	if b.AllRepos {
		repos = "all"
	}
	ttl := b.TTLSeconds
	if ttl == 0 {
		ttl = 3600
	}
	return marshalTagged("kind", b.BindingKind(), struct {
		Repos      any    `json:"repos"`
		TTLSeconds int    `json:"ttl_seconds"`
		Host       string `json:"host"`
	}{repos, ttl, "github.com"})
}

// MarshalJSON writes the binding with its "kind".
func (b MistralApiBinding) MarshalJSON() ([]byte, error) {
	ttl := b.TTLSeconds
	if ttl == 0 {
		ttl = 3600
	}
	return marshalTagged("kind", b.BindingKind(), struct {
		RunAs      string `json:"run_as"`
		TTLSeconds int    `json:"ttl_seconds"`
	}{"auto", ttl})
}

// MarshalJSON writes the binding with its "kind".
func (b WorkspaceHeaderBindings) MarshalJSON() ([]byte, error) {
	return marshalTagged("kind", b.BindingKind(), struct{}{})
}

// UnmarshalJSON reads repos as a list or "all".
func (b *GitHubBinding) UnmarshalJSON(data []byte) error {
	var decoded struct {
		Repos      json.RawMessage `json:"repos"`
		TTLSeconds int             `json:"ttl_seconds"`
		Host       string          `json:"host"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*b = GitHubBinding{TTLSeconds: decoded.TTLSeconds, Host: decoded.Host}
	var all string
	if err := json.Unmarshal(decoded.Repos, &all); err == nil {
		if all != "all" {
			return fmt.Errorf(`repos takes a sequence of repositories or "all": write repos=(%s,)`, pyfmt.Repr(all))
		}
		b.AllRepos = true
		return nil
	}
	return json.Unmarshal(decoded.Repos, &b.Repos)
}

// SecretOrigin is where a secret comes from. MistralSecret is the only origin.
type SecretOrigin = MistralSecret

// MistralSecret is a secret of the Mistral Secret Manager. Build it with WorkspaceSecret, or leave Ref nil and bind
// it at deploy time with `agents deploy --secret-binding NAME=secret:workspace:...`.
type MistralSecret struct {
	// Ref is the secret's reference, such as "secret:workspace:NAME", or nil.
	Ref *string `json:"ref"`
	// WorkerEnv also sets the secret as an environment variable where the agent's Go tools run.
	WorkerEnv bool `json:"worker_env"`
}

// WorkspaceSecret is MistralSecret.workspace(name): the workspace secret name of the Secret Manager.
func WorkspaceSecret(name string, workerEnv bool) (MistralSecret, error) {
	ref := workspaceSecretPrefix + name
	secret := MistralSecret{Ref: &ref, WorkerEnv: workerEnv}
	return secret, secret.Validate()
}

const workspaceSecretPrefix = "secret:workspace:"

var secretReference = regexp.MustCompile(`^secret:workspace:[a-zA-Z0-9_][a-zA-Z0-9_-]*$`)

const secretReferenceError = "must point at a secret reference, written as 'secret:workspace:<NAME>', not at a " +
	"secret value. <NAME> starts with a letter, digit, or '_' and continues with letters, digits, '_', or '-'; " +
	"dots and '@version' suffixes are not supported. If you passed the secret's name on its own, prefix it with " +
	"'secret:workspace:'."

// Validate refuses a reference that is not a workspace secret's, without printing it: it may be a secret pasted
// by mistake.
func (s MistralSecret) Validate() error {
	if s.Ref != nil && !secretReference.MatchString(*s.Ref) {
		return NewSdkError("MistralSecret ref " + secretReferenceError)
	}
	return nil
}

// MarshalJSON writes the secret with its "kind".
func (s MistralSecret) MarshalJSON() ([]byte, error) {
	type plain MistralSecret
	return marshalTagged("kind", "mistral", plain(s))
}

func (s MistralSecret) workspaceName() (string, bool) {
	if s.Ref == nil || !strings.HasPrefix(*s.Ref, workspaceSecretPrefix) {
		return "", false
	}
	return strings.TrimPrefix(*s.Ref, workspaceSecretPrefix), true
}

const envVarNameMaxLength = 256

var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var reservedEnvVarNames = []string{"DEPLOYMENT_LOCATION_K8S_CLUSTER", "DEPLOYMENT_LOCATION_LOCATION_TYPE",
	"DEPLOYMENT_NAME", "ENTRYPOINT", "MISTRAL_API_KEY", "MISTRAL_API_URL", "MISTRAL_SA_TOKEN_PATH",
	"MISTRAL_SERVER_URL", "SERVER_URL", "TEMPORAL_DEPLOYMENT_NAME", "TEMPORAL_TASK_QUEUE", "TEMPORAL_WORKER_BUILD_ID"}

// validateSecretName refuses a name that cannot name a secret: an environment variable name the platform does not
// reserve.
func validateSecretName(name string) error {
	problem := ""
	switch {
	case len(name) > envVarNameMaxLength:
		problem = fmt.Sprintf("must be at most %d characters", envVarNameMaxLength)
	case !envVarName.MatchString(name):
		problem = "must be a letter or '_' followed by letters, digits, or '_'"
	case slices.Contains(reservedEnvVarNames, name):
		problem = "is reserved by the platform: " + strings.Join(reservedEnvVarNames, ", ")
	}
	if problem != "" {
		return sdkErrorf("Secret name %s %s", pyfmt.Repr(name), problem)
	}
	return nil
}
