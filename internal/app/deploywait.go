package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/agentsclient"
)

// Waiting for a deployment to come up (Python deploy_wait.py).

// DeployProgress is one read of a deployment's status.
type DeployProgress struct {
	Label   string
	IsLive  bool
	Failure string
	// BuildFinished says the image build is behind us, so a failure from here on comes from the worker itself.
	BuildFinished bool
	// DeploymentName is the Workflows deployment the worker runs in, whose logs say why it failed.
	DeploymentName string
}

// fatalStatusCodes are the reads a deploy does not retry: only a clear client error is fatal.
var fatalStatusCodes = map[int]bool{400: true, 401: true, 403: true}

// ProgressFromStatus reads a deployment's progress off its status.
func ProgressFromStatus(status *agentsclient.AgentDetailResponse, revision string, requestedAt *time.Time) DeployProgress {
	buildPhase := strings.ToLower(deref(status.BuildPhase))
	if buildPhase == "failed" && isPreviousBuild(status, revision, requestedAt) {
		buildPhase = ""
	}
	rolloutStatus := strings.ToLower(deref(status.RolloutStatus))
	switch {
	case buildPhase == "failed":
		return DeployProgress{Label: "Build failed", Failure: firstNonEmpty(deref(status.BuildMessage), "image build failed")}
	case rolloutStatus == "failed":
		return DeployProgress{Label: "Rollout failed", Failure: firstNonEmpty(deref(status.Message), "rollout failed"), BuildFinished: true}
	case status.IsActive && rolloutStatus != "in_progress":
		return DeployProgress{Label: "Deployment active", IsLive: true, BuildFinished: true}
	case buildPhase == "running":
		return DeployProgress{Label: "Building image"}
	case buildPhase == "succeeded":
		return DeployProgress{Label: "Starting the deployment", BuildFinished: true}
	}
	// A reconcile that keeps failing holds rollout_status at in_progress with no build phase, so the wait can
	// only end in a timeout. Show the reason it is stuck rather than "Queued".
	if detail := strings.TrimSpace(deref(status.Message)); detail != "" {
		return DeployProgress{Label: shorten(detail, 90), BuildFinished: buildPhase == "succeeded"}
	}
	return DeployProgress{Label: "Queued"}
}

func isPreviousBuild(status *agentsclient.AgentDetailResponse, revision string, requestedAt *time.Time) bool {
	if revision != "" && status.BuildCommitSHA != nil && *status.BuildCommitSHA != revision {
		return true
	}
	if requestedAt != nil && status.BuildStartedAt != nil {
		started, err := time.Parse(time.RFC3339Nano, *status.BuildStartedAt)
		return err == nil && started.Before(*requestedAt)
	}
	return false
}

func shorten(message string, limit int) string {
	collapsed := strings.Join(strings.Fields(message), " ")
	if len(collapsed) <= limit {
		return collapsed
	}
	return collapsed[:limit-1] + "…"
}

// FormatElapsed is a duration as the deploy's progress shows it: "12s" or "1m05s".
func FormatElapsed(seconds float64) string {
	whole := int(seconds)
	minutes, remainder := whole/60, whole%60
	if minutes > 0 {
		return fmt.Sprintf("%dm%02ds", minutes, remainder)
	}
	return fmt.Sprintf("%ds", remainder)
}

// WaitForDeploy waits until the agent's worker is live and returns the seconds it took.
func WaitForDeploy(ctx context.Context, agentID, apiKey, serverURL string, httpClient *http.Client, timeoutSeconds,
	pollIntervalSeconds float64, onProgress func(DeployProgress, float64), revision string,
	requestedAt *time.Time) (float64, error) {
	client, err := agentsclient.New(serverURL, apiKey, httpClient)
	if err != nil {
		return 0, &DeployError{Message: err.Error()}
	}
	defer client.Close()
	return WaitUntilActive(ctx, client, agentID, timeoutSeconds, pollIntervalSeconds, onProgress, revision, requestedAt)
}

// WaitUntilActive polls the agent until its worker is live. A failure after the build is a WorkerStartError,
// whose DeploymentName says where the worker's output is.
func WaitUntilActive(ctx context.Context, client *agentsclient.Client, agentID string, timeoutSeconds,
	pollIntervalSeconds float64, onProgress func(DeployProgress, float64), revision string,
	requestedAt *time.Time) (float64, error) {
	startedAt := time.Now()
	// Sticky: status reads can lag or go blank after the build, but a finished build stays finished.
	buildFinished := false
	deploymentName := ""
	for {
		progress, err := pollDeployment(ctx, client, agentID, revision, requestedAt)
		elapsed := time.Since(startedAt).Seconds()
		if err != nil {
			return 0, err
		}
		if progress != nil {
			onProgress(*progress, elapsed)
			buildFinished = buildFinished || progress.BuildFinished
			deploymentName = firstNonEmpty(progress.DeploymentName, deploymentName)
			if progress.Failure != "" {
				message := fmt.Sprintf("Deploy failed. %s: %s", progress.Label, progress.Failure)
				if buildFinished {
					return 0, &WorkerStartError{Message: message, DeploymentName: deploymentName}
				}
				return 0, &DeployError{Message: message}
			}
			if progress.IsLive {
				return elapsed, nil
			}
		}
		if elapsed >= timeoutSeconds {
			message := fmt.Sprintf("Gave up after %s. The agent is still deploying and is not ready yet.",
				FormatElapsed(elapsed))
			if buildFinished {
				return 0, &WorkerStartError{Message: message, DeploymentName: deploymentName}
			}
			return 0, &DeployError{Message: message}
		}
		if err := sleepProgress(ctx, pollIntervalSeconds, func() {
			if progress != nil {
				onProgress(*progress, time.Since(startedAt).Seconds())
			}
		}); err != nil {
			return 0, err
		}
	}
}

// sleepProgress waits one poll interval, reporting the progress again every second.
func sleepProgress(ctx context.Context, seconds float64, tick func()) error {
	whole := int(seconds)
	for range whole {
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
		tick()
	}
	return sleep(ctx, time.Duration((seconds-float64(whole))*float64(time.Second)))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// pollDeployment reads the status; a transient failure means "not visible yet", not "broken".
func pollDeployment(ctx context.Context, client *agentsclient.Client, agentID, revision string,
	requestedAt *time.Time) (*DeployProgress, error) {
	status, err := client.GetAgent(ctx, agentID)
	if err != nil {
		var apiErr *agentsclient.APIError
		if errors.As(err, &apiErr) {
			if fatalStatusCodes[apiErr.StatusCode] {
				return nil, &DeployError{Message: fmt.Sprintf("Failed to read deployment status (HTTP %d)", apiErr.StatusCode)}
			}
			return nil, nil
		}
		return nil, nil
	}
	progress := ProgressFromStatus(status, revision, requestedAt)
	progress.DeploymentName = status.DeploymentName
	return &progress, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
