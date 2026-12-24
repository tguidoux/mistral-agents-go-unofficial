package agentsclient

import (
	"context"
	"net/http"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mustunderstand"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// registerAgent is the Agent registration operation shared by authenticated clients (Python _registration).
//
// A registration without configuration is an idempotent upsert, so any gateway status or transport error is
// safe to send again. One with configuration stores a new snapshot each time it reaches the service: a 502, a
// 504, a client timeout, or a reset after the request was forwarded can follow a commit, so none of those is
// sent again. Only a 503, which the mesh returns for a reset upstream connection before the request reaches the
// service, is safe to send again, along with a transport error raised before the request was sent.
func registerAgent(ctx context.Context, client *vibehttp.Client, body RegisterAgentRequest, allowUnsupported []string) (*RegisterAgentResponse, error) {
	declaresConfiguration := hasConfiguration(body)
	payload, headers := mustunderstand.Request(body, allowUnsupported)
	opts := []vibehttp.RequestOption{vibehttp.WithJSON(payload), vibehttp.WithHeaders(headers), vibehttp.WithRetries(3)}
	if declaresConfiguration {
		opts = append(opts, vibehttp.WithRetryStatuses(http.StatusServiceUnavailable),
			vibehttp.WithOnlyUnsentTransportErrors())
	} else {
		opts = append(opts, vibehttp.WithRetryStatuses(http.StatusBadGateway, http.StatusServiceUnavailable,
			http.StatusGatewayTimeout))
	}
	resp, err := client.MakeRequest(ctx, http.MethodPost, "/agents/register", opts...)
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	// A registered agent runs on the operator's own worker, from its code.
	warnAboutIgnoredSettings(resp, true)
	return decode[RegisterAgentResponse](resp)
}

// hasConfiguration reports whether the registration declares configuration fields.
func hasConfiguration(body RegisterAgentRequest) bool {
	return body.Description != nil || body.HarnessConfig != nil || len(body.SandboxConfig) > 0 ||
		len(body.Skills) > 0 || len(body.Connectors) > 0 || body.ConnectorSelection != nil ||
		len(body.MCPServers) > 0 || body.Channels != nil
}
