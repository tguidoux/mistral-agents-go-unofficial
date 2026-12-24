package tests

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

// Every public method of the transport returns errors of the SDK: errors.Is(err, agents.ErrAgents) holds when
// the control plane answers what the client cannot read.
func TestEveryPublicMethodReturnsAnAgentsError(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	// From now on, every route answers a body that is not JSON.
	f.on("GET /", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("not json"))
		return true
	})
	f.on("POST /", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		// The receipts the transport reads are not JSON; the routes whose answer it ignores refuse.
		if strings.HasSuffix(r.URL.Path, "/message/send") || strings.HasSuffix(r.URL.Path, "/turn/start") {
			w.WriteHeader(200)
		} else {
			w.WriteHeader(http.StatusTeapot)
		}
		_, _ = w.Write([]byte("not json"))
		return true
	})
	ctx := context.Background()
	content := agents.UserText("hi")
	calls := map[string]func() error{
		"Open":      func() error { return transport.Open(ctx, nil, sessionID) },
		"StartTurn": func() error { _, _, err := transport.StartTurn(ctx, sessionID, content, "k", nil); return err },
		"SendMessage": func() error {
			_, _, err := transport.SendMessage(ctx, sessionID, content, nil, "k")
			return err
		},
		"Steer":     func() error { _, err := transport.Steer(ctx, sessionID, "t1", content); return err },
		"Interrupt": func() error { _, err := transport.Interrupt(ctx, sessionID, "t1"); return err },
		"Cancel":    func() error { return transport.Cancel(ctx, sessionID) },
		"Answer": func() error {
			_, err := transport.Answer(ctx, sessionID, callbackID, agents.DenyApproval{})
			return err
		},
		"Callback":           func() error { _, _, err := transport.Callback(ctx, sessionID, callbackID); return err },
		"UpsertInstructions": func() error { return transport.UpsertInstructions(ctx, sessionID, "k", "v", "i") },
		"DeleteInstructions": func() error { return transport.DeleteInstructions(ctx, sessionID, "k", "i") },
		"ReadTurn":           func() error { _, err := transport.ReadTurn(ctx, sessionID, "t1"); return err },
		"LastTurn":           func() error { _, err := transport.LastTurn(ctx, sessionID); return err },
		"ReadEvents":         func() error { _, _, err := transport.ReadEvents(ctx, sessionID, ""); return err },
		"Subagents":          func() error { _, err := transport.Subagents(ctx, sessionID); return err },
		"SessionInfo":        func() error { _, err := transport.SessionInfo(ctx, sessionID); return err },
		"ListSessions": func() error {
			_, err := transport.ListSessions(ctx, agents.ListSessionsParams{})
			return err
		},
		"History": func() error { _, err := transport.History(ctx, sessionID); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			require.Error(t, err)
			assert.ErrorIs(t, err, agents.ErrAgents, "%T: %v", err, err)
		})
	}
}

func TestSendMessageOnALegacySessionIsLegacySessionError(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"session_protocol": "legacy_task_protocol"})
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 501, map[string]any{"detail": "legacy session"})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	bound := transport.Bind(sessionID)
	_, _, err := bound.SendMessage(context.Background(), sessionID, agents.UserText("hi"), nil, "k")
	var legacy *agents.LegacySessionError
	require.ErrorAs(t, err, &legacy)
	assert.ErrorIs(t, err, agents.ErrUnsupportedAgentFeature)
}

func TestUpsertInstructionsOnALegacySessionIsLegacySessionError(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"session_protocol": "legacy_task_protocol"})
	f.on("POST /sessions/"+sessionID+"/instructions/upsert", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 501, map[string]any{"detail": "legacy session"})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	bound := transport.Bind(sessionID)
	err := bound.UpsertInstructions(context.Background(), sessionID, "k", "v", "i")
	var legacy *agents.LegacySessionError
	require.ErrorAs(t, err, &legacy)
}

// A 410 to a command is a Session that takes no more commands; a 403 child_session_command_refused is a
// command on a subagent's Session (Python command_refusal).
func TestCommandRefusalsAreTyped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		detail any
		check  func(t *testing.T, err error)
	}{
		{"gone", 410, "The Session ended", func(t *testing.T, err error) {
			var terminated *agents.SessionTerminatedError
			require.ErrorAs(t, err, &terminated)
		}},
		{"child", 403, map[string]any{"code": "child_session_command_refused", "message": "subagent"},
			func(t *testing.T, err error) {
				var unsupported *agents.UnsupportedSessionProcedureError
				require.ErrorAs(t, err, &unsupported)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newControlPlane(t)
			f.addSession(sessionID, nil)
			for _, route := range []string{"turn/start", "turn/steer", "turn/interrupt"} {
				f.on("POST /sessions/"+sessionID+"/"+route, func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
					answer(w, tc.status, map[string]any{"detail": tc.detail})
					return true
				})
			}
			transport := openedTransport(t, f)
			ctx := context.Background()
			_, _, err := transport.StartTurn(ctx, sessionID, agents.UserText("hi"), "k", nil)
			tc.check(t, err)
			_, err = transport.Steer(ctx, sessionID, "t1", agents.UserText("hi"))
			tc.check(t, err)
			_, err = transport.Interrupt(ctx, sessionID, "t1")
			tc.check(t, err)
		})
	}
}

// A 422 string to an answer is the Session refusing it: the callback stays open (Python _callback_refusal).
func TestAnswerRejectedByTheSessionIsSessionCallbackRejectedError(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 422, map[string]any{"detail": "the answer is too large"})
		return true
	})
	transport := openedTransport(t, f)
	_, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	var rejected *agents.SessionCallbackRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Contains(t, err.Error(), "the answer is too large")
}

// An encrypted Session's answer is never sent in clear on /callbacks (Python remote.py _answer_callback).
func TestAnEncryptedAnswerRefusesTheCallbacksFallback(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"content_encrypted": true})
	openApproval(f, nil)
	key, _ := remote.NewContentKey(testKey, "")
	d := deployment(t, f)
	d.ContentKey = key
	transport, _ := remote.NewTransport(d)
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 501, map[string]any{"detail": "Not implemented"})
		return true
	})
	fallback := false
	f.on("POST /sessions/"+sessionID+"/callbacks/", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		fallback = true
		answer(w, 200, map[string]any{})
		return true
	})
	_, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
	assert.True(t, strings.Contains(err.Error(), "sealed callback answer"), err.Error())
	assert.False(t, fallback, "the plain answer is never sent")
}

// openApproval adds the callback_opened frame of an approval of the bound session.
func openApproval(f *fakeControlPlane, hook *string) {
	callback := map[string]any{"id": callbackID, "kind": "approval", "sessionId": sessionID, "turnId": "t1",
		"title": "Allow?", "name": "client.lookup", "toolId": "client.lookup"}
	if hook != nil {
		callback["hook"] = *hook
	}
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{"type": "callback_opened",
		"callback": callback}})
}

func countPosts(f *fakeControlPlane, suffix string) int {
	n := 0
	for _, rec := range f.sent() {
		if rec.method == "POST" && strings.HasSuffix(rec.path, suffix) {
			n++
		}
	}
	return n
}

func TestAnswerOfAnUnknownCallbackIsNotFoundAndSendsNothing(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	outcome, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	assert.Equal(t, agents.NotFound{SessionID: sessionID, CallbackID: callbackID}, outcome)
	assert.Zero(t, countPosts(f, "/callback/result"))
}

func TestAnswerOfAResolvedCallbackIsAlreadySettled(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{"type": "callback_resolved",
		"callback_id": callbackID}})
	transport := openedTransport(t, f)
	outcome, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	assert.Equal(t, agents.AlreadySettled{SessionID: sessionID, CallbackID: callbackID}, outcome)
	assert.Zero(t, countPosts(f, "/callback/result"))
}

func TestAnswerChecksTheCallbackKindBeforeSending(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	hook := "guard"
	openApproval(f, &hook)
	transport := openedTransport(t, f)
	for _, answer := range []any{agents.SignInAnswer{}, agents.AllowApproval{Scope: agents.ApprovalScopeSession}} {
		_, err := transport.Answer(context.Background(), sessionID, callbackID, answer)
		var sdk *agents.SdkError
		require.ErrorAs(t, err, &sdk, "%T", answer)
	}
	assert.Zero(t, countPosts(f, "/callback/result"))
}

func TestAnswerOfAnOpenApprovalNamesTheAnswerAndTheSession(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	var body map[string]any
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		answer(w, 200, map[string]any{"last_event_id": "seq-2"})
		return true
	})
	transport := openedTransport(t, f)
	// Any UUID form names the callback: it is sent in its canonical form.
	given := "{" + strings.ToUpper(callbackID) + "}"
	outcome, err := transport.Answer(context.Background(), sessionID, given, agents.DenyApproval{})
	require.NoError(t, err)
	assert.Equal(t, agents.Answered{SessionID: sessionID, CallbackID: callbackID, Answer: agents.DenyApproval{}}, outcome)
	assert.Equal(t, callbackID, body["result"].(map[string]any)["callbackId"])
}

func TestAnswerSettledOnTheRouteNamesTheSession(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 410, map[string]any{"detail": "Callback is no longer open"})
		return true
	})
	transport := openedTransport(t, f)
	outcome, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	assert.Equal(t, agents.AlreadySettled{SessionID: sessionID, CallbackID: callbackID}, outcome)
}
