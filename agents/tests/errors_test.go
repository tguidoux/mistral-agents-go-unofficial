package tests

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

func TestEveryErrorMatchesErrAgents(t *testing.T) {
	cursor := "c1"
	all := []error{
		agents.NewSdkError("x"),
		agents.NewInvalidCursorError("x", &cursor),
		agents.NewUnsupportedAgentFeatureError("f", "r"),
		agents.NewLegacySessionError("s"),
		agents.NewSessionNotFoundError("s", ""),
		agents.NewSessionBusyError("busy", 0),
		agents.NewSessionIdempotencyConflictError("k"),
		agents.NewSessionMessageRejectedError("m", "upload_expired", ""),
		agents.NewSessionInstructionsRejectedError("m", ""),
		agents.NewSessionTerminatedError("m"),
		agents.NewUnsupportedSessionProcedureError("m", "b", "r"),
		agents.NewMistralConnectorNotFoundError("gmail"),
		agents.NewSessionInUseError("s"),
		agents.NewSessionConfigMismatchError("s"),
		agents.NewTurnNotFoundError("s", "t"),
		agents.NewClientToolAnswerError("c", "s", "t", errors.New("send")),
		agents.NewRemoteAgentDeploymentNotFoundError("gone"),
		agents.NewOutcomeUnknownError("m", "k"),
		agents.NewSessionStartupTimeoutError("s", time.Second),
		agents.NewObservationLost("s", nil),
		agents.NewAPIStatusError("m", 418, nil, nil),
		agents.NewAPIConnectionError("m", nil),
		agents.NewAPITimeoutError("m", nil),
	}
	for _, err := range all {
		assert.ErrorIs(t, err, agents.ErrAgents, "%T", err)
		var base *agents.AgentsError
		assert.True(t, errors.As(err, &base), "%T", err)
	}
}

func TestErrorHierarchyMirrorsPython(t *testing.T) {
	legacy := agents.NewLegacySessionError("s1")
	var unsupported *agents.UnsupportedAgentFeatureError
	require.ErrorAs(t, legacy, &unsupported)
	assert.Equal(t, "legacy task protocol", unsupported.Feature)
	assert.ErrorIs(t, legacy, agents.ErrSdk)
	assert.ErrorIs(t, legacy, agents.ErrUnsupportedAgentFeature)
	assert.Equal(t, "Session s1 uses the legacy task protocol. This SDK reads Session v1 sessions only. "+
		"Start a new session.", legacy.Error())

	timeout := agents.NewSessionStartupTimeoutError("s1", 2500*time.Millisecond)
	var outcome *agents.OutcomeUnknownError
	require.ErrorAs(t, timeout, &outcome)
	assert.ErrorIs(t, timeout, agents.ErrOutcomeUnknown)
	assert.NotErrorIs(t, timeout, agents.ErrSdk)
	assert.Equal(t, "Session s1 was created, but readiness was not observed within 2.5 seconds; attach again with "+
		"agent.session('s1') instead of starting another", timeout.Error())

	apiTimeout := agents.NewAPITimeoutError("timed out", nil)
	var connection *agents.APIConnectionError
	require.ErrorAs(t, apiTimeout, &connection)
	assert.ErrorIs(t, apiTimeout, agents.ErrAPIConnection)
	assert.NotErrorIs(t, apiTimeout, agents.ErrAPIStatus)

	cursorErr := agents.NewInvalidCursorError("bad", nil)
	var sdk *agents.SdkError
	require.ErrorAs(t, cursorErr, &sdk)
	assert.ErrorIs(t, cursorErr, agents.ErrSdk)

	assert.NotErrorIs(t, agents.NewSessionNotFoundError("s", ""), agents.ErrSdk)
}

func TestAPIStatusErrorPicksTheStatusClass(t *testing.T) {
	header := http.Header{"Retry-After": []string{"7"}}
	err := agents.NewAPIStatusError("slow down", http.StatusTooManyRequests, header, nil)
	var rateLimit *agents.RateLimitError
	require.ErrorAs(t, err, &rateLimit)
	retry, ok := rateLimit.RetryAfter()
	assert.True(t, ok)
	assert.Equal(t, 7*time.Second, retry)
	var status *agents.APIStatusError
	require.ErrorAs(t, err, &status)
	assert.Equal(t, 429, status.StatusCode)
	assert.ErrorIs(t, err, agents.ErrAPIStatus)

	var auth *agents.AuthenticationError
	assert.ErrorAs(t, agents.NewAPIStatusError("", 401, nil, nil), &auth)
	var denied *agents.PermissionDeniedError
	assert.ErrorAs(t, agents.NewAPIStatusError("", 403, nil, nil), &denied)
	var internal *agents.InternalServerError
	assert.ErrorAs(t, agents.NewAPIStatusError("", 503, nil, nil), &internal)
	assert.False(t, errors.As(agents.NewAPIStatusError("", 404, nil, nil), &internal))

	dated := agents.NewAPIStatusError("", 429, http.Header{"Retry-After": []string{"Wed, 21 Oct 2015 07:28:00 GMT"}}, nil)
	require.ErrorAs(t, dated, &rateLimit)
	_, ok = rateLimit.RetryAfter()
	assert.False(t, ok)
}

func TestErrorMessagesMirrorPython(t *testing.T) {
	cursor := "abc"
	assert.Equal(t, "Lost the events of session s1, or its subagents' callbacks, after cursor 'abc'; the session "+
		"keeps running", agents.NewObservationLost("s1", &cursor).Error())
	assert.Equal(t, "Lost the events of session s1, or its subagents' callbacks, after cursor None; the session "+
		"keeps running", agents.NewObservationLost("s1", nil).Error())
	assert.Equal(t, "Session s1 was not found; check the ID and that your API key can read it (gone)",
		agents.NewSessionNotFoundError("s1", "gone").Error())
	assert.Equal(t, "No Mistral connector is named 'gmial'. Did you mean 'gmail'?",
		agents.NewMistralConnectorNotFoundError("gmial", "gmail").Error())
	assert.Equal(t, "Unsupported Agents SDK feature 'user_content': no audio",
		agents.NewUnsupportedAgentFeatureError("user_content", "no audio").Error())

	cause := errors.New("send failed")
	answer := agents.NewClientToolAnswerError("cb", "s", "t", cause)
	assert.ErrorIs(t, answer, cause)
}
