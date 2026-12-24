package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

type checkpointDriver struct {
	id, restored string
	fail         bool
	calls        []any
	n            int
}

func (d *checkpointDriver) SandboxID() string    { return d.id }
func (d *checkpointDriver) RestoredFrom() string { return d.restored }
func (d *checkpointDriver) Checkpoint(_ context.Context, key, sessionID string, generation int) (string, error) {
	d.calls = append(d.calls, []any{"checkpoint", key, sessionID, generation})
	if d.fail {
		return "", errors.New("x")
	}
	d.n++
	return fmt.Sprint("cp", d.n), nil
}
func (d *checkpointDriver) Pause(context.Context) (string, error) {
	d.calls = append(d.calls, []any{"pause"})
	return "paused-cp", nil
}
func (d *checkpointDriver) Resume(context.Context) error {
	d.calls = append(d.calls, []any{"resume"})
	return nil
}

func calls(d *checkpointDriver) []any { return append([]any{}, d.calls...) }

func notice(n string) any {
	if n == "" {
		return nil
	}
	return n
}

func TestSandboxCheckpointsMatchPython(t *testing.T) {
	ctx := context.Background()
	params := sessionworkflow.SessionWorkflowStartInput{SessionID: "55555555-5555-4555-8555-555555555555"}
	yes, no := func() bool { return true }, func() bool { return false }
	var out []any
	durability, err := worker.CheckpointsFactory(params, nil, nil, "chain")
	require.NoError(t, err)
	c := durability.(*worker.SandboxCheckpoints)
	d := &checkpointDriver{id: "sb1"}
	require.NoError(t, c.Provision(ctx, d))
	out = append(out, []any{"prov", c.Continuation()})
	require.NoError(t, c.Checkpoint(ctx, yes))
	out = append(out, []any{"noop", c.Continuation(), calls(d)})
	c.Activity()
	c.Activity()
	require.NoError(t, c.Checkpoint(ctx, no))
	out = append(out, []any{"busy", c.Continuation()})
	require.NoError(t, c.Checkpoint(ctx, yes))
	out = append(out, []any{"saved", c.Continuation(), calls(d)})
	c.Activity()
	paused, err := c.BeforeRelease(ctx, no)
	require.NoError(t, err)
	out = append(out, []any{"release", paused, c.Continuation(), calls(d)})
	c.Activity()
	c.Lost()
	out = append(out, []any{"lost", c.Continuation(), notice(c.RestoreFrom()), notice(c.Notice())})
	require.NoError(t, c.Provision(ctx, &checkpointDriver{id: "sb2", restored: "paused-cp"}))
	out = append(out, []any{"restored", c.Continuation()})
	c.NoticeDelivered("other")
	c.NoticeDelivered(c.Notice())
	out = append(out, []any{"delivered", c.Continuation()})
	durability, err = worker.CheckpointsFactory(params, nil, c.Continuation(), "chain")
	require.NoError(t, err)
	durability.Lost()
	out = append(out, []any{"lost2", durability.Continuation()})
	require.NoError(t, durability.Provision(ctx, &checkpointDriver{id: "sb3"}))
	out = append(out, []any{"failed", durability.Continuation()})
	empty, err := worker.CheckpointsFactory(params, nil, nil, "chain")
	require.NoError(t, err)
	empty.Lost()
	out = append(out, []any{"empty", empty.Continuation(), notice(empty.RestoreFrom())})
	failing := &checkpointDriver{id: "sb4", fail: true}
	c4, err := worker.CheckpointsFactory(params, nil, nil, "c")
	require.NoError(t, err)
	require.NoError(t, c4.Provision(ctx, failing))
	c4.Activity()
	require.NoError(t, c4.Checkpoint(ctx, yes), "a failed checkpoint is logged, never raised")
	out = append(out, []any{"fail", c4.Continuation(), calls(failing)})
	got, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, sandboxLifecycleOracle, string(got))
}
