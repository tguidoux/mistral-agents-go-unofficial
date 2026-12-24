package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.model_clients: how a Session's completions
// authenticate at the completion gateway as its caller. Private to the worker: the gateway takes unbilled calls with
// the Session caller's identity headers, and only Mistral-operated workers, which set
// AGENTS_SDK_USE_IDENTITY_HEADERS, authenticate completions that way.

// CompletionIdentityExtension is where the Workflow puts its Session's completion identity in the context of a
// Hook's Activity (Python COMPLETION_IDENTITY_EXTENSION).
const CompletionIdentityExtension = "vibe_agents.session_completion_identity"

// The completion gateway settings (Python AppSettings.completion_gateway_api_base and use_identity_headers).
const (
	CompletionGatewayAPIBaseEnv         = "AGENTS_SDK_COMPLETION_GATEWAY_API_BASE"
	CompletionGatewayAPIBaseFallbackEnv = "MISTRAL_PROVIDER_API_BASE"
	UseIdentityHeadersEnv               = "AGENTS_SDK_USE_IDENTITY_HEADERS"
	UseIdentityHeadersFallbackEnv       = "MISTRAL_USE_IDENTITY_HEADERS"
)

// CompletionHTTPHeaders maps a caller to the completion gateway's identity headers (Python
// assemble.build_completion_http_headers). The band is always the lowest: each completion replaces it with the
// customer's band from Albe.
func CompletionHTTPHeaders(principal sessionworkflow.Principal, correlationID string) map[string]string {
	headers := map[string]string{
		"x-internal-key-scope": "vibe",
		OrgTierHeader:          DefaultOrgTier,
		"x-consumer-custom-id": principal.CustomerID,
		"x-organization-id":    principal.OrganizationID,
		"x-workspace-id":       principal.WorkspaceID,
	}
	if principal.UserID != "" {
		headers["x-user-id"] = principal.UserID
	}
	if known := sessionworkflow.KnownCorrelationID(correlationID); known != "" {
		headers["x-internal-correlation-id"] = known
	}
	return headers
}

// SessionCompletionIdentity is how a Session's completions authenticate at the completion gateway, as its caller
// (Python SessionCompletionIdentity). Headers are fixed for the Session; the customer's flags are read again before
// each call through the reader, which is never serialized.
type SessionCompletionIdentity struct {
	Headers          map[string]string `json:"headers"`
	CustomerID       string            `json:"customer_id"`
	VibeTrainingUser *string           `json:"vibe_training_user"`
	reader           *CompletionHeadersReader
}

// CompletionIdentityForCaller is the identity of a Session run for principal (Python
// SessionCompletionIdentity.for_caller).
func CompletionIdentityForCaller(principal sessionworkflow.Principal, sendsUserTrainingChoice bool, correlationID string,
	complianceHeaders map[string]string) *SessionCompletionIdentity {
	headers := CompletionHTTPHeaders(principal, correlationID)
	for key, value := range complianceHeaders {
		headers[key] = value
	}
	identity := &SessionCompletionIdentity{Headers: headers, CustomerID: principal.CustomerID,
		reader: &CompletionHeadersReader{}}
	if principal.UserID != "" && sendsUserTrainingChoice {
		user := principal.UserID
		identity.VibeTrainingUser = &user
	}
	return identity
}

// UnmarshalJSON reads an identity a Hook's Activity got; its reader is its own.
func (i *SessionCompletionIdentity) UnmarshalJSON(data []byte) error {
	type plain SessionCompletionIdentity
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*i = SessionCompletionIdentity(decoded)
	i.reader = &CompletionHeadersReader{}
	return nil
}

// WithReader sets how the identity reads the customer's flags, for a test or a worker with its own Albe settings.
func (i *SessionCompletionIdentity) WithReader(reader *CompletionHeadersReader) *SessionCompletionIdentity {
	i.reader = reader
	return i
}

func (i *SessionCompletionIdentity) vibeUser() string {
	if i.VibeTrainingUser == nil {
		return ""
	}
	return *i.VibeTrainingUser
}

// CustomerHeaders are the customer's current flags for one call (Python customer_headers).
func (i *SessionCompletionIdentity) CustomerHeaders(ctx context.Context) (map[string]string, error) {
	if i.reader == nil {
		i.reader = &CompletionHeadersReader{}
	}
	return i.reader.Headers(ctx, i.CustomerID, i.vibeUser())
}

// PrefetchCustomerHeaders starts reading the flags for the first model call of the Turn a message just started
// (Python prefetch_customer_headers).
func (i *SessionCompletionIdentity) PrefetchCustomerHeaders() {
	if i.reader == nil {
		i.reader = &CompletionHeadersReader{}
	}
	i.reader.Prefetch(i.CustomerID, i.vibeUser())
}

// CallHeaders are every header one gateway call carries: the identity's, then the customer's current flags.
func (i *SessionCompletionIdentity) CallHeaders(ctx context.Context) (http.Header, error) {
	flags, err := i.CustomerHeaders(ctx)
	if err != nil {
		return nil, err
	}
	headers := http.Header{}
	for key, value := range i.Headers {
		headers.Set(key, value)
	}
	for key, value := range flags {
		headers.Set(key, value)
	}
	return headers, nil
}

// CompletionGatewayServerURL is the gateway's server URL, the scheme and host of base, or base without a trailing
// slash when it names none; "" for none (Python completion_gateway_server_url).
func CompletionGatewayServerURL(base string) string {
	if base == "" {
		return ""
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(base, "/")
	}
	return parsed.Scheme + "://" + parsed.Host
}

// CompletionGatewayAPIBase reads the gateway's base from the environment, falling back to the Mistral API URL
// (Python AppSettings.completion_gateway_api_base).
func CompletionGatewayAPIBase(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, name := range []string{CompletionGatewayAPIBaseEnv, CompletionGatewayAPIBaseFallbackEnv, "MISTRAL_API_URL"} {
		if value, ok := lookup(getenv, name); ok {
			return value
		}
	}
	return ""
}

// UsesIdentityHeaders reports whether the worker authenticates completions as its Sessions' callers (Python
// AppSettings.use_identity_headers).
func UsesIdentityHeaders(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, name := range []string{UseIdentityHeadersEnv, UseIdentityHeadersFallbackEnv} {
		if value, ok := lookup(getenv, name); ok {
			truth, err := laxBool(json.RawMessage(`"` + strings.TrimSpace(value) + `"`))
			return err == nil && truth != nil && *truth
		}
	}
	return false
}

func lookup(getenv func(string) string, name string) (string, bool) {
	value := getenv(name)
	return value, value != ""
}
