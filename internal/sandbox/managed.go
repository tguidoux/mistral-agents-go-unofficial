package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// What the managed sandbox drivers share: Koyeb (Mistral) and the experimental Blokhus (Python managed.py).

// The managed sandbox constants (Python managed.py).
const (
	// ProxySetupTimeoutSeconds bounds a proxy setup or renewal command.
	ProxySetupTimeoutSeconds = 60
	// RootSessionHashLength is the length of the root session hash a sandbox name carries.
	RootSessionHashLength = 16
	// MinSandboxTTLSeconds is the shortest lifetime Mistral Cloud accepts.
	MinSandboxTTLSeconds = 60
	// FileNotFoundExitCode is the exit code of the read_file program for a missing file.
	FileNotFoundExitCode = 44
	// DeleteAttemptTimeoutSeconds bounds one delete attempt.
	DeleteAttemptTimeoutSeconds = 60
	// DeleteMaxAttempts is how many times a delete is tried.
	DeleteMaxAttempts = 10
)

// ReadFileProgram reads a file through the sandbox's own python3, masking proxy tokens before it is encoded
// (Python READ_FILE_PROGRAM).
const ReadFileProgram = `
import base64, pathlib, re, sys
path = pathlib.Path(sys.argv[1])
limit = int(sys.argv[2])
try:
    data = path.read_bytes()
except FileNotFoundError:
    sys.exit(44)
assert len(data) <= limit, 'file exceeds max_bytes'
data = re.sub(b'eyJleHAiO[\\w-]+\\.[\\w-]{43}', b'********', data)
print(base64.b64encode(data).decode('ascii'))
`

// ManagedFilesRoot is the folder a managed sandbox writes the files of namespace to (Python managed_files_root).
func ManagedFilesRoot(namespace string) string {
	normalized, err := NormalizedRoot(namespace)
	if err != nil {
		normalized = namespace
	}
	if PreviousFilesFolder(normalized) == normalized {
		return normalized
	}
	name := strings.TrimSuffix(strings.ReplaceAll(strings.Trim(normalized, "/"), "/", "-"), "-")
	digest := sha256.Sum256([]byte(normalized))
	return fmt.Sprintf("%s/%s-%s", FilesRoot, name, hex.EncodeToString(digest[:])[:8])
}

// SandboxTTLSeconds is the lifetime of a sandbox requested at requestedAt (Python sandbox_ttl_seconds).
func SandboxTTLSeconds(fixedTTL int, deleteAtUnixSeconds *float64, requestedAt float64) int {
	if deleteAtUnixSeconds == nil {
		return fixedTTL
	}
	return max(MinSandboxTTLSeconds, int(math.Ceil(*deleteAtUnixSeconds-requestedAt)))
}

// RootSessionDigest is the hash of the root session ID that a sandbox name carries.
func RootSessionDigest(rootSessionID string) string {
	sum := sha256.Sum256([]byte(rootSessionID))
	return hex.EncodeToString(sum[:])
}

// SandboxName is the name of a sandbox, carrying the hash of its root session (Python sandbox_name).
func SandboxName(prefix string, identity ProvisioningIdentity, rootSessionID string, maxLength int) string {
	rootHash := RootSessionDigest(rootSessionID)[:RootSessionHashLength]
	suffix := fmt.Sprintf("%s-g%d-a%d", rootHash, identity.Generation, identity.Attempt)
	prefixBudget := maxLength - len(suffix) - 1
	if prefixBudget < 1 {
		prefixBudget = 1
	}
	return strings.TrimRight(prefix[:min(len(prefix), prefixBudget)], "-") + "-" + suffix
}

var sandboxNamePattern = regexp.MustCompile(`^(.*)-([0-9a-f]{16})-g(\d+)-a(\d+)$`)

// IsNamedForRootSession reports whether SandboxName named the sandbox in the session rootSessionID.
func IsNamedForRootSession(name, rootSessionID string) bool {
	match := sandboxNamePattern.FindStringSubmatch(name)
	if match == nil {
		return false
	}
	return match[2] == RootSessionDigest(rootSessionID)[:RootSessionHashLength]
}

// ReadFileThroughExec reads a file through the driver's own Execute, so it gets the driver's retries and command
// preparation (Python read_file).
func ReadFileThroughExec(ctx context.Context, runtime Runtime, request ReadFileRequest, workspace string,
	timeoutSeconds int, provider string) (ReadFileResult, error) {
	command := ShellJoin("python3", "-I", "-c", ReadFileProgram, request.Path, fmt.Sprint(request.MaxBytes))
	result, err := runtime.Execute(ctx, ExecuteRequest{Command: command, OperationName: "read_file", Cwd: workspace,
		TimeoutSeconds: timeoutSeconds})
	if err != nil {
		return ReadFileResult{}, err
	}
	if result.ExitCode == FileNotFoundExitCode {
		return ReadFileResult{}, fmt.Errorf("%s: %w", request.Path, ErrFileNotFound)
	}
	if result.ExitCode != 0 {
		return ReadFileResult{}, fmt.Errorf("%s read_file failed: %s", provider, orString(result.Stderr, result.Stdout))
	}
	content, err := base64.StdEncoding.DecodeString(strings.TrimSpace(result.Stdout))
	if err != nil {
		return ReadFileResult{}, fmt.Errorf("%s read_file returned malformed base64: %w", provider, err)
	}
	return ReadFileResult{Content: content, SizeBytes: len(content)}, nil
}

func orString(first, second string) string {
	if first != "" {
		return first
	}
	return second
}

// ManagedFilesRoots returns the folder a managed sandbox writes namespace to, then the one it wrote it to before
// its files root moved (Python managed_files_roots).
func ManagedFilesRoots(namespace string) (string, string) {
	root := ManagedFilesRoot(namespace)
	return root, previousFilesPath(root)
}

func previousFilesPath(p string) string {
	if !strings.HasPrefix(p, FilesRoot+"/") {
		return p
	}
	return previousFilesRoot + strings.TrimPrefix(p, FilesRoot)
}

// RestoredFromStateKey names the checkpoint a sandbox was created from (Python RESTORED_FROM_STATE_KEY).
const RestoredFromStateKey = "restored_from"

// RestoredFrom is the checkpoint a sandbox was created from, or "".
func RestoredFrom(state map[string]json.RawMessage) string {
	return State(state).String(RestoredFromStateKey)
}

// ProxyResource is the Sandbox Proxy of one managed sandbox (Python SandboxProxyResource).
type ProxyResource struct {
	lifecycle    *ProxyLifecycle
	integrations []ProxyIntegration
}

// NewProxyResource returns the proxy resource of integrations, driven by driver.
func NewProxyResource(integrations []ProxyIntegration, driver ProxyDriver, now func() int) (*ProxyResource, error) {
	effects := make([]ProxyEffect, 0, len(integrations))
	for _, integration := range integrations {
		integration := integration
		effects = append(effects, ProxyEffect{
			Setup: func(ctx context.Context) (int, error) { return driver.ConfigureProxy(ctx, integration) },
			Renew: func(ctx context.Context) (int, error) { return driver.RenewProxy(ctx, integration) },
		})
	}
	lifecycle, err := NewProxyLifecycle(effects, now, IsBootstrapRefusal)
	if err != nil {
		return nil, err
	}
	return &ProxyResource{lifecycle: lifecycle, integrations: integrations}, nil
}

// ProxyDriver is what the proxy resource calls to configure and renew an integration.
type ProxyDriver interface {
	ConfigureProxy(ctx context.Context, integration ProxyIntegration) (int, error)
	RenewProxy(ctx context.Context, integration ProxyIntegration) (int, error)
}

// Configure sets every integration up on a new sandbox.
func (p *ProxyResource) Configure(ctx context.Context) error {
	return p.lifecycle.InitializeNewSandbox(ctx)
}

// AttachExistingSandbox marks the sandbox as already set up.
func (p *ProxyResource) AttachExistingSandbox() { p.lifecycle.AttachExistingSandbox() }

// RenewIfNeeded renews the credentials that expire soon.
func (p *ProxyResource) RenewIfNeeded(ctx context.Context) error {
	return p.lifecycle.BeforeExecute(ctx)
}

// PrepareCommand returns command after it sources the proxy environment.
func (p *ProxyResource) PrepareCommand(command string) string {
	return WithProxyEnvironment(p.integrations, command)
}

// HasIntegrations reports whether the sandbox serves a Sandbox Proxy integration.
func (p *ProxyResource) HasIntegrations() bool { return p != nil && len(p.integrations) > 0 }

// EgressPolicy is the outbound network of a managed sandbox (Python contracts.EgressPolicy).
type EgressPolicy struct {
	// Mode is "allow_all", "block_all" or "custom".
	Mode       string   `json:"mode"`
	AllowCIDRs []string `json:"allow_cidrs,omitempty"`
}
