package tests

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// countingSandbox is a sandbox host that counts its stops.
type countingSandbox struct{ stops atomic.Int64 }

func (s *countingSandbox) Stop(context.Context) error {
	s.stops.Add(1)
	return nil
}

// TestHarnessTurnDriverCloseForgetsTheSessionAndStopsItsSandbox closes a Session the driver opened: its
// sandbox stops and the runtime no longer holds it.
func TestHarnessTurnDriverCloseForgetsTheSessionAndStopsItsSandbox(t *testing.T) {
	sandbox := &countingSandbox{}
	cfg := &harness.AgentConfig{Name: "a", Model: "m", Provider: agentsinternal.ScriptedProvider(agentstesting.NewScriptedModel()), Sandbox: sandbox}
	driver := worker.NewHarnessTurnDriver()
	ctx := context.Background()
	opened, err := driver.Open(ctx, worker.OpenRequest{SessionID: "s", Config: cfg})
	require.NoError(t, err)

	require.NoError(t, driver.Close(ctx, opened.SessionID))
	assert.Equal(t, int64(1), sandbox.stops.Load(), "the sandbox stops with the Session")
	_, err = driver.State(ctx, opened.SessionID)
	require.Error(t, err, "the runtime no longer holds the Session")
	assert.Equal(t, harness.ErrSessionNotFound, harness.AsError(err).Code)

	// Closing twice is harmless.
	require.NoError(t, driver.Close(ctx, opened.SessionID))
	assert.Equal(t, int64(1), sandbox.stops.Load())
}
