package sandbox

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The files a Sandbox Proxy integration leaves its environment in (Python proxy_env_file.py).
const (
	// ProxyRuntimeDir is where Sandbox Proxy leaves its CA bundle and environment files.
	ProxyRuntimeDir = "/tmp/sandbox-proxy"
	// WorkspaceProxyEnvFile holds the environment of secret injection.
	WorkspaceProxyEnvFile = ProxyRuntimeDir + "/secret-injection.env"
	// MistralApiProxyEnvFile holds the environment of the Mistral API proxy.
	MistralApiProxyEnvFile = ProxyRuntimeDir + "/mistral-api.env"
	// ProxyCABundleFile is the CA bundle commands trust for the proxy.
	ProxyCABundleFile = ProxyRuntimeDir + "/sandbox-proxy-ca-bundle.crt"
)

// WriteEnvFileCommand is a shell command that writes the named variables of its own environment to path (Python
// write_env_file_command). The values reach the sandbox only through the environment of the command.
func WriteEnvFileCommand(path string, names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, fmt.Sprintf("%q", name))
	}
	list := "(" + strings.Join(quoted, ", ") + ")"
	if len(names) == 1 {
		list = "(" + quoted[0] + ",)"
	}
	return fmt.Sprintf(`set -eu
_proxy_env_file=%s
_proxy_env_tmp="$_proxy_env_file.$$"
mkdir -p "$(dirname "$_proxy_env_file")"
SANDBOX_PROXY_ENV_FILE="$_proxy_env_tmp" python3 - <<'__SANDBOX_PROXY_ENV__'
import os
import pathlib
import shlex

path = pathlib.Path(os.environ["SANDBOX_PROXY_ENV_FILE"])
names = %s
os.umask(0o077)
path.write_text("".join(f"export {name}={shlex.quote(os.environ[name])}\n" for name in names), encoding="utf-8")
path.chmod(0o600)
__SANDBOX_PROXY_ENV__
mv -f "$_proxy_env_tmp" "$_proxy_env_file"
`, ShellQuote(path), list)
}

// ProxyIntegration is one integration Sandbox Proxy serves in a sandbox (Python SandboxProxyIntegration). Its
// Type is one of the ProxyIntegrationType* constants.
type ProxyIntegration struct {
	Type string `json:"type"`
	// GitHub: the repositories the proxy serves; AllAccessibleRepos opens every one the user may read.
	RepoWhitelist      []string `json:"repo_whitelist,omitempty"`
	AllAccessibleRepos bool     `json:"all_accessible_repos,omitempty"`
	TTLSeconds         int      `json:"ttl_seconds,omitempty"`
	Host               string   `json:"host,omitempty"`
	// SecretInjection: the rules; none means the workspace's rules apply.
	Rules []SecretInjectionRule `json:"rules,omitempty"`
	// GitProvider: the provider a Session's creator bound.
	Access map[string]any `json:"access,omitempty"`
}

// The integration types.
const (
	ProxyIntegrationGitHub          = "github"
	ProxyIntegrationMistralAPI      = "mistral-api"
	ProxyIntegrationSecretInjection = "secret-injection"
	ProxyIntegrationGitProvider     = "git_provider"
)

// SecretInjectionRule injects a workspace secret as a header on the requests to a host (Python SecretInjectionRule).
type SecretInjectionRule struct {
	Host       string             `json:"host"`
	PathPrefix string             `json:"path_prefix"`
	SecretRef  WorkspaceSecretRef `json:"secret_ref"`
	Header     string             `json:"header"`
	Prefix     string             `json:"prefix"`
	Suffix     string             `json:"suffix"`
}

// WorkspaceSecretRef names a workspace secret.
type WorkspaceSecretRef struct {
	Scope string `json:"scope"`
	Name  string `json:"name"`
}

// ProxyRenewalMarginSeconds is how long before its expiry a proxy credential is renewed (Python
// SANDBOX_PROXY_RENEWAL_MARGIN_SECONDS).
const ProxyRenewalMarginSeconds = 5 * 60

// DefaultProxyTTLSeconds is the lifetime of a proxy credential.
const DefaultProxyTTLSeconds = 3600

// BootstrapRequest is the route and body of one integration's bootstrap.
type BootstrapRequest struct {
	Path string
	Body map[string]any
}

// BootstrapRequestOf returns the bootstrap route and body of integration (Python _bootstrap_request).
func BootstrapRequestOf(integration ProxyIntegration) (BootstrapRequest, error) {
	switch integration.Type {
	case ProxyIntegrationGitHub:
		return BootstrapRequest{Path: "/bootstrap/github", Body: map[string]any{
			"scope":       map[string]any{"repo_whitelist": orEmpty(integration.RepoWhitelist), "all_accessible_repos": integration.AllAccessibleRepos},
			"ttl_seconds": ttlOf(integration.TTLSeconds),
		}}, nil
	case ProxyIntegrationMistralAPI:
		return BootstrapRequest{Path: "/bootstrap/mistral-api", Body: map[string]any{"scope": map[string]any{},
			"ttl_seconds": ttlOf(integration.TTLSeconds)}}, nil
	case ProxyIntegrationSecretInjection:
		if len(integration.Rules) == 0 {
			return BootstrapRequest{Path: "/bootstrap/secret-injection"}, nil
		}
		rules := make([]map[string]any, 0, len(integration.Rules))
		for _, rule := range integration.Rules {
			rules = append(rules, map[string]any{"host": rule.Host, "path_prefix": rule.PathPrefix,
				"secret_ref": map[string]any{"scope": rule.SecretRef.Scope, "name": rule.SecretRef.Name},
				"header":     rule.Header, "prefix": rule.Prefix, "suffix": rule.Suffix})
		}
		return BootstrapRequest{Path: "/bootstrap/secret-injection", Body: map[string]any{
			"scope": map[string]any{"rules": rules}}}, nil
	case ProxyIntegrationGitProvider:
		provider, _ := integration.Access["provider"].(string)
		if provider == "" {
			return BootstrapRequest{}, fmt.Errorf("git_provider integration names no provider")
		}
		scope := map[string]any{"host": integration.Access["host"]}
		if name, ok := integration.Access["connector_name"].(string); ok && name != "" {
			scope["connector_name"] = name
		}
		if resources, ok := integration.Access["resources"].(string); ok && resources == "all" {
			scope["resources"] = "all"
		} else if resources, ok := integration.Access["resources"].([]any); ok {
			list := make([]map[string]any, 0, len(resources))
			for _, resource := range resources {
				if entry, ok := resource.(map[string]any); ok {
					list = append(list, map[string]any{"path": entry["path"], "resource_id": entry["resource_id"]})
				}
			}
			scope["resources"] = list
		}
		return BootstrapRequest{Path: "/bootstrap/" + provider, Body: map[string]any{"scope": scope,
			"ttl_seconds": ttlOf(integration.TTLSeconds)}}, nil
	}
	return BootstrapRequest{}, fmt.Errorf("unsupported Sandbox Proxy integration: %q", integration.Type)
}

func ttlOf(ttl int) int {
	if ttl <= 0 {
		return DefaultProxyTTLSeconds
	}
	return ttl
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// WithProxyEnvironment returns command after it sources the environment each integration left in the sandbox
// (Python with_proxy_environment).
func WithProxyEnvironment(integrations []ProxyIntegration, command string) string {
	var b strings.Builder
	for _, integration := range integrations {
		var envFile string
		switch integration.Type {
		case ProxyIntegrationSecretInjection:
			envFile = WorkspaceProxyEnvFile
		case ProxyIntegrationMistralAPI:
			envFile = MistralApiProxyEnvFile
		default:
			continue
		}
		fmt.Fprintf(&b, ". %s || exit $?\n", ShellQuote(envFile))
	}
	b.WriteString(command)
	return b.String()
}

// BootstrapResult is what the bootstrap service answered (Python SandboxBootstrapResult).
type BootstrapResult struct {
	SetupEnv       map[string]string `json:"setup_env"`
	SetupCommand   string            `json:"setup_command"`
	RenewalCommand string            `json:"renewal_command"`
	RuntimeEnv     map[string]string `json:"runtime_env"`
	ExpiresAt      int               `json:"expires_at"`
}

// BootstrapOperation names a setup or a renewal.
const (
	BootstrapSetup   = "setup"
	BootstrapRenewal = "renewal"
)

// BootstrapCommand is the command that sets up or renews integration in the sandbox, and the environment it runs
// with (Python bootstrap_command).
func BootstrapCommand(integration ProxyIntegration, bootstrap BootstrapResult, operation string) (string, map[string]string) {
	command := bootstrap.SetupCommand
	if operation == BootstrapRenewal {
		command = bootstrap.RenewalCommand
		if integration.Type == ProxyIntegrationSecretInjection {
			// A renewal can follow a setup that ran without secret injection and installed no proxy CA.
			bundle := ShellQuote(ProxyCABundleFile)
			command = fmt.Sprintf("if [ -s %s ]; then\n%s\nelse\n%s\nfi", bundle, command, bootstrap.SetupCommand)
		}
	}
	env := make(map[string]string, len(bootstrap.SetupEnv)+len(bootstrap.RuntimeEnv))
	for key, value := range bootstrap.SetupEnv {
		env[key] = value
	}
	if integration.Type == ProxyIntegrationMistralAPI {
		names := make([]string, 0, len(bootstrap.RuntimeEnv))
		for name := range bootstrap.RuntimeEnv {
			names = append(names, name)
		}
		sort.Strings(names)
		writeEnv := WriteEnvFileCommand(MistralApiProxyEnvFile, names)
		command = fmt.Sprintf("set -eu\n%s\n%s", command, writeEnv)
		for key, value := range bootstrap.RuntimeEnv {
			env[key] = value
		}
	}
	return command, env
}

// ProxyLifecycle coordinates the proxy credentials of one sandbox (Python SandboxProxyLifecycle).
type ProxyLifecycle struct {
	effects []proxyEffect
	// Now returns the epoch seconds; nil uses time.Now.
	Now func() int
	// IsRefusal reports whether an error is a refusal for good.
	IsRefusal func(error) bool

	setupComplete bool
	expirations   []*int
}

type proxyEffect struct {
	setup func(ctx context.Context) (int, error)
	renew func(ctx context.Context) (int, error)
}

// ProxyLifecycleError is a failed proxy lifecycle stage.
type ProxyLifecycleError struct {
	Stage   string
	Message string
	// Retryable is false for a refusal.
	Retryable bool
}

func (e *ProxyLifecycleError) Error() string { return e.Message }

// NewProxyLifecycle returns the lifecycle of effects; at least one is required.
func NewProxyLifecycle(effects []ProxyEffect, now func() int, isRefusal func(error) bool) (*ProxyLifecycle, error) {
	if len(effects) == 0 {
		return nil, fmt.Errorf("Sandbox Proxy lifecycle requires at least one integration")
	}
	l := &ProxyLifecycle{Now: now, IsRefusal: isRefusal, expirations: make([]*int, len(effects))}
	for _, effect := range effects {
		l.effects = append(l.effects, proxyEffect{setup: effect.Setup, renew: effect.Renew})
	}
	return l, nil
}

// ProxyEffect is what one integration does to set up and renew its credentials.
type ProxyEffect struct {
	Setup func(ctx context.Context) (int, error)
	Renew func(ctx context.Context) (int, error)
}

// AttachExistingSandbox marks the sandbox as already set up.
func (l *ProxyLifecycle) AttachExistingSandbox() {
	for n := range l.expirations {
		l.expirations[n] = nil
	}
	l.setupComplete = true
}

// InitializeNewSandbox sets every integration up.
func (l *ProxyLifecycle) InitializeNewSandbox(ctx context.Context) error {
	if l.setupComplete {
		return nil
	}
	for index, effect := range l.effects {
		expiresAt, err := effect.setup(ctx)
		if err != nil {
			l.reset()
			if l.IsRefusal != nil && l.IsRefusal(err) {
				return &ProxyLifecycleError{Stage: "initial_setup", Message: "Sandbox Proxy initial setup failed",
					Retryable: false}
			}
			return &ProxyLifecycleError{Stage: "initial_setup", Message: "Sandbox Proxy initial setup failed",
				Retryable: true}
		}
		l.expirations[index] = &expiresAt
	}
	l.setupComplete = true
	return nil
}

// BeforeExecute renews the credentials that expire soon.
func (l *ProxyLifecycle) BeforeExecute(ctx context.Context) error {
	if !l.setupComplete {
		return &ProxyLifecycleError{Stage: "initial_setup", Message: "Sandbox Proxy initial setup failed"}
	}
	for index, effect := range l.effects {
		if !l.needsRenewal(l.expirations[index]) {
			continue
		}
		expiresAt, err := effect.renew(ctx)
		if err != nil {
			refused := l.IsRefusal != nil && l.IsRefusal(err)
			message := "Sandbox Proxy credential renewal failed"
			if refused {
				message = "Sandbox Proxy refused the credentials"
			}
			return &ProxyLifecycleError{Stage: "renewal", Message: message, Retryable: !refused}
		}
		l.expirations[index] = &expiresAt
	}
	return nil
}

func (l *ProxyLifecycle) reset() {
	l.setupComplete = false
	for n := range l.expirations {
		l.expirations[n] = nil
	}
}

func (l *ProxyLifecycle) needsRenewal(expiresAt *int) bool {
	if expiresAt == nil {
		return true
	}
	now := time.Now().Unix()
	if l.Now != nil {
		now = int64(l.Now())
	}
	return *expiresAt-int(now) <= ProxyRenewalMarginSeconds
}
