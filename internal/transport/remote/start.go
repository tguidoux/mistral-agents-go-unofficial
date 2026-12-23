package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/agentsclient"
	"github.com/tguidoux/mistralai-agents-go/internal/retry"
	"github.com/tguidoux/mistralai-agents-go/internal/sessionsclient"
)

// StartSession creates the deployment-bound product Session and waits until it is ready (Python
// start_deployment_session). Without a message, ready is the retained idle state; with one, ready is the
// retained initial Turn, which the answer names. A start that is not ready in time raises
// SessionStartupTimeoutError, naming the session to attach to again.
func (t *Transport) StartSession(ctx context.Context, agent *agents.Agent, request agents.StartRequest) (string, string, error) {
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return "", "", agents.NewAgentsError("Remote Session transport is closed")
	}
	if t.sessionID != "" {
		return "", "", agents.NewRemoteSessionConflictError("This transport is already attached to a Session")
	}
	if len(request.History) > 0 {
		return "", "", agents.NewUnsupportedSessionProcedureError("Agent.create_session(history=...)", "vibe_agents",
			"the current Agents API start contract cannot import canonical history")
	}
	deploymentName, startAgentID, err := t.resolveStartTarget(ctx)
	if err != nil {
		return "", "", err
	}
	var initialTurn map[string]any
	if len(request.Message) > 0 {
		message, err := json.Marshal(request.Message)
		if err != nil {
			return "", "", agents.NewSdkError(err.Error())
		}
		initialTurn = map[string]any{"message": json.RawMessage(message)}
		if len(request.OutputSchema) > 0 {
			var schema map[string]any
			_ = json.Unmarshal(request.OutputSchema, &schema)
			initialTurn["output_type"] = schema
		}
	}
	body := sessionsclient.StartAgentSessionRequest{IDempotencyKey: request.IdempotencyKey, AgentName: &deploymentName,
		InitialTurn: initialTurn}
	if key := t.deployment.ContentKey; key != nil {
		// The start's content is sealed when this handle has the key of encrypted Sessions (Python _sealed_start).
		if !t.controllerLists(ctx, "encrypted_sessions") {
			return "", "", agents.NewSdkError("This Agents API does not run encrypted Sessions: start the Session " +
				"without an encryption key, or upgrade the Agents API")
		}
		body.ContentEncrypted = true
		if initialTurn != nil {
			blocks, err := SealedBlocks(key, request.Message)
			if err != nil {
				return "", "", err
			}
			sealedBlocks, _ := json.Marshal(blocks)
			sealedTurn := map[string]any{"message": json.RawMessage(sealedBlocks)}
			if schema, ok := initialTurn["output_type"]; ok {
				sealed, err := key.Seal(schema)
				if err != nil {
					return "", "", err
				}
				sealedTurn["output_type"] = sealed
			}
			body.InitialTurn = sealedTurn
		}
	}
	if startAgentID != "" {
		body.AgentID = &startAgentID
	}
	throttleDeadline := outcomeDeadline()
	started, err := func() (*sessionsclient.StartAgentSessionResponse, error) {
		sent := false
		return retryThrottledStart(ctx, func() (*sessionsclient.StartAgentSessionResponse, error) {
			if !sent {
				sent = true
			}
			return t.sessions.CreateSession(ctx, body)
		}, throttleDeadline)
	}()
	if err != nil {
		return "", "", startRefusal(err, request.IdempotencyKey)
	}
	product := started.AgentSession
	if product.SessionProtocol != sessionsclient.ProtocolSessionV1 {
		// A repeated start returns the Session its key first started, which a raw client may have started in
		// the legacy task protocol.
		return "", "", agents.NewLegacySessionError(product.AgentSessionID)
	}
	t.mu.Lock()
	t.sessionID = product.AgentSessionID
	encrypted := product.ContentEncrypted
	t.contentEncrypted = &encrypted
	t.sessionV1Checked = true
	t.mu.Unlock()

	turnID := ""
	description := "empty Session initialization"
	if started.InitialTurn != nil {
		turnID = started.InitialTurn.ID
		description = fmt.Sprintf("initial Turn %s", turnID)
	}
	ready := func(p *projection) bool {
		if turnID != "" {
			return p.turns[turnID].ID != ""
		}
		return startedIdle(p)
	}
	timeout := t.startupTimeout()
	projection, err := t.waitForProjection(ctx, ready, description, timeout, &product, true)
	if err != nil {
		var unknown *agents.OutcomeUnknownError
		if errors.As(err, &unknown) || errors.Is(err, context.DeadlineExceeded) {
			return "", "", agents.NewSessionStartupTimeoutError(t.sessionID, timeout)
		}
		return "", "", err
	}
	if turnID != "" {
		if view, ok := projection.turns[turnID]; ok {
			if refused := raiseIfMessageRefused(turnStateOf(t.sessionID, view, projection)); refused != nil {
				return "", "", refused
			}
		}
	}
	// The worker publishes the open's notices before it reports the Session started, so they are in the
	// projection here.
	if err := t.raiseIfSourcesLeftOut(ctx, projection, StrictSources()); err != nil {
		return "", "", err
	}
	return t.sessionID, turnID, nil
}

// SetStartupTimeout bounds how long a session start waits for the session to be ready.
func (t *Transport) SetStartupTimeout(timeout time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.startupTimeoutOverride = &timeout
}

func (t *Transport) startupTimeout() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.startupTimeoutOverride != nil {
		return *t.startupTimeoutOverride
	}
	if t.deployment.StartupTimeoutSeconds > 0 {
		return time.Duration(t.deployment.StartupTimeoutSeconds * float64(time.Second))
	}
	return time.Duration(DefaultStartupTimeoutSeconds * float64(time.Second))
}

// startedIdle reports whether a freshly created Session reported itself up and waiting: Session v1 has no
// initialized entry kind, so its retained waiting status is the whole signal (Python _started_idle).
func startedIdle(p *projection) bool {
	return p.state().Status == agents.SessionWaiting
}

// raiseIfMessageRefused is the error of a Turn the Session refused its message (Python _raise_if_message_refused).
func raiseIfMessageRefused(state agents.TurnState) error {
	failed, ok := state.(agents.Failed)
	if !ok || failed.Error.Code == nil {
		return nil
	}
	switch *failed.Error.Code {
	case "message_rejected", "session_message_rejected":
		return agents.NewSessionMessageRejectedError(failed.Error.Message, *failed.Error.Code, "")
	}
	return nil
}

// startRefusal types the control plane's refusal of a session start.
func startRefusal(err error, idempotencyKey string) error {
	if idempotencyKey != "" && isIdempotencyConflict(err) {
		return agents.NewSessionIdempotencyConflictError(idempotencyKey)
	}
	if refusal := encryptionRefusal(err); refusal != nil {
		return refusal
	}
	if statusOf(err) == http.StatusBadRequest {
		return agents.NewSdkError(detailMessage(err, "The control plane refused the Session start"))
	}
	return publicError(err)
}

// resolveStartTarget is what a start names: the agent name, or the agent version's ID for a handle loaded by ID
// (Python _resolve_start_target).
func (t *Transport) resolveStartTarget(ctx context.Context) (name string, agentID string, err error) {
	deployment := t.deployment
	if deployment.AgentDeploymentName != "" {
		return deployment.AgentDeploymentName, "", nil
	}
	agentsClient, err := agentsclient.New(deployment.ServerURL, deployment.APIKey, deployment.HTTPClient)
	if err != nil {
		return "", "", agents.NewSdkError(err.Error())
	}
	defer agentsClient.Close()
	product, err := agentsClient.GetAgent(ctx, deployment.AgentDeploymentID)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return "", "", agents.NewRemoteAgentDeploymentNotFoundError(fmt.Sprintf(
				"Agent Deployment %s no longer exists; it may have been shut down", deployment.AgentDeploymentID))
		}
		return "", "", publicError(err)
	}
	// A patch of a non-default version starts by its base's ID: the name resolves to another version.
	if product.BaseAgentID != nil && !product.IsDefault {
		return product.AgentName, *product.BaseAgentID, nil
	}
	return product.AgentName, "", nil
}

// waitForProjection polls the Session history until predicate holds, then returns the projection (Python
// _wait_for_projection). A session start polls from startPollMinSeconds up to startPollMaxSeconds and fails
// fast when the Session already ended.
func (t *Transport) waitForProjection(ctx context.Context, predicate func(*projection) bool, description string,
	timeout time.Duration, product *sessionsclient.AgentSessionResponse, sessionStart bool) (*projection, error) {
	deadline := time.Now().Add(timeout)
	if product == nil {
		var err error
		product, err = t.readBoundSession(ctx)
		if err != nil {
			return nil, err
		}
	}
	projection, err := NewProjection(product, t.refusedTurnIDs)
	if err != nil {
		return nil, err
	}
	if err := t.advanceProjection(ctx, projection); err != nil {
		return nil, err
	}
	pollMin, pollMax := time.Duration(retryInitialSeconds*float64(time.Second)), time.Duration(retryMaxSeconds*float64(time.Second))
	if sessionStart {
		pollMin, pollMax = time.Duration(startPollMinSeconds*float64(time.Second)), time.Duration(startPollMaxSeconds*float64(time.Second))
	}
	interval := pollMin
	for {
		if predicate(projection) {
			return projection, nil
		}
		if !time.Now().Before(deadline) {
			return nil, agents.NewOutcomeUnknownError(fmt.Sprintf("The Agents API did not retain %s within %g seconds",
				description, timeout.Seconds()), "")
		}
		if err := retry.Sleep(ctx, interval); err != nil {
			return nil, err
		}
		advanced := false
		if err := t.advanceProjection(ctx, projection); err != nil {
			if !isTransientReadFailure(err) {
				return nil, err
			}
		} else {
			advanced = true
		}
		if sessionStart && !predicate(projection) {
			if err := t.raiseIfProductTerminal(ctx, projection, predicate); err != nil {
				return nil, err
			}
		}
		if advanced && !sessionStart {
			interval = pollMin
		} else {
			interval = min(time.Duration(interval.Seconds()*2*float64(time.Second)), pollMax)
		}
	}
}

// raiseIfProductTerminal fails fast when the Session already ended while waiting for it to become ready (Python
// _raise_if_product_terminal).
func (t *Transport) raiseIfProductTerminal(ctx context.Context, projection *projection, predicate func(*projection) bool) error {
	product, err := t.readBoundSession(ctx)
	if err != nil || !product.HasEnded() {
		return err
	}
	// A single-turn Session can end just after its Turn ends: read the events again.
	if err := t.advanceProjection(ctx, projection); err != nil {
		return err
	}
	if predicate(projection) {
		return nil
	}
	if refusal := endedStartRefusal(product); refusal != nil {
		return refusal
	}
	message := "no failure was retained"
	if product.Error != nil && *product.Error != "" {
		message = *product.Error
	}
	return agents.NewRemoteSessionStartFailedError(fmt.Sprintf("Session %s ended before it was ready (%s): %s",
		product.AgentSessionID, product.StatusText(), message))
}

// endedStartRefusal is the typed error of a Session that ended because its worker refused a start request.
func endedStartRefusal(product *sessionsclient.AgentSessionResponse) error {
	if product.Termination == nil {
		return nil
	}
	if product.Termination.Outcome() != "failed" {
		return nil
	}
	var protocolError struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(product.Termination["error"], &protocolError)
	switch protocolError.Code {
	case "message_rejected", "session_message_rejected":
		return agents.NewSessionMessageRejectedError(protocolError.Message, protocolError.Code, "")
	}
	return nil
}

// controllerLists reports whether the control plane lists feature, read once and remembered on the
// deployment (Python _controller_lists).
func (t *Transport) controllerLists(ctx context.Context, feature string) bool {
	t.deployment.mu.Lock()
	listed := t.deployment.listedControllerFeatures[feature]
	t.deployment.mu.Unlock()
	if listed {
		return true
	}
	info, err := t.sessions.GetControllerInfo(ctx)
	if err != nil || info == nil {
		return false
	}
	t.deployment.mu.Lock()
	for _, name := range info.Features {
		t.deployment.listedControllerFeatures[name] = true
	}
	listed = t.deployment.listedControllerFeatures[feature]
	t.deployment.mu.Unlock()
	return listed
}
