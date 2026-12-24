package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

// BootstrapDefaultURL is the Mistral API the bootstrap client calls by default (Python MISTRAL_API_BASE_URL).
const BootstrapDefaultURL = "https://api.mistral.ai"

// The bootstrap client's retry and refusal rules (Python bootstrap.py).
const (
	bootstrapMaxRetries = 2
	// UnServedSecretInjectionRecheckSeconds is how long a sandbox goes without secret injection before asking again.
	UnServedSecretInjectionRecheckSeconds = 3600
	secretInjectionUnservedDetail         = "Unsupported bootstrap provider: secret-injection"
	proxyWithoutSessionRules              = "secret-injection bootstrap does not accept scope"
)

// BootstrapError is a credential-free error of the Sandbox Proxy bootstrap client (Python SandboxBootstrapError).
type BootstrapError struct{ Message string }

func (e *BootstrapError) Error() string { return e.Message }

// BootstrapRefusedError says the bootstrap service refused the credentials for good (Python
// SandboxBootstrapRefusedError).
type BootstrapRefusedError struct{ Message string }

func (e *BootstrapRefusedError) Error() string { return e.Message }

// BootstrapIdentityError says no identity can bootstrap: no API key, no worker credentials (Python
// SandboxBootstrapIdentityError).
type BootstrapIdentityError struct{ Message string }

func (e *BootstrapIdentityError) Error() string { return e.Message }

// IsBootstrapRefusal reports whether err is a refusal for good.
func IsBootstrapRefusal(err error) bool {
	var refused *BootstrapRefusedError
	return errors.As(err, &refused)
}

// BootstrapClient calls the public Sandbox Proxy bootstrap endpoints as the current user (Python
// SandboxProxyBootstrapClient), through the Mistral client so every request gets the same authentication,
// headers, retries and errors.
type BootstrapClient struct {
	client *mistral.Client
	// Authorization, when set, returns the headers of one request instead of the API key.
	Authorization func(ctx context.Context) (http.Header, error)
}

// NewBootstrapClient returns a bootstrap client on the Mistral API.
func NewBootstrapClient(client *mistral.Client) *BootstrapClient {
	return &BootstrapClient{client: client}
}

// Bootstrap bootstraps one integration.
func (c *BootstrapClient) Bootstrap(ctx context.Context, integration ProxyIntegration) (BootstrapResult, error) {
	request, err := BootstrapRequestOf(integration)
	if err != nil {
		return BootstrapResult{}, &BootstrapError{Message: err.Error()}
	}
	return c.BootstrapRoute(ctx, request.Path, request.Body, integration)
}

// BootstrapRoute POSTs body to the bootstrap route path, such as "/bootstrap/github" (Python bootstrap_route).
func (c *BootstrapClient) BootstrapRoute(ctx context.Context, path string, body map[string]any,
	integration ProxyIntegration) (BootstrapResult, error) {
	if c.Authorization == nil {
		key, err := c.client.APIKey(ctx)
		if err != nil || strings.TrimSpace(key) == "" {
			return BootstrapResult{}, &BootstrapIdentityError{
				Message: "Sandbox Proxy bootstrap requires Mistral authentication"}
		}
	}
	opts := []mistral.RequestOption{mistral.WithRequestMaxAttempts(bootstrapMaxRetries + 1)}
	if c.Authorization != nil {
		headers, err := c.Authorization(ctx)
		if err != nil {
			return BootstrapResult{}, &BootstrapError{
				Message: "Sandbox Proxy bootstrap could not obtain Workflow executor credentials"}
		}
		for key, values := range headers {
			for _, value := range values {
				opts = append(opts, mistral.WithRequestHeader(key, value))
			}
		}
	}
	var raw []byte
	err := c.client.Do(ctx, http.MethodPost, path, body, &raw, opts...)
	if err != nil {
		var status *mistral.APIStatusError
		if errors.As(err, &status) {
			return c.refuseOrParse(status.StatusCode, status.Body, integration)
		}
		return BootstrapResult{}, &BootstrapError{Message: "Sandbox Proxy bootstrap could not reach the Mistral API"}
	}
	return parseBootstrap(raw)
}

func (c *BootstrapClient) refuseOrParse(status int, raw []byte, integration ProxyIntegration) (BootstrapResult, error) {
	detail := responseDetail(raw)
	switch {
	case status == http.StatusUnauthorized:
		return BootstrapResult{}, &BootstrapRefusedError{
			Message: "The credentials were rejected by the Sandbox Proxy bootstrap service"}
	case status == http.StatusForbidden:
		return BootstrapResult{}, &BootstrapRefusedError{
			Message: "The credentials are not authorized to bootstrap Sandbox Proxy access"}
	case status == http.StatusTooManyRequests:
		return BootstrapResult{}, &BootstrapError{Message: "Sandbox Proxy bootstrap was rate limited"}
	case status >= 400 && status < 500:
		if status == http.StatusNotFound && integration.Type == ProxyIntegrationSecretInjection &&
			len(integration.Rules) == 0 && (detail == "" || detail == secretInjectionUnservedDetail) {
			return withoutSecretInjection(), nil
		}
		if detail == proxyWithoutSessionRules && integration.Type == ProxyIntegrationSecretInjection &&
			len(integration.Rules) > 0 {
			return BootstrapResult{}, &BootstrapRefusedError{Message: "The Mistral API refused the sandbox's " +
				"agents.HeaderBinding settings: this installation does not support agents.HeaderBinding on " +
				"MistralSandbox yet"}
		}
		if detail != "" {
			return BootstrapResult{}, &BootstrapRefusedError{
				Message: "Sandbox Proxy bootstrap request was rejected: " + detail}
		}
		return BootstrapResult{}, &BootstrapRefusedError{Message: "Sandbox Proxy bootstrap request was rejected"}
	case status >= 500:
		return BootstrapResult{}, &BootstrapError{Message: "Sandbox Proxy bootstrap service failed"}
	}
	return parseBootstrap(raw)
}

func parseBootstrap(raw []byte) (BootstrapResult, error) {
	var result BootstrapResult
	if err := json.Unmarshal(raw, &result); err != nil || result.SetupCommand == "" || result.RenewalCommand == "" ||
		result.ExpiresAt <= 0 {
		return BootstrapResult{}, &BootstrapError{Message: "Sandbox Proxy returned an invalid bootstrap response"}
	}
	if result.SetupEnv == nil {
		result.SetupEnv = map[string]string{}
	}
	if result.RuntimeEnv == nil {
		result.RuntimeEnv = map[string]string{}
	}
	return result, nil
}

// withoutSecretInjection is the bootstrap that writes an empty secret-injection environment file, which every
// later command sources: with secret injection off, no workspace rule is in force.
func withoutSecretInjection() BootstrapResult {
	command := WriteEnvFileCommand(WorkspaceProxyEnvFile, nil)
	return BootstrapResult{SetupEnv: map[string]string{}, SetupCommand: command, RenewalCommand: command,
		RuntimeEnv: map[string]string{}, ExpiresAt: int(time.Now().Unix()) + UnServedSecretInjectionRecheckSeconds}
}

func responseDetail(raw []byte) string {
	var body struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ""
	}
	return body.Detail
}
