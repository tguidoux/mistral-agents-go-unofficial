package tests

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
)

var errLost = errors.New("lost")

type fakeResource struct {
	current, readyGen int
	replaces          bool
	workspace         string
	log               []any
	keepOnLoss        bool
}

func (r *fakeResource) EnsureReady(context.Context) error {
	r.log = append(r.log, "ensure_ready")
	if r.current == 0 {
		r.current = r.readyGen
	}
	return nil
}
func (r *fakeResource) CurrentGeneration() int { return r.current }
func (r *fakeResource) MarkLost(generation int) {
	r.log = append(r.log, []any{"mark_lost", generation})
	if !r.keepOnLoss {
		r.current = 0
	}
}
func (r *fakeResource) ReplacesOnLoss() bool { return r.replaces }
func (r *fakeResource) Workspace() string    { return r.workspace }

func newResource(generation int) *fakeResource {
	return &fakeResource{current: generation, readyGen: 1, replaces: true, workspace: "/w", log: []any{}}
}

func access(r *fakeResource, prepare func(context.Context) error) *worker.SessionSandboxAccess {
	return worker.NewSessionSandboxAccess(r, prepare, func(generation int, propagate bool) (worker.SandboxConnection, error) {
		return worker.SandboxConnection{Generation: generation, PropagateSandboxLoss: propagate}, nil
	}, func(err error) bool { return errors.Is(err, errLost) })
}

func conn(c worker.SandboxConnection, ok bool) any {
	if !ok {
		return nil
	}
	return map[string]any{"generation": c.Generation, "propagate": c.PropagateSandboxLoss}
}

func TestSessionSandboxAccessMatchesPython(t *testing.T) {
	ctx := context.Background()
	var out []any
	r := newResource(0)
	c, err := access(r, nil).Connect(ctx)
	require.NoError(t, err)
	out = append(out, []any{"connect_new", conn(c, true), r.log})
	r = newResource(0)
	c, ok, err := access(r, nil).ConnectExisting(ctx)
	require.NoError(t, err)
	out = append(out, []any{"existing_none", conn(c, ok), r.log})
	r = newResource(2)
	c, ok, err = access(r, nil).ConnectExisting(ctx)
	require.NoError(t, err)
	out = append(out, []any{"existing", conn(c, ok), r.log})
	r = newResource(1)
	prepared := 0
	c, err = access(r, func(context.Context) error {
		prepared++
		if prepared == 1 {
			r.current = 2
		}
		return nil
	}).Connect(ctx)
	require.NoError(t, err)
	out = append(out, []any{"race", conn(c, true), prepared, r.log})
	r = newResource(3)
	c, ok, err = access(r, func(context.Context) error { return errLost }).ConnectExisting(ctx)
	require.NoError(t, err)
	out = append(out, []any{"lost_none", conn(c, ok), r.log})
	r = newResource(3)
	r.keepOnLoss = true
	c, ok, err = access(r, func(context.Context) error { return errLost }).ConnectExisting(ctx)
	require.NoError(t, err)
	out = append(out, []any{"lost_borrowed", conn(c, ok), r.log})
	r = newResource(4)
	c, ok, err = access(r, func(context.Context) error {
		return &worker.SandboxPreparationError{Err: errors.New("x")}
	}).ConnectExisting(ctx)
	require.NoError(t, err)
	out = append(out, []any{"prep_error", conn(c, ok), r.log})
	r = newResource(5)
	_, _, err = access(r, func(context.Context) error { return errors.New("boom") }).ConnectExisting(ctx)
	require.Error(t, err)
	out = append(out, []any{"other", "raised", r.log})
	deferred, err := access(newResource(0), nil).Deferred()
	require.NoError(t, err)
	out = append(out, []any{"deferred", map[string]any{"type": deferred.Type, "workspace": deferred.Workspace,
		"propagate_sandbox_loss": deferred.PropagateSandboxLoss}})
	noWorkspace := newResource(0)
	noWorkspace.workspace = ""
	_, err = access(noWorkspace, nil).Deferred()
	out = append(out, []any{"no_ws", err.Error()})
	got, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, sandboxAccessOracle, string(got))
}
