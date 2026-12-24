package agents

import (
	"encoding/hex"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The checks every transport makes before it sends an answer to a callback (Python sdk/client/approvals.py
// refuse_keep_open, check_callback_id and _given_result), so the local and the remote transports refuse the same
// answers with the same errors.

// CanonicalCallbackID is callbackID in the canonical UUID form hosts name callbacks by (lower case, hyphens, no
// braces or urn:uuid: prefix), as Python str(uuid.UUID(callback_id)). It returns an SdkError when callbackID is
// not a UUID.
func CanonicalCallbackID(callbackID string) (string, error) {
	digits := strings.ToLower(strings.TrimSpace(callbackID))
	digits = strings.TrimPrefix(digits, "urn:")
	digits = strings.TrimPrefix(digits, "uuid:")
	digits = strings.TrimSuffix(strings.TrimPrefix(digits, "{"), "}")
	digits = strings.ReplaceAll(digits, "-", "")
	if len(digits) != 32 {
		return "", sdkErrorf("A callback id is a UUID, not %s", pyfmt.Repr(callbackID))
	}
	if _, err := hex.DecodeString(digits); err != nil {
		return "", sdkErrorf("A callback id is a UUID, not %s", pyfmt.Repr(callbackID))
	}
	return digits[0:8] + "-" + digits[8:12] + "-" + digits[12:16] + "-" + digits[16:20] + "-" + digits[20:32], nil
}

// RefuseKeepOpen returns an SdkError when answer is KeepCallbackOpen: a handler's return, never an answer.
func RefuseKeepOpen(answer any) error {
	if _, ok := answer.(KeepCallbackOpen); ok {
		return NewSdkError("turn.answer answers the callback: agents.KeepCallbackOpen() is what a handler " +
			"returns to leave it open. To leave it open here, do not answer it")
	}
	return nil
}

// CheckCallbackAnswer checks that answer is an answer of open's kind (Python _given_result): AllowApproval or
// DenyApproval for an approval, never allowed for the session when a hook asked; a SignInAnswer that names each
// source the sign-in asks for; a tool result for a client tool call of the caller's own tools. It returns an
// SdkError otherwise; nothing is sent.
func CheckCallbackAnswer(open OpenCallback, answer any) error {
	if err := RefuseKeepOpen(answer); err != nil {
		return err
	}
	switch callback := open.(type) {
	case OpenApproval:
		switch a := answer.(type) {
		case AllowApproval:
			if err := a.Validate(); err != nil {
				return err
			}
			if a.Scope == ApprovalScopeSession && callback.Request.Hook != nil {
				return NewSdkError("a hook's approval cannot be allowed for the whole session: answer it with " +
					"AllowApproval{} (scope once)")
			}
			return nil
		case DenyApproval:
			return a.Validate()
		}
		return sdkErrorf("approval %s takes AllowApproval or DenyApproval, not %T", callback.ID, answer)
	case OpenSignIn:
		a, ok := answer.(SignInAnswer)
		if !ok {
			return sdkErrorf("sign-in %s takes a SignInAnswer, not %T", callback.ID, answer)
		}
		return a.CheckAnswers(callback.ID, callback.Requests)
	case OpenClientToolCall:
		namespace, _, _ := strings.Cut(callback.Call.Name, ".")
		if IsReservedNamespace(namespace) {
			return sdkErrorf("Callback %s is a call of %s, a tool the host provides: turn.answer answers "+
				"approvals, sign-ins and your own client tools' calls", callback.ID, callback.Call.Name)
		}
		if _, err := toToolOutcome(answer); err != nil {
			return NewSdkError("the answer to client tool call " + callback.ID + " is not a tool result: " + err.Error())
		}
		return nil
	}
	return sdkErrorf("callback %s is not an approval, a sign-in or a client tool call", open.Header().ID)
}
