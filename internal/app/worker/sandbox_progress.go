package worker

import "context"

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.sandbox_progress: a sandbox provisioned after
// Session open, reported to its clients as a progress notice and to operators as a metric.

// The notice of a sandbox's provisioning (Python PROGRESS_TITLE and PROGRESS_PHASE).
const (
	SandboxProgressTitle = "Preparing environment"
	SandboxProgressPhase = "sandbox"
)

// sandboxStages are the codes Vibe Code Web localizes for each stage, and the content other clients show (Python
// _STAGES).
var sandboxStages = map[string][2]string{
	"create":    {"setup_sandbox_create", "creating sandbox..."},
	"proxy":     {"setup_sandbox_proxy", "configuring network access..."},
	"setup":     {"setup_sandbox_setup_script", "running setup script..."},
	"hooks":     {"setup_sandbox_hooks", "running sandbox hooks..."},
	"workspace": {"setup_workspace_restore", "retrieving files..."},
	"skills":    {"setup_sandbox_skills", "writing skills..."},
}

var (
	sandboxReady  = [2]string{"setup_sandbox_ready", "environment ready"}
	sandboxFailed = [2]string{"setup_startup_failed", "environment setup failed"}
)

// SandboxProvisioningError is a provisioning run that failed (Python SandboxProvisioningError).
type SandboxProvisioningError struct {
	// Stage is the stage it failed at.
	Stage string
	// Retryable says a new provisioning may succeed.
	Retryable bool
	// Refusal is the SDK's own text when the sandbox refused the create, which tells the user what to change; "" for
	// any other error, which is not shown (Python sandbox_create_refusal).
	Refusal string
	// FailureCode is the code a failed Session would report for the error (Python classify_session_failure).
	FailureCode string
	Err         error
}

func (e *SandboxProvisioningError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "sandbox provisioning failed at " + e.Stage
}

func (e *SandboxProvisioningError) Unwrap() error { return e.Err }

// SandboxProvisioningProgress publishes each provisioning run as one operation_progress notice, opened at its first
// stage, changed at each later one and completed with its outcome, then records its duration (Python
// SandboxProvisioningProgress). Best effort: a failed send never fails provisioning.
type SandboxProvisioningProgress struct {
	publisher    NoticePublisher
	sandbox      string
	activeTurnID func() string
	now          func() int64
	newID        func() string
	metrics      *RuntimeMetrics
	run          *sandboxRun
}

type sandboxRun struct {
	notice      *ProgressNotice
	replacement bool
}

// NewSandboxProvisioningProgress reports the provisioning of a sandbox of kind sandbox ("koyeb", "blokhus", ...).
// newID mints the notice's id, deterministically in Workflow code; metrics nil records none.
func NewSandboxProvisioningProgress(publisher NoticePublisher, sandbox string, activeTurnID func() string,
	nowUnixMs func() int64, newID func() string, metrics *RuntimeMetrics) *SandboxProvisioningProgress {
	return &SandboxProvisioningProgress{publisher: publisher, sandbox: sandbox, activeTurnID: activeTurnID,
		now: nowUnixMs, newID: newID, metrics: metrics}
}

// ProvisioningStarted starts a run; generation above 1 is a replacement.
func (p *SandboxProvisioningProgress) ProvisioningStarted(generation int) {
	p.run = &sandboxRun{replacement: generation > 1, notice: NewProgressNotice(p.publisher,
		"progress:"+SandboxProgressPhase+":"+p.newID(), SandboxProgressPhase, SandboxProgressTitle, p.activeTurnID(), p.now)}
}

// StageStarted shows a stage: "create", "proxy", "setup", "hooks", "workspace" or "skills".
func (p *SandboxProvisioningProgress) StageStarted(ctx context.Context, stage string) error {
	if p.run == nil {
		return nil
	}
	codes := sandboxStages[stage]
	if p.run.notice.Opened() {
		return p.run.notice.Step(ctx, codes[1], codes[0])
	}
	return p.run.notice.Open(ctx, codes[1], codes[0])
}

// Step shows a step of the current stage on the open notice, and reports whether one is open (a sandbox hook's own
// steps). A sandbox provisioned at Session open has no notice.
func (p *SandboxProvisioningProgress) Step(ctx context.Context, content, code string) (bool, error) {
	if p.run == nil || !p.run.notice.Opened() {
		return false, nil
	}
	return true, p.run.notice.Step(ctx, content, code)
}

// ProvisioningFinished completes the run's notice with its outcome, nil for ready, and records its duration.
func (p *SandboxProvisioningProgress) ProvisioningFinished(ctx context.Context, failure *SandboxProvisioningError) error {
	run := p.run
	p.run = nil
	if run == nil {
		return nil
	}
	outcome, stage := "ready", "none"
	if failure != nil {
		stage = failure.Stage
		outcome = "failed"
		if failure.Retryable {
			outcome = "failed_retryable"
		}
	}
	p.metrics.RecordSandboxProvisioning(p.sandbox, outcome, stage, run.replacement,
		float64(p.now()-run.notice.CreatedAt())/1000)
	if failure == nil {
		return run.notice.Complete(ctx, ProgressSuccess, sandboxReady[1], sandboxReady[0], "")
	}
	content := sandboxFailed[1]
	if failure.Refusal != "" {
		content = failure.Refusal
	}
	return run.notice.Complete(ctx, ProgressFailure, content, sandboxFailed[0], failure.FailureCode)
}

// ProvisioningCancelled closes the open notice as cancelled, at the stage it stopped in.
func (p *SandboxProvisioningProgress) ProvisioningCancelled(ctx context.Context) error {
	run := p.run
	p.run = nil
	if run == nil {
		return nil
	}
	return run.notice.Complete(ctx, ProgressCancelled, "", "", "")
}
