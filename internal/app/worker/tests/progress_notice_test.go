package tests

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
)

type recordingNotices struct {
	batches []any
	failAt  int
}

func (r *recordingNotices) Publish(_ context.Context, batch worker.NoticeBatch) error {
	if r.failAt >= 0 && len(r.batches) == r.failAt {
		r.batches = append(r.batches, "FAILED")
		return errors.New("x")
	}
	r.batches = append(r.batches, batch)
	return nil
}

func TestProgressNoticeMatchesPython(t *testing.T) {
	ctx := context.Background()
	clock := int64(1000)
	now := func() int64 { clock += 10; return clock }
	var out []any

	p := &recordingNotices{failAt: -1}
	n := worker.HookProgressCard(p, "k", "Doing", "t1", now)
	require.NoError(t, n.Step(ctx, "ignored", ""))
	require.NoError(t, n.Open(ctx, "first", "c1"))
	require.NoError(t, n.Step(ctx, "second", ""))
	require.NoError(t, n.Complete(ctx, worker.ProgressSuccess, "done", "ok", ""))
	require.NoError(t, n.Complete(ctx, worker.ProgressFailure, "", "", ""))
	require.Error(t, n.Open(ctx, "again", ""), "a notice opens once")
	out = append(out, p.batches)

	p = &recordingNotices{failAt: -1}
	n = worker.NewProgressNotice(p, "n2", "sandbox", "T", "", now)
	require.NoError(t, n.Open(ctx, "a", ""))
	require.NoError(t, n.Complete(ctx, worker.ProgressCancelled, "", "", ""))
	out = append(out, p.batches)

	p = &recordingNotices{failAt: -1}
	n = worker.NewProgressNotice(p, "n3", "sandbox", "T", "", now)
	require.NoError(t, n.Open(ctx, "a", ""))
	require.NoError(t, n.Complete(ctx, worker.ProgressFailure, "bad", "", "internal_error"))
	out = append(out, p.batches)

	p = &recordingNotices{failAt: 0}
	n = worker.NewProgressNotice(p, "n4", "p", "T", "", now)
	require.NoError(t, n.Open(ctx, "a", ""), "a failed send never fails the operation")
	require.NoError(t, n.Step(ctx, "b", ""))
	require.NoError(t, n.Complete(ctx, worker.ProgressSuccess, "", "", ""))
	out = append(out, p.batches)

	got, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, progressNoticeOracle, string(got))
}

func TestSandboxProvisioningProgressMatchesPython(t *testing.T) {
	ctx := context.Background()
	clock := int64(0)
	now := func() int64 { clock += 1000; return clock }
	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return true })
	p := &recordingNotices{failAt: -1}
	progress := worker.NewSandboxProvisioningProgress(p, "koyeb", func() string { return "t9" }, now,
		func() string { return "U1" }, metrics)
	shown, err := progress.Step(ctx, "x", "")
	require.NoError(t, err)
	assert.False(t, shown, "a sandbox provisioned at Session open has no notice")
	progress.ProvisioningStarted(2)
	require.NoError(t, progress.StageStarted(ctx, "create"))
	_, err = progress.Step(ctx, "hook step", "")
	require.NoError(t, err)
	require.NoError(t, progress.StageStarted(ctx, "skills"))
	require.NoError(t, progress.ProvisioningFinished(ctx, nil))
	recorded := collect(t, reader)
	require.Len(t, recorded, 1)
	row := recorded[0].([]any)
	attrs := row[3].(map[string]any)
	value := row[4].([]any)
	got, err := json.Marshal([]any{p.batches, []any{map[string]any{"sandbox": attrs["sandbox"], "outcome": attrs["outcome"],
		"stage": attrs["stage"], "replacement": attrs["replacement"] == "true", "duration_seconds": value[0]}}})
	require.NoError(t, err)
	assert.JSONEq(t, sandboxProgressOracle, string(got))
}

func TestSandboxProvisioningFailureShowsOnlyARefusal(t *testing.T) {
	ctx := context.Background()
	clock := int64(0)
	now := func() int64 { clock++; return clock }
	p := &recordingNotices{failAt: -1}
	progress := worker.NewSandboxProvisioningProgress(p, "koyeb", func() string { return "" }, now,
		func() string { return "U" }, nil)
	progress.ProvisioningStarted(1)
	require.NoError(t, progress.StageStarted(ctx, "setup"))
	require.NoError(t, progress.ProvisioningFinished(ctx, &worker.SandboxProvisioningError{Stage: "setup",
		FailureCode: "sandbox_setup_failed", Err: errors.New("secret detail")}))
	last := p.batches[len(p.batches)-1].(worker.NoticeBatch).Events[0].Entry
	assert.Equal(t, "environment setup failed", last.Details["content"], "an error that is not a refusal is not shown")
	assert.Equal(t, "sandbox_setup_failed", last.Details["failure_code"])
	assert.Equal(t, "error", last.Level)
}
