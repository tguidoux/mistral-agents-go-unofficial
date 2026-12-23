package worker

import (
	"github.com/tguidoux/mistralai-agents-go/internal/harness"
	"github.com/tguidoux/mistralai-agents-go/internal/mistral"
	"github.com/tguidoux/mistralai-agents-go/internal/sessionworkflow"
)

// withCompletionIdentity sends the Session's Mistral completions to the completion gateway as its caller (Python
// session_binding: SessionCompletionIdentity.for_caller with use_identity_headers): the identity's headers are the
// only credential, and the customer's flags are read again before each call. Off, or without an attested caller,
// config is returned as it is. getenv nil reads the process's environment.
func withCompletionIdentity(config *harness.AgentConfig, params sessionworkflow.SessionWorkflowStartInput,
	getenv func(string) string, reader *CompletionHeadersReader) (*harness.AgentConfig, error) {
	if config == nil || params.Principal == nil || !UsesIdentityHeaders(getenv) {
		return config, nil
	}
	identity := CompletionIdentityForCaller(*params.Principal, false, deref(params.CorrelationID), nil)
	if reader != nil {
		identity.WithReader(reader)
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
		routed.Headers = identity.CallHeaders
		return &routed, nil
	}
	routed := *config
	var err error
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
