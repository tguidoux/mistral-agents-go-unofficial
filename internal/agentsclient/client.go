package agentsclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/internal/mustunderstand"
	"github.com/tguidoux/mistralai-agents-go/internal/vibehttp"
)

// APIName names the API in errors.
const APIName = "Agents API"

// Client is the client for the Agents API (Python AgentsClient).
type Client struct {
	http *vibehttp.Client
}

// New returns an agents client on the control plane at baseURL.
func New(baseURL, apiKey string, httpClient *http.Client) (*Client, error) {
	client, err := vibehttp.New(vibehttp.Options{BaseURL: baseURL, APIKey: apiKey, HTTPClient: httpClient})
	if err != nil {
		return nil, err
	}
	return &Client{http: client}, nil
}

// Close releases the client's connections.
func (c *Client) Close() { c.http.Close() }

// APIError is the error of an answer with an error status (Python AgentsAPIError).
type APIError = vibehttp.APIResponseError

// CreateManagedAgent deploys an agent. The control plane decides where it runs and says so in Hosting.
func (c *Client) CreateManagedAgent(ctx context.Context, request CreateManagedAgentRequest, allowUnsupported []string) (*ManagedAgentResponse, error) {
	payload, headers := mustunderstand.Request(request, allowUnsupported)
	resp, err := c.http.MakeRequest(ctx, http.MethodPost, "/agents", vibehttp.WithJSON(payload),
		vibehttp.WithHeaders(headers))
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	warnAboutIgnoredSettings(resp, request.HasCode)
	return decode[ManagedAgentResponse](resp)
}

// GetControllerInfo reads the controller's version and features, or nil for a controller older than the route.
func (c *Client) GetControllerInfo(ctx context.Context) (*ControllerInfo, error) {
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/controller")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		discard(resp)
		return nil, nil
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	return decode[ControllerInfo](resp)
}

// GetAgent reads one agent by its ID.
func (c *Client) GetAgent(ctx context.Context, agentID string) (*AgentDetailResponse, error) {
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/agents/"+url.PathEscape(agentID))
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	return decode[AgentDetailResponse](resp)
}

// GetAgentByName resolves an agent by the name a human types, whatever page it would list on.
func (c *Client) GetAgentByName(ctx context.Context, agentName string) (*AgentDetailResponse, error) {
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/agents/by-name/"+url.PathEscape(agentName))
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	return decode[AgentDetailResponse](resp)
}

// ListAgents reads one page of the agents this API key's workspace can reach, built-in ones included.
func (c *Client) ListAgents(ctx context.Context, limit int, cursor string, includeShutdown bool) (*ListAgentsResponse, error) {
	params := url.Values{}
	params.Set("limit", fmt.Sprint(limit))
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	if includeShutdown {
		params.Set("include_shutdown", "true")
	}
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/agents?"+params.Encode())
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	return decode[ListAgentsResponse](resp)
}

// ShutdownAgent shuts an agent down permanently, whether it is deployed or self-hosted.
func (c *Client) ShutdownAgent(ctx context.Context, agentID string) error {
	resp, err := c.http.MakeRequest(ctx, http.MethodDelete, "/agents/"+url.PathEscape(agentID))
	if err != nil {
		return err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return err
	}
	discard(resp)
	return nil
}

// DeleteManagedAgent is the deprecated alias of ShutdownAgent.
func (c *Client) DeleteManagedAgent(ctx context.Context, agentID string) error {
	return c.ShutdownAgent(ctx, agentID)
}

// RegisterAgent registers a self-hosted agent binding. The service returns the existing agent with 201 for an
// identical restart; a 409 means the name has another workflow or deployment binding.
func (c *Client) RegisterAgent(ctx context.Context, request RegisterAgentRequest, allowUnsupported []string) (*RegisterAgentResponse, error) {
	return registerAgent(ctx, c.http, request, allowUnsupported)
}

// ControllerInfo is the controller's version and features.
type ControllerInfo struct {
	Version  string   `json:"version"`
	Features []string `json:"features"`
}

func decode[T any](resp *vibehttp.Response) (*T, error) {
	defer resp.Body.Close()
	var value T
	if err := json.NewDecoder(resp.Body).Decode(&value); err != nil {
		return nil, fmt.Errorf("%s: invalid answer: %w", APIName, err)
	}
	return &value, nil
}

func discard(resp *vibehttp.Response) {
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// warnAboutIgnoredSettings tells the operator which settings a control plane older than this SDK dropped.
func warnAboutIgnoredSettings(resp *vibehttp.Response, agentHasCode bool) {
	ignored := resp.Header.Get(mustunderstand.IgnoredFieldsHeader)
	if ignored == "" {
		return
	}
	warning := mustunderstand.IgnoredSettingsWarning
	if agentHasCode {
		warning = mustunderstand.StoredCopyWarning
	}
	slog.Warn(warning + ": " + ignored)
}

// The secret-binding contract, shared by the CLI parser and the control plane's request schema.

var (
	envVarNamePattern      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	secretReferencePattern = regexp.MustCompile(`^secret:workspace:[a-zA-Z0-9_][a-zA-Z0-9_-]*$`)
)

// EnvVarNameMaxLength is the longest env var name a binding may hold.
const EnvVarNameMaxLength = 256

// ReservedEnvVarNames are the keys the platform sets on every worker, which a binding cannot take.
var ReservedEnvVarNames = map[string]bool{
	"DEPLOYMENT_NAME": true, "TEMPORAL_TASK_QUEUE": true, "TEMPORAL_DEPLOYMENT_NAME": true,
	"TEMPORAL_WORKER_BUILD_ID": true, "SERVER_URL": true, "MISTRAL_API_URL": true, "MISTRAL_SERVER_URL": true,
	"DEPLOYMENT_LOCATION_K8S_CLUSTER": true, "DEPLOYMENT_LOCATION_LOCATION_TYPE": true,
	"MISTRAL_SA_TOKEN_PATH": true, "MISTRAL_API_KEY": true, "ENTRYPOINT": true,
}

// SecretReferenceError explains a reference that does not point at a secret reference. It never quotes the
// rejected value: it may be a secret pasted by mistake.
const SecretReferenceError = "must point at a secret reference, written as 'secret:workspace:<NAME>', not at a " +
	"secret value. <NAME> starts with a letter, digit, or '_' and continues with letters, digits, '_', or '-'; " +
	"dots and '@version' suffixes are not supported. If you passed the secret's name on its own, prefix it with " +
	"'secret:workspace:'."

// EnvVarNameError returns why an env var name cannot be bound, or "" when it can.
func EnvVarNameError(envVarName string) string {
	if len(envVarName) > EnvVarNameMaxLength {
		return fmt.Sprintf("must be at most %d characters", EnvVarNameMaxLength)
	}
	if !envVarNamePattern.MatchString(envVarName) {
		return "must be a letter or '_' followed by letters, digits, or '_'"
	}
	if ReservedEnvVarNames[envVarName] {
		names := make([]string, 0, len(ReservedEnvVarNames))
		for name := range ReservedEnvVarNames {
			names = append(names, name)
		}
		slices.Sort(names)
		return "is reserved by the platform: " + strings.Join(names, ", ")
	}
	return ""
}

// IsValidSecretReference reports whether reference points at a workspace secret.
func IsValidSecretReference(reference string) bool {
	return secretReferencePattern.MatchString(reference)
}

// PlatformAgentNamespaceSeparator is the character that separates the platform's agent namespaces.
const PlatformAgentNamespaceSeparator = "."

// IsReservedAgentName reports whether a dotted name belongs to a platform agent.
func IsReservedAgentName(agentName string) bool {
	return strings.Contains(agentName, PlatformAgentNamespaceSeparator)
}

// ReservedAgentNameMessage is the refusal of a reserved agent name.
func ReservedAgentNameMessage(agentName string) string {
	return fmt.Sprintf("Agent name %s is reserved by the platform: names that contain %s belong to platform agents",
		pyRepr(agentName), pyRepr(PlatformAgentNamespaceSeparator))
}

// pyRepr formats s as Python's repr() of a str.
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
