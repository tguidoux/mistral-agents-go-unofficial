package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/sessionsclient"
	"github.com/tguidoux/mistralai-agents-go/internal/vibehttp"
)

// Answer answers a callback with an ApprovalAnswer, a SignInAnswer or a client tool's ToolResult (Python
// remote.py _answer_callback). It answers on the Session protocol route callback/result, and falls back to
// /callbacks on a control plane without the route.
func (t *Transport) Answer(ctx context.Context, sessionID, callbackID string, answer any) (agents.AnswerOutcome, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	if !isUUID(callbackID) {
		return nil, agents.NewSdkError(fmt.Sprintf("Remote callback id must be a UUID: %s", pyRepr(callbackID)))
	}
	result, err := callbackResultOf(callbackID, answer)
	if err != nil {
		return nil, err
	}
	if t.deployment.ContentKey != nil {
		// An encrypted Session takes a sealed answer (Python EncryptedCallbackResult).
		sealed, err := t.deployment.ContentKey.Seal(json.RawMessage(result))
		if err != nil {
			return nil, err
		}
		sealedBytes, _ := json.Marshal(sealed)
		result, _ = json.Marshal(map[string]any{"callback_id": callbackID, "encrypted": json.RawMessage(sealedBytes)})
	}
	deadline := time.Now().Add(time.Duration(OutcomeTimeoutSeconds * float64(time.Second)))
	route := sessionsclient.RouteCallbackResult
	if !t.routeUnserved(sessionID, route) {
		raw, err := t.postProcedure(ctx, sessionID, route, sessionsclient.CallbackResultRequest{Result: result})
		if err == nil {
			_ = raw
			return agents.Answered{SessionID: sessionID, CallbackID: callbackID}, nil
		}
		if routeMissing(err) || statusOf(err) == http.StatusNotImplemented {
			t.rememberUnserved(sessionID, route)
		} else {
			if settled := callbackSettled(err, callbackID); settled != nil {
				return settled, nil
			}
			return nil, publicError(err)
		}
	}
	// The fallback: the control plane's task_result payload, keyed by the callback's id.
	err = retryWithinBudget(ctx, func(ctx context.Context) error {
		_, err := t.sessions.SubmitCallbackResult(ctx, sessionID, callbackID, taskResultOf(callbackID, answer))
		return err
	}, func(err error) (retryKind, error) {
		if sendMessageOutcomeUnknown(err) {
			return retryUnknown, nil
		}
		return retryNone, nil
	}, func() error {
		return unconfirmed(fmt.Sprintf("callback %s", callbackID), callbackID)
	}, true, 0, deadline)
	if err != nil {
		if settled := callbackSettled(err, callbackID); settled != nil {
			return settled, nil
		}
		return nil, publicError(err)
	}
	// /callbacks answers before the resolution, so wait until the Session shows it.
	if err := t.waitUntilNotListed(ctx, sessionID, callbackID, deadline); err != nil {
		return nil, err
	}
	return agents.Answered{SessionID: sessionID, CallbackID: callbackID}, nil
}

// waitUntilNotListed waits until the Session's projection shows the callback resolved, or, on a control plane
// without the retained resolution, until its open callbacks list no longer names it (Python
// _wait_for_projection and _wait_until_not_listed). The wait shares the answer's outcome budget.
func (t *Transport) waitUntilNotListed(ctx context.Context, sessionID, callbackID string, deadline time.Time) error {
	delay := time.Duration(retryInitialSeconds * float64(time.Second))
	for {
		projection, err := t.readCurrentProjection(ctx)
		if err == nil && projection.rendered.ResolvedCallbackIDs[callbackID] {
			return nil
		}
		if err != nil && !isTransientReadFailure(err) {
			return err
		}
		if !t.noCallbacksTree {
			tree, err := t.sessions.ReadSessionCallbacks(ctx, sessionID)
			if err != nil {
				if routeMissing(err) {
					t.mu.Lock()
					t.noCallbacksTree = true
					t.mu.Unlock()
					return nil
				}
				if !isTransientReadFailure(err) {
					return err
				}
			} else {
				listed := false
				for _, item := range tree.Callbacks {
					var callback struct {
						ID string `json:"id"`
					}
					_ = json.Unmarshal(item.Callback, &callback)
					if callback.ID == callbackID {
						listed = true
					}
				}
				if !listed {
					return nil
				}
			}
		} else {
			return nil
		}
		if !time.Now().Before(deadline) {
			return unconfirmed(fmt.Sprintf("callback %s", callbackID), callbackID)
		}
		if err := sleepContext(ctx, delay); err != nil {
			return err
		}
		delay = time.Duration(min(delay.Seconds()*2, retryMaxSeconds) * float64(time.Second))
	}
}

// isTransientReadFailure reports whether a failed read is worth reading again for: a busy 429, a 5xx, or a
// lost connection (Python _is_transient_read_failure).
func isTransientReadFailure(err error) bool {
	if statusOf(err) == http.StatusTooManyRequests || statusOf(err) >= 500 {
		return true
	}
	var timeout *vibehttp.TimeoutError
	var transport *vibehttp.TransportError
	return errors.As(err, &timeout) || errors.As(err, &transport)
}

// Callback returns an open callback of the session tree, or false (Python app_server/callbacks/tree, read from
// the projection).
func (t *Transport) Callback(ctx context.Context, sessionID, callbackID string) (agents.OpenCallback, bool, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, false, err
	}
	projection, err := t.readCurrentProjection(ctx)
	if err != nil {
		return nil, false, err
	}
	if callback, ok := projection.rendered.ActiveCallbacks[callbackID]; ok {
		if open := openCallbackOf(callback); open != nil {
			return open, true, nil
		}
	}
	// A callback of a subagent: the tree's open callbacks list them.
	tree, err := t.sessions.ReadSessionCallbacks(ctx, sessionID)
	if err != nil {
		if routeMissing(err) {
			return nil, false, nil
		}
		return nil, false, publicError(err)
	}
	if t.deployment.ContentKey != nil {
		if tree, err = OpenedCallbacksTree(t.deployment.ContentKey, tree); err != nil {
			return nil, false, err
		}
	}
	for _, item := range tree.Callbacks {
		var callback map[string]any
		if json.Unmarshal(item.Callback, &callback) != nil {
			continue
		}
		if stringValue(callback["id"]) == callbackID {
			if open := openCallbackOf(callback); open != nil {
				return open, true, nil
			}
		}
	}
	return nil, false, nil
}

// callbackResultOf is the Harness CallbackResult the callback/result route takes.
func callbackResultOf(callbackID string, answer any) (json.RawMessage, error) {
	switch a := answer.(type) {
	case agents.AllowApproval, agents.DenyApproval:
		output, err := json.Marshal(a)
		if err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		return json.Marshal(map[string]any{"callbackId": callbackID, "output": json.RawMessage(output)})
	case agents.SignInAnswer:
		output, err := json.Marshal(map[string]any{"connected": a.Connected, "denied": a.Denied})
		if err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		return json.Marshal(map[string]any{"callbackId": callbackID, "output": json.RawMessage(output)})
	}
	// A client tool's answer: the Harness CallbackResult, with the blocks the model sees and the error.
	if result, ok := answer.(agents.ToolResult); ok {
		body := map[string]any{"callbackId": callbackID, "isError": result.IsError}
		if result.StructuredContent != nil {
			body["output"] = result.StructuredContent
		}
		if result.Content != nil {
			blocks, err := json.Marshal(result.Content)
			if err != nil {
				return nil, agents.NewSdkError(err.Error())
			}
			body["content"] = json.RawMessage(blocks)
		}
		return json.Marshal(body)
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	return json.Marshal(map[string]any{"callbackId": callbackID, "output": encoded})
}

// taskResultOf is the control plane's task_result payload for /callbacks (Python CallbackResultPayload).
func taskResultOf(callbackID string, answer any) json.RawMessage {
	var value any
	switch a := answer.(type) {
	case agents.SignInAnswer:
		value = map[string]any{"connected": a.Connected, "denied": a.Denied}
	default:
		value = a
	}
	encoded, _ := json.Marshal(value)
	if string(encoded) == "null" {
		encoded = []byte("{}")
	}
	payload, _ := json.Marshal(map[string]any{"type": "task_result", "payload": map[string]any{
		"task_id": callbackID,
		"result": map[string]any{"id": callbackID, "input": map[string]any{},
			"output": map[string]any{"status": "completed", "value": json.RawMessage(encoded)}, "history": []any{}}}})
	return payload
}

// callbackSettled is the outcome for an answer the control plane refused because the callback is no longer
// open (Python _callback_refusal): a 404 that is not a missing route, or a 410.
func callbackSettled(err error, callbackID string) agents.AnswerOutcome {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	if apiErr.StatusCode == http.StatusGone || (apiErr.StatusCode == http.StatusNotFound && !routeMissing(err)) {
		return agents.AlreadySettled{SessionID: "", CallbackID: callbackID}
	}
	return nil
}

// postProcedure calls a Session protocol route (Python SessionsClient._post_procedure). The must-understand
// header goes empty: a control plane that reads it drops a field it does not know instead of refusing the call.
func (t *Transport) postProcedure(ctx context.Context, sessionID string, route sessionsclient.ProcedureRoute, body any) (json.RawMessage, error) {
	raw, err := t.sessions.PostProcedure(ctx, sessionID, route, body)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// routeUnserved reports whether a Session answered this route 501 or a bare 404, so later calls go straight to
// the fallback.
func (t *Transport) routeUnserved(sessionID string, route sessionsclient.ProcedureRoute) bool {
	t.deployment.mu.Lock()
	defer t.deployment.mu.Unlock()
	return t.deployment.unservedRoutes[unservedRoute{sessionID: sessionID, route: route}]
}

func (t *Transport) rememberUnserved(sessionID string, route sessionsclient.ProcedureRoute) {
	t.deployment.mu.Lock()
	defer t.deployment.mu.Unlock()
	t.deployment.unservedRoutes[unservedRoute{sessionID: sessionID, route: route}] = true
}

// statusOf is the HTTP status of an error answer, or 0.
func statusOf(err error) int {
	status, _ := statusAndDetail(err)
	return status
}
