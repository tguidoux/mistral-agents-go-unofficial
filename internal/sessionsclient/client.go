package sessionsclient

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mustunderstand"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// APIName names the API in errors.
const APIName = "Sessions API"

// AgentsSDKCommandSource is the source the SDK's commands declare (Python AGENTS_SDK_COMMAND_SOURCE).
const AgentsSDKCommandSource = "agents_sdk"

// RetryableStatuses are worth sending again: the request is idempotent, or the server applied nothing.
var RetryableStatuses = []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}

const (
	uploadRouteRetries   = 2
	uploadContentTimeout = 120 * time.Second
	// defaultStreamIdleTimeout bounds the wait for each next line of an event stream (Python httpx's read
	// timeout); the server sends a heartbeat every 15 seconds, so only a lost stream reaches it.
	defaultStreamIdleTimeout = 30 * time.Second
)

// ControllerInfo is the control plane's build and the features it supports (Python ControllerInfo).
type ControllerInfo struct {
	Version  string   `json:"version"`
	Features []string `json:"features"`
}

// Client is the typed client for the sessions HTTP API (Python SessionsClient).
type Client struct {
	http       *vibehttp.Client
	streamIdle time.Duration
}

// New returns a sessions client on the control plane at baseURL.
func New(baseURL, apiKey string, httpClient *http.Client) (*Client, error) {
	client, err := vibehttp.New(vibehttp.Options{BaseURL: baseURL, APIKey: apiKey, HTTPClient: httpClient})
	if err != nil {
		return nil, err
	}
	return &Client{http: client, streamIdle: defaultStreamIdleTimeout}, nil
}

// NewWithHeaders returns a sessions client with extra headers on every request.
func NewWithHeaders(baseURL, apiKey string, extra http.Header, httpClient *http.Client) (*Client, error) {
	client, err := vibehttp.New(vibehttp.Options{BaseURL: baseURL, APIKey: apiKey, ExtraHeaders: extra,
		HTTPClient: httpClient})
	if err != nil {
		return nil, err
	}
	return &Client{http: client, streamIdle: defaultStreamIdleTimeout}, nil
}

// SetStreamIdleTimeout bounds how long an event or callbacks stream may send nothing, heartbeats included,
// before it fails with a vibehttp.TimeoutError.
func (c *Client) SetStreamIdleTimeout(idle time.Duration) { c.streamIdle = idle }

// Close releases the client's connections.
func (c *Client) Close() { c.http.Close() }

// APIError is the error of an answer with an error status.
type APIError = vibehttp.APIResponseError

// CommandRejectedError is a compare-and-set command the Session refused: a steer or interrupt that named a Turn
// which is not the active one (Python SessionCommandRejectedError).
type CommandRejectedError struct {
	Message string
	Err     error
}

func (e *CommandRejectedError) Error() string { return e.Message }

// Unwrap returns the cause.
func (e *CommandRejectedError) Unwrap() error { return e.Err }

// CreateSession creates a session. idempotencyKey names the create call for retries: a later call by the same
// caller with the same key returns the first call's session, whatever its other arguments. An empty key gets a
// fresh one per call.
func (c *Client) CreateSession(ctx context.Context, request StartAgentSessionRequest) (*StartAgentSessionResponse, error) {
	if request.IDempotencyKey == "" {
		request.IDempotencyKey = newUUID()
	}
	// The session runs on Session v1, the event protocol the UI traces are built from.
	request.SessionProtocol = ProtocolSessionV1
	// Python sends both lists, empty when unset.
	if request.InitialSubscriptions == nil {
		request.InitialSubscriptions = []json.RawMessage{}
	}
	if request.Toolsets == nil {
		request.Toolsets = []json.RawMessage{}
	}
	payload, headers := mustunderstand.Request(request, nil)
	resp, err := c.request(ctx, http.MethodPost, "/sessions", vibehttp.WithJSON(payload),
		vibehttp.WithHeaders(headers))
	if err != nil {
		return nil, err
	}
	return decodeResponse[StartAgentSessionResponse](resp)
}

// GetControllerInfo reads the control plane's build and the features it supports, or nil for one older than the
// route (a 404).
func (c *Client) GetControllerInfo(ctx context.Context) (*ControllerInfo, error) {
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/controller",
		vibehttp.WithRetryStatuses(RetryableStatuses...))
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
	return decodeResponse[ControllerInfo](resp)
}

// GetSession reads a session's row.
func (c *Client) GetSession(ctx context.Context, agentSessionID string) (*AgentSessionResponse, error) {
	resp, err := c.request(ctx, http.MethodGet, "/sessions/"+url.PathEscape(agentSessionID))
	if err != nil {
		return nil, err
	}
	return decodeResponse[AgentSessionResponse](resp)
}

// ListSessions reads one page of the session catalog.
func (c *Client) ListSessions(ctx context.Context, scope Scope, includeArchived bool, limit int, cursor string) (*ListSessionsResult, error) {
	params := url.Values{}
	params.Set("scope", scope.Scope)
	if scope.ParentSessionID != "" {
		params.Set("parent_session_id", scope.ParentSessionID)
	}
	if scope.RootSessionID != "" {
		params.Set("root_session_id", scope.RootSessionID)
	}
	params.Set("include_archived", fmt.Sprintf("%t", includeArchived))
	params.Set("limit", fmt.Sprint(limit))
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	resp, err := c.request(ctx, http.MethodGet, "/sessions?"+params.Encode())
	if err != nil {
		return nil, err
	}
	return decodeResponse[ListSessionsResult](resp)
}

// RenameSession sets a session's title.
func (c *Client) RenameSession(ctx context.Context, agentSessionID string, title *string) (*AgentSessionResponse, error) {
	resp, err := c.request(ctx, http.MethodPost, "/sessions/"+url.PathEscape(agentSessionID)+"/rename",
		vibehttp.WithJSON(RenameSessionRequest{Title: title}))
	if err != nil {
		return nil, err
	}
	return decodeResponse[AgentSessionResponse](resp)
}

// ArchiveSession archives or unarchives a session.
func (c *Client) ArchiveSession(ctx context.Context, agentSessionID string, archived bool) (*AgentSessionResponse, error) {
	resp, err := c.request(ctx, http.MethodPost, "/sessions/"+url.PathEscape(agentSessionID)+"/archive",
		vibehttp.WithJSON(ArchiveSessionRequest{Archived: archived}))
	if err != nil {
		return nil, err
	}
	return decodeResponse[AgentSessionResponse](resp)
}

// SubmitMessage submits a follow-up user message on /commands. commandID is the client-owned identity of the
// submission; retries that reuse it are deduplicated by the server.
func (c *Client) SubmitMessage(ctx context.Context, agentSessionID string, request SubmitAgentMessageRequest) (*SubmitAgentMessageResponse, error) {
	if request.CommandID == "" {
		request.CommandID = newUUID()
	}
	if request.Source == "" {
		request.Source = AgentsSDKCommandSource
	}
	if request.Type == "" {
		request.Type = "message"
	}
	resp, err := c.request(ctx, http.MethodPost, "/sessions/"+url.PathEscape(agentSessionID)+"/commands",
		vibehttp.WithJSON(request))
	if err != nil {
		return nil, commandRejected(err, request.ExpectedTurnID)
	}
	return decodeResponse[SubmitAgentMessageResponse](resp)
}

// SendMessage starts a Turn or steers the running one on the Session protocol route message/send.
func (c *Client) SendMessage(ctx context.Context, agentSessionID string, request MessageSendRequest) (json.RawMessage, error) {
	return c.postProcedure(ctx, agentSessionID, RouteMessageSend, request)
}

// UpsertInstructions sets the instructions held under key.
func (c *Client) UpsertInstructions(ctx context.Context, agentSessionID string, request InstructionsUpsertRequest) (json.RawMessage, error) {
	return c.postProcedure(ctx, agentSessionID, RouteInstructionsUpsert, request)
}

// DeleteInstructions removes the instructions held under key.
func (c *Client) DeleteInstructions(ctx context.Context, agentSessionID string, request InstructionsDeleteRequest) (json.RawMessage, error) {
	return c.postProcedure(ctx, agentSessionID, RouteInstructionsDelete, request)
}

// InterruptSession interrupts the turn named by expectedTurnID on /commands.
func (c *Client) InterruptSession(ctx context.Context, agentSessionID string, request InterruptAgentSessionRequest) (*SubmitAgentMessageResponse, error) {
	if request.CommandID == "" {
		request.CommandID = newUUID()
	}
	if request.Source == "" {
		request.Source = AgentsSDKCommandSource
	}
	if request.Type == "" {
		request.Type = "interrupt_session"
	}
	if request.Reason == "" {
		request.Reason = "interrupt requested"
	}
	resp, err := c.request(ctx, http.MethodPost, "/sessions/"+url.PathEscape(agentSessionID)+"/commands",
		vibehttp.WithJSON(request))
	if err != nil {
		return nil, commandRejected(err, &request.ExpectedTurnID)
	}
	return decodeResponse[SubmitAgentMessageResponse](resp)
}

// CancelSession cancels a session on /commands.
func (c *Client) CancelSession(ctx context.Context, agentSessionID string, request CancelAgentSessionRequest) (*SubmitAgentMessageResponse, error) {
	if request.CommandID == "" {
		request.CommandID = newUUID()
	}
	if request.Source == "" {
		request.Source = AgentsSDKCommandSource
	}
	if request.Type == "" {
		request.Type = "cancel_session"
	}
	if request.Reason == "" {
		request.Reason = "cancel requested"
	}
	resp, err := c.request(ctx, http.MethodPost, "/sessions/"+url.PathEscape(agentSessionID)+"/commands",
		vibehttp.WithJSON(request))
	if err != nil {
		return nil, err
	}
	return decodeResponse[SubmitAgentMessageResponse](resp)
}

// SubmitCallbackResult answers a callback on /commands.
func (c *Client) SubmitCallbackResult(ctx context.Context, agentSessionID, callbackID string, result json.RawMessage) (*SubmitCallbackResultResponse, error) {
	resp, err := c.request(ctx, http.MethodPost,
		"/sessions/"+url.PathEscape(agentSessionID)+"/callbacks/"+url.PathEscape(callbackID),
		vibehttp.WithJSON(SubmitCallbackResultRequest{Result: result}))
	if err != nil {
		return nil, err
	}
	return decodeResponse[SubmitCallbackResultResponse](resp)
}

// ReadSessionEventsHistory reads one page of the retained event history at /events/history.
func (c *Client) ReadSessionEventsHistory(ctx context.Context, agentSessionID string, limit int, cursor string) (*SessionEventsHistoryResponse, error) {
	params := url.Values{}
	params.Set("limit", fmt.Sprint(limit))
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	resp, err := c.request(ctx, http.MethodGet, "/sessions/"+url.PathEscape(agentSessionID)+"/events/history?"+params.Encode())
	if err != nil {
		return nil, err
	}
	return decodeResponse[SessionEventsHistoryResponse](resp)
}

// StreamSessionEvents tails the session's event stream at /events. onOpen is called when the server accepts the
// stream; onActivity, for each line the server sends, heartbeat comments included. The returned function reads
// the next frame, or returns ok false at the end of the stream; Close ends it.
func (c *Client) StreamSessionEvents(ctx context.Context, agentSessionID, cursor string, onOpen, onActivity func()) (next func() (*ObservedControllerEventResponse, bool, error), closeFunc func() error, err error) {
	path := "/sessions/" + url.PathEscape(agentSessionID) + "/events"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, path, vibehttp.WithRetries(0),
		vibehttp.WithIdleTimeout(c.streamIdle))
	if err != nil {
		return nil, nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, nil, err
	}
	if onOpen != nil {
		onOpen()
	}
	reader := bufio.NewReader(resp.Body)
	next = func() (*ObservedControllerEventResponse, bool, error) {
		for {
			line, ok, err := vibehttp.SSELine(reader)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				return nil, false, nil
			}
			if onActivity != nil {
				onActivity()
			}
			payload, isData := vibehttp.SSEData(line)
			if !isData {
				continue
			}
			// A single malformed frame must not tear down the whole stream: skip it and keep folding.
			var frame ObservedControllerEventResponse
			if json.Unmarshal([]byte(payload), &frame) == nil {
				return &frame, true, nil
			}
		}
	}
	return next, resp.Body.Close, nil
}

// StreamSessionCallbacks follows /callbacks/stream: the full list of open callbacks, again on each change.
func (c *Client) StreamSessionCallbacks(ctx context.Context, agentSessionID string, onOpen, onActivity func()) (next func() (*SessionCallbacksResponse, bool, error), closeFunc func() error, err error) {
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/sessions/"+url.PathEscape(agentSessionID)+"/callbacks/stream",
		vibehttp.WithRetries(0), vibehttp.WithIdleTimeout(c.streamIdle))
	if err != nil {
		return nil, nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, nil, err
	}
	if onOpen != nil {
		onOpen()
	}
	reader := bufio.NewReader(resp.Body)
	next = func() (*SessionCallbacksResponse, bool, error) {
		for {
			line, ok, err := vibehttp.SSELine(reader)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				return nil, false, nil
			}
			if onActivity != nil {
				onActivity()
			}
			payload, isData := vibehttp.SSEData(line)
			if !isData {
				continue
			}
			var frame SessionCallbacksResponse
			if json.Unmarshal([]byte(payload), &frame) == nil {
				return &frame, true, nil
			}
		}
	}
	return next, resp.Body.Close, nil
}

// ReadSessionCallbacks reads the open callbacks of a session and its descendants at /callbacks.
func (c *Client) ReadSessionCallbacks(ctx context.Context, agentSessionID string) (*SessionCallbacksResponse, error) {
	resp, err := c.request(ctx, http.MethodGet, "/sessions/"+url.PathEscape(agentSessionID)+"/callbacks")
	if err != nil {
		return nil, err
	}
	return decodeResponse[SessionCallbacksResponse](resp)
}

// RequestUpload reserves a file upload; its bytes follow in UploadContent.
func (c *Client) RequestUpload(ctx context.Context, request RequestUploadRequest) (*RequestUploadResponse, error) {
	resp, err := c.request(ctx, http.MethodPost, "/uploads", vibehttp.WithJSON(request), vibehttp.WithRetries(uploadRouteRetries))
	if err != nil {
		return nil, err
	}
	return decodeResponse[RequestUploadResponse](resp)
}

// UploadContent streams reserved bytes to the Agents API and returns the confirmed resource link.
func (c *Client) UploadContent(ctx context.Context, uploadID string, content io.Reader, mimeType string, sizeBytes int64) (*UploadContentResponse, error) {
	resp, err := c.request(ctx, http.MethodPut, "/uploads/"+url.PathEscape(uploadID)+"/content",
		vibehttp.WithBody(content, mimeType, sizeBytes), vibehttp.WithRetries(0),
		vibehttp.WithRequestTimeout(uploadContentTimeout), vibehttp.WithNoRedirects())
	if err != nil {
		return nil, err
	}
	return decodeResponse[UploadContentResponse](resp)
}

// ReadUpload reads the metadata of an upload attached to a session tree.
func (c *Client) ReadUpload(ctx context.Context, sessionID, uploadID string) (*ReadUploadResponse, error) {
	resp, err := c.request(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/uploads/"+url.PathEscape(uploadID))
	if err != nil {
		return nil, err
	}
	return decodeResponse[ReadUploadResponse](resp)
}

// DownloadUpload streams a session upload through the authenticated Agents API. Close the returned body.
func (c *Client) DownloadUpload(ctx context.Context, sessionID, uploadID string) (io.ReadCloser, error) {
	resp, err := c.http.MakeRequest(ctx, http.MethodGet,
		"/sessions/"+url.PathEscape(sessionID)+"/uploads/"+url.PathEscape(uploadID)+"/content",
		vibehttp.WithRequestTimeout(uploadContentTimeout), vibehttp.WithNoRedirects())
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ReadOwnedUpload reads the caller's own upload, before or after a message attached it to a session.
func (c *Client) ReadOwnedUpload(ctx context.Context, uploadID string) (*OwnedUploadResponse, error) {
	resp, err := c.request(ctx, http.MethodGet, "/uploads/"+url.PathEscape(uploadID))
	if err != nil {
		return nil, err
	}
	return decodeResponse[OwnedUploadResponse](resp)
}

// PostProcedure calls a Session protocol route and returns its raw answer.
func (c *Client) PostProcedure(ctx context.Context, agentSessionID string, route ProcedureRoute, body any) (json.RawMessage, error) {
	return c.postProcedure(ctx, agentSessionID, route, body)
}

// postProcedure calls a Session protocol route. The must-understand header goes empty: a control plane that
// reads it drops a field it does not know instead of refusing the call, and names it in X-Mistral-Ignored-Fields.
func (c *Client) postProcedure(ctx context.Context, agentSessionID string, route ProcedureRoute, body any) (json.RawMessage, error) {
	resp, err := c.request(ctx, http.MethodPost, "/sessions/"+url.PathEscape(agentSessionID)+"/"+string(route),
		vibehttp.WithJSON(body), vibehttp.WithHeader(mustunderstand.Header, ""))
	if err != nil {
		return nil, err
	}
	if ignored := resp.Header.Get(mustunderstand.IgnoredFieldsHeader); ignored != "" {
		slog.Warn("The control plane ignored fields of a Session call it does not know",
			slog.String("route", string(route)), slog.String("agent_session_id", agentSessionID),
			slog.String("ignored_fields", ignored))
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, &vibehttp.TransportError{Err: err}
	}
	return raw, nil
}

// request sends a request and raises the typed error of an error status.
func (c *Client) request(ctx context.Context, method, path string, opts ...vibehttp.RequestOption) (*vibehttp.Response, error) {
	opts = append([]vibehttp.RequestOption{vibehttp.WithRetryStatuses(RetryableStatuses...)}, opts...)
	resp, err := c.http.MakeRequest(ctx, method, path, opts...)
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus(APIName, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func decodeResponse[T any](resp *vibehttp.Response) (*T, error) {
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

// commandRejected turns a 409 on a Turn-scoped command into the typed refusal.
func commandRejected(err error, expectedTurnID *string) error {
	if expectedTurnID == nil {
		return err
	}
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		return err
	}
	detail := vibehttp.DetailMessage(apiErr.Detail)
	if detail == "" {
		detail = "The Session refused the command as stale"
	}
	return &CommandRejectedError{Message: detail, Err: err}
}

// newUUID returns a random UUID v4.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
