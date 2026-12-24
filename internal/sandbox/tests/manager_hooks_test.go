package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// checkpointRuntime is a runtime that starts from a checkpoint and loses itself on demand.
type checkpointRuntime struct {
	log  *[]string
	lose bool
}

func (r *checkpointRuntime) Workspace() string                 { return "/w" }
func (r *checkpointRuntime) State() map[string]json.RawMessage { return nil }
func (r *checkpointRuntime) Stop(context.Context) error        { *r.log = append(*r.log, "stop"); return nil }
func (r *checkpointRuntime) Kind() string                      { return "blokhus" }
func (r *checkpointRuntime) Start(_ context.Context, id sandbox.ProvisioningIdentity) error {
	*r.log = append(*r.log, fmt.Sprintf("start:%d", id.Generation))
	return nil
}
func (r *checkpointRuntime) StartFromCheckpoint(_ context.Context, id sandbox.ProvisioningIdentity, checkpoint string) error {
	*r.log = append(*r.log, fmt.Sprintf("start:%d:from:%s", id.Generation, checkpoint))
	return nil
}
func (r *checkpointRuntime) Execute(context.Context, sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	if r.lose {
		return sandbox.ExecuteResult{}, &sandbox.LostError{Message: "gone"}
	}
	return sandbox.ExecuteResult{}, nil
}
func (r *checkpointRuntime) ReadFile(context.Context, sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	return sandbox.ReadFileResult{}, nil
}
func (r *checkpointRuntime) WriteFiles(context.Context, sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	return sandbox.WriteFilesResult{}, nil
}

type recordingObserver struct{ log *[]string }

func (o recordingObserver) ProvisioningStarted(_ context.Context, kind string, id sandbox.ProvisioningIdentity) {
	*o.log = append(*o.log, fmt.Sprintf("provisioning:%s:%d", kind, id.Generation))
}
func (o recordingObserver) StageStarted(_ context.Context, stage string) {
	*o.log = append(*o.log, "stage:"+stage)
}
func (o recordingObserver) ProvisioningFinished(_ context.Context, stage string, err error) {
	*o.log = append(*o.log, fmt.Sprintf("finished:%s:%v", stage, err))
}
func (o recordingObserver) ProvisioningCancelled(context.Context) {
	*o.log = append(*o.log, "cancelled")
}

type recordingDurability struct {
	log        *[]string
	checkpoint string
}

func (d *recordingDurability) Lost()               { *d.log = append(*d.log, "lost") }
func (d *recordingDurability) RestoreFrom() string { return d.checkpoint }
func (d *recordingDurability) Provision(context.Context, sandbox.Runtime) error {
	*d.log = append(*d.log, "provision")
	return nil
}

func TestManagerReportsProvisioningAndKeepsItsDurability(t *testing.T) {
	var log []string
	runtime := &checkpointRuntime{log: &log}
	manager := sandbox.NewManager(func() sandbox.Runtime { return runtime },
		[]sandbox.Hook{sandbox.HookFuncs{Create: func(context.Context, *sandbox.HookSandbox) error {
			log = append(log, "hook")
			return nil
		}}})
	durability := &recordingDurability{log: &log}
	manager.Provisioning = recordingObserver{log: &log}
	manager.Durability = durability

	_, err := manager.Runtime(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"provisioning:blokhus:1", "stage:create", "start:1", "stage:workspace", "provision",
		"stage:hooks", "hook", "finished::<nil>"}, log)

	log = nil
	runtime.lose = true
	_, err = manager.Execute(context.Background(), sandbox.ExecuteRequest{Command: "x"})
	require.Error(t, err)
	_, err = manager.Execute(context.Background(), sandbox.ExecuteRequest{Command: "x"})
	require.Error(t, err)
	assert.Equal(t, []string{"lost", "provisioning:blokhus:2", "stage:create", "start:2", "stage:workspace",
		"provision", "stage:hooks", "hook", "finished::<nil>", "lost"}, log,
		"each loss is told once; a replacement provisions before the next call")

	log = nil
	runtime.lose = false
	durability.checkpoint = "ck-1"
	require.NoError(t, manager.Release(context.Background()))
	_, err = manager.Runtime(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"lost", "stop", "provisioning:blokhus:4", "stage:create", "start:4:from:ck-1",
		"stage:workspace", "provision", "stage:hooks", "hook", "finished::<nil>"}, log,
		"a release is a loss to the durability; the next sandbox starts from its checkpoint")
}

func TestManagerReportsTheStageProvisioningFailedAt(t *testing.T) {
	var log []string
	manager := sandbox.NewManager(func() sandbox.Runtime { return &checkpointRuntime{log: &log} },
		[]sandbox.Hook{sandbox.HookFuncs{Create: func(context.Context, *sandbox.HookSandbox) error {
			return fmt.Errorf("boom")
		}}})
	manager.Provisioning = recordingObserver{log: &log}
	_, err := manager.Runtime(context.Background())
	require.Error(t, err)
	assert.Equal(t, []string{"stop", "finished:hooks:sandbox hook on_create: boom"}, log[len(log)-2:],
		"the failed sandbox is deleted, then its failure reported with the stage it failed at")
}
