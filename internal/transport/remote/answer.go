package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// Answer answers a callback with an ApprovalAnswer, a SignInAnswer or a client tool's ToolResult (Python
// approvals.py answer_callback and remote.py _answer_callback). It reads the session first: a callback open
// nowhere is AlreadySettled when the session resolved it, else NotFound, and nothing is sent; an answer that does
// not fit the callback's kind is refused before it is sent. It answers on the Session protocol route
// callback/result, and falls back to /callbacks on a control plane without the route.
func (t *Transport) Answer(ctx context.Context, sessionID, callbackID string, answer any) (agents.AnswerOutcome, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	if err := agents.RefuseKeepOpen(answer); err != nil {
		return nil, err
	}
	callbackID, err := agents.CanonicalCallbackID(callbackID)
	if err != nil {
		return nil, err
	}
	open, found, err := t.Callback(ctx, sessionID, callbackID)
	if err != nil {
		return nil, err
	}
	if !found {
		projection, err := t.readCurrentProjection(ctx)
		if err != nil {
			return nil, err
		}
		if projection.rendered.ResolvedCallbackIDs[callbackID] {
			return agents.AlreadySettled{SessionID: sessionID, CallbackID: callbackID}, nil
		}
		return agents.NotFound{SessionID: sessionID, CallbackID: callbackID}, nil
	}
	if err := agents.CheckCallbackAnswer(open, answer); err != nil {
		return nil, err
	}
	// A subagent's callback is answered on the subagent's own session.
	owner := open.Header().SessionID
	if owner == "" {
		owner = sessionID
	}
	settled, err := t.sendAnswer(ctx, owner, callbackID, answer)
	if err != nil {
		return nil, err
	}
	if settled {
		return agents.AlreadySettled{SessionID: owner, CallbackID: callbackID}, nil
	}
	answered := agents.Answered{SessionID: owner, CallbackID: callbackID}
	if approval, ok := answer.(agents.ApprovalAnswer); ok {
		answered.Answer = approval
	}
	return answered, nil
}

// sendAnswer sends the answer to an open callback, and reports whether the control plane found it settled.
func (t *Transport) sendAnswer(ctx context.Context, sessionID, callbackID string, answer any) (bool, error) {
	result, err := callbackResultOf(callbackID, answer)
	if err != nil {
		return false, err
	}
	if t.deployment.ContentKey != nil {
		// An encrypted Session takes a sealed answer (Python EncryptedCallbackResult).
		sealed, err := t.deployment.ContentKey.Seal(json.RawMessage(result))
		if err != nil {
			return false, err
		}
		sealedBytes, _ := json.Marshal(sealed)
		result, _ = json.Marshal(map[string]any{"callback_id": callbackID, "encrypted": json.RawMessage(sealedBytes)})
	}
	deadline := time.Now().Add(time.Duration(OutcomeTimeoutSeconds * float64(time.Second)))
	route := sessionsclient.RouteCallbackResult
	if !t.routeUnserved(sessionID, route) {
		_, err := t.postProcedure(ctx, sessionID, route, sessionsclient.CallbackResultRequest{Result: result})
		if err == nil {
			return false, nil
		}
		if !routeMissing(err) && statusOf(err) != http.StatusNotImplemented {
			return t.answerRefusal(ctx, err, callbackID)
		}
		t.rememberUnserved(sessionID, route)
	}
	if t.deployment.ContentKey != nil {
		// /callbacks reads the plain answer: every Agents API that runs encrypted Sessions serves
		// callback/result, so this one runs none.
		return false, agents.NewSdkError("This Agents API cannot take a sealed callback answer: upgrade the Agents API")
	}
	// A subagent's Session has its root's protocol, so checking the bound Session covers it.
	if err := t.requireSessionV1(ctx); err != nil {
		return false, err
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
		return t.answerRefusal(ctx, err, callbackID)
	}
	// /callbacks answers before the resolution, so wait until the Session shows it.
	if err := t.waitUntilNotListed(ctx, sessionID, callbackID, deadline); err != nil {
		return false, publicError(err)
	}
	return false, nil
}

// answerRefusal types an answer the control plane refused (Python _callback_refusal): settled reports a callback
// no longer open, unless the 404 was for a Session the control plane does not know.
func (t *Transport) answerRefusal(ctx context.Context, err error, callbackID string) (bool, error) {
	refusal := callbackRefusal(err, callbackID)
	var settled *agents.SessionCallbackSettledError
	if errors.As(refusal, &settled) {
		if statusOf(err) == http.StatusNotFound {
			var notFound *agents.SessionNotFoundError
			if _, readErr := t.readBoundSession(ctx); errors.As(readErr, &notFound) {
				return false, readErr
			}
		}
		return true, nil
	}
	if refusal != nil {
		return false, refusal
	}
	return false, publicError(err)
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
		if err := retry.Sleep(ctx, delay); err != nil {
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
