package worker

import (
	"context"
	"net/http"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// withCompletionIdentity sends the Session's Mistral completions to the completion gateway as its caller (Python
// session_binding: SessionCompletionIdentity.for_caller with use_identity_headers): the identity's headers are the
// only credential, and the customer's flags are read again before each call. Off, or without an attested caller,
// config is returned as it is. getenv nil reads the process's environment.
func (a *activities) withCompletionIdentity(ctx context.Context, config *harness.AgentConfig,
	params sessionworkflow.SessionWorkflowStartInput) (*harness.AgentConfig, error) {
	getenv := a.options.getenv
	if config == nil || params.Principal == nil || !UsesIdentityHeaders(getenv) {
		return config, nil
	}
	compliance, err := a.complianceHeaders(ctx, *params.Principal)
	if err != nil {
		return nil, err
	}
	identity := CompletionIdentityForCaller(*params.Principal, a.options.SendsUserTrainingChoice,
		deref(params.CorrelationID), compliance)
	if a.options.completionHeaders != nil {
		identity.WithReader(a.options.completionHeaders)
	}
	callHeaders := identity.CallHeaders
	// The user's own band: read while the Session opens, and awaited by the first model call (Python
	// user_org_tier.with_user_org_tier, for a root Session whose worker sends the user's training choice).
	if plane := a.controlPlane(); identity.VibeTrainingUser != nil && plane != nil && params.ChildSession == nil {
		callHeaders = withUserOrgTier(identity, a.readUserOrgTier(plane, params.SessionID))
	}
	server := CompletionGatewayServerURL(CompletionGatewayAPIBase(getenv))
	if server == "" {
		return nil, &OptionsError{Message: "AGENTS_SDK_USE_IDENTITY_HEADERS requires AGENTS_SDK_COMPLETION_GATEWAY_API_BASE " +
			"(or MISTRAL_PROVIDER_API_BASE, or MISTRAL_API_URL)"}
	}
	gateway := func(provider harness.CompletionProvider) (harness.CompletionProvider, error) {
		mistralProvider, ok := provider.(*harness.MistralProvider)
		if !ok {
			// Only the Mistral gateway honours identity headers; another provider keeps its own credential.
			return provider, nil
		}
		client, err := mistral.New(mistral.WithServerURL(server), mistral.WithAPIKey(""),
			mistral.WithHTTPClient(mistralProvider.Client.HTTPClient()))
		if err != nil {
			return nil, err
		}
		routed := *mistralProvider
		routed.Client = client
		routed.Headers = callHeaders
		return &routed, nil
	}
	routed := *config
	if routed.Provider, err = gateway(config.Provider); err != nil {
		return nil, err
	}
	if config.CompactionProvider != nil {
		if routed.CompactionProvider, err = gateway(config.CompactionProvider); err != nil {
			return nil, err
		}
	}
	return &routed, nil
}

// complianceHeaders are the headers the Session's completions start with beside the identity's (Python
// compliance_headers): the worker's own reader's, or, on a shared worker, the Vibe training flag and the cautious
// customer flags Albe records for the caller (bind_session_to_caller); none on any other worker.
func (a *activities) complianceHeaders(ctx context.Context, principal sessionworkflow.Principal) (map[string]string, error) {
	if a.options.ComplianceHeaders != nil {
		return a.options.ComplianceHeaders(ctx, principal)
	}
	if !a.options.SharedWorker {
		return nil, nil
	}
	return ReadSessionCaller(ctx, AlbeSettingsFromEnv(a.options.getenv), principal).SessionStartHeaders(), nil
}

// userOrgTierDeadline bounds the wait of the first model call for the user's band (Python DEADLINE_SECONDS).
const userOrgTierDeadline = 15 * time.Second

// userOrgTierRead is the user's band, read once per run; band is "" when the Agents API cannot say.
type userOrgTierRead struct {
	done chan struct{}
	band string
}

// readUserOrgTier starts reading the Session's user's own band (Python read_user_org_tier).
func (a *activities) readUserOrgTier(plane ControlPlane, sessionID string) *userOrgTierRead {
	read := &userOrgTierRead{done: make(chan struct{})}
	go func() {
		defer close(read.done)
		ctx, cancel := context.WithTimeout(context.Background(), userOrgTierDeadline)
		defer cancel()
		result, err := plane.ReadUserOrgTier(ctx, sessionworkflow.ReadUserOrgTierRequest{SessionID: sessionID})
		if err != nil {
			a.logger().Warn("Could not read the user's completion band", "agent_session_id", sessionID,
				"deadline_expired", ctx.Err() != nil)
			a.options.RuntimeMetrics.RecordUserOrgTierRead("failed", "")
			return
		}
		if result.OrgTier == nil {
			a.options.RuntimeMetrics.RecordUserOrgTierRead("no_band", "")
			return
		}
		read.band = *result.OrgTier
		a.options.RuntimeMetrics.RecordUserOrgTierRead("band", read.band)
	}()
	return read
}

// withUserOrgTier sends each call the higher of the user's band and the customer's (Python with_user_org_tier).
func withUserOrgTier(identity *SessionCompletionIdentity, band *userOrgTierRead) func(context.Context) (http.Header, error) {
	return func(ctx context.Context) (http.Header, error) {
		select {
		case <-band.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		flags, err := identity.CustomerHeaders(ctx)
		if err != nil {
			return nil, err
		}
		headers := http.Header{}
		for key, value := range identity.Headers {
			headers.Set(key, value)
		}
		for key, value := range WithHigherBand(flags, band.band) {
			headers.Set(key, value)
		}
		return headers, nil
	}
}
