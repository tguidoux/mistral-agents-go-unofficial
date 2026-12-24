package tests

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

func newClock(lifetimeDeadline, idleLimit, releaseAfter int64) *worker.SessionLimitClock {
	return &worker.SessionLimitClock{LifetimeDeadlineUnixMs: lifetimeDeadline, IdleLimitMs: idleLimit,
		SandboxReleaseAfterIdleMs: releaseAfter}
}

func TestSessionLimitClockReportsTheIdleLimitFromWhenTheSessionBecameIdle(t *testing.T) {
	clock := newClock(1_000_000, 60_000, 0)
	event, wait := clock.Next(1000, true, true, "")
	assert.Empty(t, event)
	require.NotNil(t, clock.IdleSinceUnixMs)
	assert.EqualValues(t, 1000, *clock.IdleSinceUnixMs)
	assert.Equal(t, 60*time.Second, wait, "the next look is at the idle deadline")
	event, _ = clock.Next(61_000, true, true, "")
	assert.Equal(t, sessionworkflow.LimitIdle, string(event))
}

func TestSessionLimitClockKeepsCountingWhileATurnRuns(t *testing.T) {
	clock := newClock(1_000_000, 60_000, 0)
	_, _ = clock.Next(1000, true, true, "")
	// A Turn runs: the Session is busy, and the idle clock restarts once it is idle again.
	_, _ = clock.Next(2000, false, false, "")
	assert.Nil(t, clock.IdleSinceUnixMs, "a busy Session has no idle start")
	_, _ = clock.Next(5000, true, true, "")
	require.NotNil(t, clock.IdleSinceUnixMs)
	assert.EqualValues(t, 5000, *clock.IdleSinceUnixMs, "the idle limit counts from when the Session became idle again")
}

func TestSessionLimitClockReportsTheLifetimeLimitFirst(t *testing.T) {
	clock := newClock(10_000, 60_000, 0)
	event, _ := clock.Next(10_000, true, true, "")
	assert.Equal(t, sessionworkflow.LimitLifetime, string(event))
	// Before the deadline, the wait ends at it.
	clock = newClock(10_000, 60_000, 0)
	_, wait := clock.Next(4000, true, true, "")
	assert.Equal(t, 6*time.Second, wait)
}

func TestSessionLimitClockReportsSandboxIdleOncePerIdlePeriod(t *testing.T) {
	clock := newClock(1_000_000, 60_000, 30_000)
	event, wait := clock.Next(1000, true, true, "")
	assert.Empty(t, event)
	assert.Equal(t, 30*time.Second, wait, "the sandbox idle point comes before the idle limit")
	event, _ = clock.Next(31_000, true, true, "")
	assert.Equal(t, worker.SandboxIdle, event)
	clock.SandboxIdleActed()
	// Acted on: the same idle period does not report it again, and the next look is the idle limit.
	event, wait = clock.Next(31_000, true, true, "")
	assert.Empty(t, event)
	assert.Equal(t, 30*time.Second, wait)
	// A new idle period has a sandbox idle point again, counted from when the Session became idle again.
	_, _ = clock.Next(32_000, false, false, "")
	event, _ = clock.Next(40_000, true, true, "")
	assert.Empty(t, event, "the new period has not reached its sandbox idle point yet")
	event, _ = clock.Next(70_000, true, true, "")
	assert.Equal(t, worker.SandboxIdle, event)
}

func TestSessionLimitClockCountsTheSandboxIdleFromWhenTheSandboxBecameUnused(t *testing.T) {
	clock := newClock(1_000_000, 600_000, 30_000)
	// The Session is idle but a callback holds its sandbox: the free clock does not start.
	_, _ = clock.Next(1000, true, false, "")
	assert.Nil(t, clock.FreeSinceUnixMs)
	_, wait := clock.Next(5000, true, true, "")
	require.NotNil(t, clock.FreeSinceUnixMs)
	assert.EqualValues(t, 5000, *clock.FreeSinceUnixMs)
	assert.Equal(t, 30*time.Second, wait)
	event, _ := clock.Next(35_000, true, true, "")
	assert.Equal(t, worker.SandboxIdle, event)
}

func TestSessionLimitClockNeverReleasesTheSandboxWhenUnset(t *testing.T) {
	clock := newClock(1_000_000, 60_000, 0)
	event, wait := clock.Next(1000, true, true, "")
	assert.Empty(t, event)
	assert.Equal(t, 60*time.Second, wait, "only the idle limit is a deadline")
	assert.Nil(t, clock.FreeSinceUnixMs)
}

func TestSessionLimitClockReportsAnOutsideStopAtOnce(t *testing.T) {
	clock := newClock(1_000_000, 60_000, 0)
	event, wait := clock.Next(1000, true, true, sessionworkflow.LimitLifetime)
	assert.Equal(t, sessionworkflow.LimitLifetime, string(event))
	assert.Equal(t, time.Duration(0), wait)
}

func TestSessionIsIdleOnlyWhenEveryUnfinishedActionWaitsOnACallback(t *testing.T) {
	assert.True(t, worker.SessionIsIdle(false, nil, nil), "no Turn runs")
	assert.False(t, worker.SessionIsIdle(true, nil, nil), "a Turn runs and nothing waits: the model or a tool works")
	assert.True(t, worker.SessionIsIdle(true, map[string]bool{"a": true}, map[string]bool{"a": true}),
		"every unfinished action waits for an answer")
	assert.False(t, worker.SessionIsIdle(true, map[string]bool{"a": true, "b": true}, map[string]bool{"a": true}),
		"one action still running keeps the Session busy")
}

// fakeDriver is a TurnDriver that records what the Workflow asks of it and answers from a script.
type fakeDriver struct {
	mu       sync.Mutex
	released []string
	opened   []string
	closed   []string
}

func (d *fakeDriver) record(list *[]string, value string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	*list = append(*list, value)
}

func (d *fakeDriver) Open(_ context.Context, open worker.OpenRequest) (worker.OpenResult, error) {
	d.record(&d.opened, open.SessionID)
	return worker.OpenResult{SessionID: open.SessionID}, nil
}
func (d *fakeDriver) StartTurn(_ context.Context, request worker.RunTurnRequest) (string, error) {
	return request.TurnID, nil
}
func (d *fakeDriver) PollTurn(_ context.Context, _, turnID string, _ int64, _ time.Duration) (worker.TurnPoll, error) {
	return worker.TurnPoll{TurnID: turnID, Ended: true, Termination: &harness.Termination{Outcome: harness.OutcomeCompleted}}, nil
}
func (d *fakeDriver) Steer(context.Context, string, string, harness.Content, []harness.Content) (bool, string, error) {
	return true, "", nil
}
func (d *fakeDriver) Interrupt(context.Context, string, string) (bool, string, error) {
	return true, "", nil
}
func (d *fakeDriver) Answer(context.Context, string, string, harness.CallbackAnswer) (string, error) {
	return harness.AnswerAnswered, nil
}
func (d *fakeDriver) UpsertInstructions(context.Context, string, string, string, string) error {
	return nil
}
func (d *fakeDriver) DeleteInstructions(context.Context, string, string, string) error { return nil }
func (d *fakeDriver) Cancel(context.Context, string) error                             { return nil }
func (d *fakeDriver) State(context.Context, string) (json.RawMessage, error)           { return nil, nil }
func (d *fakeDriver) ReleaseSandbox(_ context.Context, sessionID string) error {
	d.record(&d.released, sessionID)
	return nil
}
func (d *fakeDriver) Close(_ context.Context, sessionID string) error {
	d.record(&d.closed, sessionID)
	return nil
}

// TestSessionWorkflowReleasesItsSandboxAfterIdleAndKeepsServing runs a Session whose sandbox frees after a
// short idle time: the Workflow releases the sandbox at that point and the Session goes on until it is stopped.
func TestSessionWorkflowReleasesItsSandboxAfterIdleAndKeepsServing(t *testing.T) {
	agent, _ := scriptedAgent(t, agentstesting.Reply("done"))
	driver := &fakeDriver{}
	env := newEnv(t, worker.Options{Agent: agent, TurnDriver: driver, IdleTimeoutSeconds: 3600,
		SandboxReleaseAfterIdleSeconds: 10})
	stopped := false
	env.RegisterDelayedCallback(func() {
		driver.mu.Lock()
		stopped = len(driver.released) > 0
		driver.mu.Unlock()
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 20*time.Second)
	var output sessionworkflow.SessionWorkflowOutput
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, env.GetWorkflowResult(&output))
	assert.True(t, stopped, "the sandbox was released before the Session was stopped")
	driver.mu.Lock()
	defer driver.mu.Unlock()
	assert.Equal(t, []string{"11111111-1111-4111-8111-111111111111"}, driver.released)
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	assert.Nil(t, output.EndCause, "the Session was stopped, not ended at a limit")
}
