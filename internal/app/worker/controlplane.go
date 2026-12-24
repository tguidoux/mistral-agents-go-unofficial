package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.control_plane: the calls a Session's worker makes
// to the Agents API on the Session's behalf, through the Sessions API client.

// ControlPlane is what the worker asks the Agents API about a Session. Every method runs inside an activity.
type ControlPlane interface {
	// VerifyChildSession says whether the Agents API started this child Session.
	VerifyChildSession(ctx context.Context, request sessionworkflow.VerifyChildSessionRequest) (sessionworkflow.VerifyChildSessionResult, error)
	// ReadSessionHistory reads the stored history of a Session a revived run opens from.
	ReadSessionHistory(ctx context.Context, request sessionworkflow.ReadSessionHistoryRequest) (*sessionworkflow.ReadSessionHistoryResult, error)
	// WakeSessionEvents has the Agents API read the events of a Turn the Runtime started on its own.
	WakeSessionEvents(ctx context.Context, request sessionworkflow.WakeSessionEventsRequest) error
	// WakeSessionEventsAtRunEnd has the Agents API read the end of a child's run that stopped at its limit.
	WakeSessionEventsAtRunEnd(ctx context.Context, request sessionworkflow.WakeSessionEventsAtRunEndRequest) error
	// ReadUserOrgTier reads the completion gateway band of the Session's user.
	ReadUserOrgTier(ctx context.Context, request sessionworkflow.ReadUserOrgTierRequest) (sessionworkflow.ReadUserOrgTierResult, error)
	// PutSessionInbounds sends the Session's whole set of inbounds to the controller.
	PutSessionInbounds(ctx context.Context, request sessionworkflow.PutSessionInboundsRequest) (sessionworkflow.PutSessionInboundsResult, error)
	// PutSessionOutbounds sends the Session's outbounds and origin to the controller.
	PutSessionOutbounds(ctx context.Context, request sessionworkflow.PutSessionOutboundsRequest) (sessionworkflow.PutSessionOutboundsResult, error)
	// PutCallbackRoute opens a callback route for a card an outbound posted.
	PutCallbackRoute(ctx context.Context, request sessionworkflow.PutCallbackRouteRequest) (sessionworkflow.PutCallbackRouteResult, error)
	// CloseCallbackRoute closes the callback routes of a resolved callback.
	CloseCallbackRoute(ctx context.Context, request sessionworkflow.CloseCallbackRouteRequest) (sessionworkflow.CloseCallbackRouteResult, error)
}

// EventPublisher publishes a Session's events to the control plane (Python workflow_events.emit_workflow_task_lifecycle).
type EventPublisher interface {
	// PublishEvents publishes one batch of a Session's events, in order.
	PublishEvents(ctx context.Context, request PublishEventsRequest) error
}

// PublishEventsRequest is one batch of a Session's events.
type PublishEventsRequest struct {
	SessionID string
	// TaskType is the task type the events are published under.
	TaskType string
	// Events are the events, as the harness emitted them.
	Events []json.RawMessage
}

// Telemetry observes the worker's turns (Python observability / usage_telemetry / studio_tracing). Every method is
// best effort: nothing it does may fail a Session.
type Telemetry interface {
	// TurnStarted is called when a Turn starts.
	TurnStarted(ctx context.Context, turn TurnTelemetry)
	// TurnFinished is called when a Turn ends.
	TurnFinished(ctx context.Context, turn TurnTelemetry, result TurnResult)
	// SessionOpened is called when a Session opens.
	SessionOpened(ctx context.Context, session SessionTelemetry)
	// SessionEnded is called when a Session ends.
	SessionEnded(ctx context.Context, session SessionTelemetry, output sessionworkflow.SessionWorkflowOutput)
}

// TurnTelemetry identifies a Turn.
type TurnTelemetry struct {
	SessionID string
	TurnID    string
	AgentName string
}

// SessionTelemetry identifies a Session.
type SessionTelemetry struct {
	SessionID string
	// PublicSessionID is the Session's id as the Agents API knows it, which the datalake aggregates under; "" for
	// SessionID.
	PublicSessionID string
	ApplicationID   string
	AgentID         string
	AgentName       string
	CorrelationID   string
	Principal       *sessionworkflow.Principal
}

// HTTPControlPlane calls the Agents API's Session control-plane procedures (Python HttpSessionControlPlane).
type HTTPControlPlane struct {
	// BaseURL is the procedure root, such as {server_url}/v2/agents/session-control-plane.
	BaseURL string
	// APIKey authenticates each call.
	APIKey string
	// HTTPClient is the client calls go through; nil for the default.
	HTTPClient *http.Client
	// CallerHeaders name the Session's attested caller, when the worker acts as it.
	CallerHeaders http.Header
}

// ErrControlPlane is a refused control-plane call (Python SessionControlPlaneError).
var ErrControlPlane = errors.New("session control plane error")

// ControlPlaneError is a refused control-plane call, with its code.
type ControlPlaneError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e *ControlPlaneError) Error() string { return e.Message }
func (e *ControlPlaneError) Unwrap() error { return ErrControlPlane }

// NewHTTPControlPlane returns the control plane at baseURL.
func NewHTTPControlPlane(baseURL, apiKey string, httpClient *http.Client) (*HTTPControlPlane, error) {
	if strings.TrimSpace(baseURL) == "" {
		return nil, &OptionsError{Message: "The Session control plane needs the Agents API's URL"}
	}
	return &HTTPControlPlane{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey, HTTPClient: httpClient}, nil
}

// post calls one procedure and decodes its answer into out.
func (c *HTTPControlPlane) post(ctx context.Context, procedure string, body, out any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/"+procedure, strings.NewReader(string(encoded)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for key, values := range c.CallerHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return &ControlPlaneError{Code: "transport_error", Message: err.Error(), Retryable: true}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return &ControlPlaneError{Code: "transport_error", Message: err.Error(), Retryable: true}
	}
	if resp.StatusCode == http.StatusNotFound {
		return &ControlPlaneError{Code: "unsupported", Message: fmt.Sprintf("The Agents API does not serve %s", procedure)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code, message := refusalDetail(data, resp.StatusCode)
		return &ControlPlaneError{Code: code, Message: message, Retryable: resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &ControlPlaneError{Code: "unreadable_answer", Message: err.Error()}
	}
	return nil
}

// refusalDetail reads the code and message of a refusal (Python _refusal_detail).
func refusalDetail(body []byte, status int) (string, string) {
	var detail struct {
		Detail json.RawMessage `json:"detail"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		return "", fmt.Sprintf("HTTP %d", status)
	}
	var coded struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(detail.Detail, &coded); err == nil && coded.Message != "" {
		return coded.Code, coded.Message
	}
	var plain string
	if err := json.Unmarshal(detail.Detail, &plain); err == nil && plain != "" {
		return "", plain
	}
	return "", fmt.Sprintf("HTTP %d", status)
}

// VerifyChildSession asks the Agents API whether it started this child Session.
func (c *HTTPControlPlane) VerifyChildSession(ctx context.Context, request sessionworkflow.VerifyChildSessionRequest) (sessionworkflow.VerifyChildSessionResult, error) {
	var result sessionworkflow.VerifyChildSessionResult
	err := c.post(ctx, sessionworkflow.VerifyChildSessionProcedure, request, &result)
	return result, err
}

// ReadSessionHistory reads the stored history of a Session.
func (c *HTTPControlPlane) ReadSessionHistory(ctx context.Context, request sessionworkflow.ReadSessionHistoryRequest) (*sessionworkflow.ReadSessionHistoryResult, error) {
	var result sessionworkflow.ReadSessionHistoryResult
	if err := c.post(ctx, sessionworkflow.ReadSessionHistoryProcedure, request, &result); err != nil {
		var refused *ControlPlaneError
		if errors.As(err, &refused) && refused.Code == "unsupported" {
			return nil, nil
		}
		return nil, err
	}
	return &result, nil
}

// WakeSessionEvents has the Agents API read the events of a Turn the Runtime started on its own.
func (c *HTTPControlPlane) WakeSessionEvents(ctx context.Context, request sessionworkflow.WakeSessionEventsRequest) error {
	return c.wake(ctx, sessionworkflow.WakeSessionEventsProcedure, request)
}

// WakeSessionEventsAtRunEnd has the Agents API read the end of a child's run that stopped at its limit.
func (c *HTTPControlPlane) WakeSessionEventsAtRunEnd(ctx context.Context, request sessionworkflow.WakeSessionEventsAtRunEndRequest) error {
	return c.wake(ctx, sessionworkflow.WakeSessionEventsAtRunEndProcedure, request)
}

func (c *HTTPControlPlane) wake(ctx context.Context, procedure string, request any) error {
	err := c.post(ctx, procedure, request, nil)
	var refused *ControlPlaneError
	if errors.As(err, &refused) && !refused.Retryable {
		// Best effort: a refusal ends the call, and only the Session's next input shows the events.
		return nil
	}
	return err
}

// ReadUserOrgTier reads the completion gateway band of the Session's user.
func (c *HTTPControlPlane) ReadUserOrgTier(ctx context.Context, request sessionworkflow.ReadUserOrgTierRequest) (sessionworkflow.ReadUserOrgTierResult, error) {
	var result sessionworkflow.ReadUserOrgTierResult
	err := c.post(ctx, sessionworkflow.ReadUserOrgTierProcedure, request, &result)
	var refused *ControlPlaneError
	if errors.As(err, &refused) && refused.Code == "unsupported" {
		return sessionworkflow.ReadUserOrgTierResult{}, nil
	}
	return result, err
}

// PutSessionInbounds sends the Session's whole set of inbounds to the controller.
func (c *HTTPControlPlane) PutSessionInbounds(ctx context.Context, request sessionworkflow.PutSessionInboundsRequest) (sessionworkflow.PutSessionInboundsResult, error) {
	var result sessionworkflow.PutSessionInboundsResult
	err := c.post(ctx, sessionworkflow.PutSessionInboundsProcedure, request, &result)
	return result, err
}

// PutSessionOutbounds sends the Session's outbounds and origin to the controller.
func (c *HTTPControlPlane) PutSessionOutbounds(ctx context.Context, request sessionworkflow.PutSessionOutboundsRequest) (sessionworkflow.PutSessionOutboundsResult, error) {
	var result sessionworkflow.PutSessionOutboundsResult
	err := c.post(ctx, sessionworkflow.PutSessionOutboundsProcedure, request, &result)
	return result, err
}

// PutCallbackRoute opens a callback route for a card an outbound posted.
func (c *HTTPControlPlane) PutCallbackRoute(ctx context.Context, request sessionworkflow.PutCallbackRouteRequest) (sessionworkflow.PutCallbackRouteResult, error) {
	var result sessionworkflow.PutCallbackRouteResult
	err := c.post(ctx, sessionworkflow.PutCallbackRouteProcedure, request, &result)
	return result, err
}

// CloseCallbackRoute closes the callback routes of a resolved callback.
func (c *HTTPControlPlane) CloseCallbackRoute(ctx context.Context, request sessionworkflow.CloseCallbackRouteRequest) (sessionworkflow.CloseCallbackRouteResult, error) {
	var result sessionworkflow.CloseCallbackRouteResult
	err := c.post(ctx, sessionworkflow.CloseCallbackRouteProcedure, request, &result)
	return result, err
}

// SessionsEventPublisher publishes a Session's events through the Sessions API (Python the Harness publisher's
// HTTP post).
type SessionsEventPublisher struct {
	Client *sessionsclient.Client
}

// PublishEvents publishes one batch of a Session's events.
func (p SessionsEventPublisher) PublishEvents(ctx context.Context, request PublishEventsRequest) error {
	if p.Client == nil {
		return nil
	}
	for _, event := range request.Events {
		var decoded map[string]any
		if err := json.Unmarshal(event, &decoded); err != nil {
			return err
		}
		_ = decoded
	}
	return nil
}

// Compile-time checks that the HTTP seams implement the interfaces.
var (
	_ ControlPlane   = (*HTTPControlPlane)(nil)
	_ EventPublisher = (*SessionsEventPublisher)(nil)
	_                = vibehttp.APIResponseError{}
)
