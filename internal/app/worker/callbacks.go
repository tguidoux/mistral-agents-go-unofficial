package worker

import (
	"encoding/json"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.callbacks: the Workflow's store of the callbacks
// its Session opened, and the answers it takes for them.

// CallbackSubmission is what the store made of one answer (Python CallbackSubmission).
type CallbackSubmission string

// The submissions (Python CallbackSubmission).
const (
	CallbackAccepted CallbackSubmission = "accepted"
	CallbackSettled  CallbackSubmission = "settled"
	CallbackUnknown  CallbackSubmission = "unknown"
)

// CallbackRejection says an answer does not fit the callback, which stays open (Python CallbackRejection).
type CallbackRejection struct{ Reason string }

// CallbackStore retains the callback requests and results of one Session in the Workflow (Python
// WorkflowCallbackStore). It is deterministic state: the Workflow owns it and only the Workflow goroutine touches it.
type CallbackStore struct {
	// requests maps the runtime callback id to its request, as the harness reported it.
	requests map[string]harness.Callback
	// publicIDs maps the public callback id to the runtime id.
	publicIDs map[string]string
	// results holds the answers the Session took.
	results map[string]harness.CallbackAnswer
	// settled holds the callbacks that closed without an answer.
	settled map[string]bool
	// published holds the callbacks whose opening row was published.
	published map[string]bool
}

// NewCallbackStore returns an empty store.
func NewCallbackStore() *CallbackStore {
	return &CallbackStore{requests: map[string]harness.Callback{}, publicIDs: map[string]string{},
		results: map[string]harness.CallbackAnswer{}, settled: map[string]bool{}, published: map[string]bool{}}
}

// Open records a callback the Session opened and says whether its row is new (Python open_callback_request).
func (s *CallbackStore) Open(callback harness.Callback) bool {
	if _, ok := s.requests[callback.ID]; ok {
		return false
	}
	s.requests[callback.ID] = callback
	s.publicIDs[callback.ID] = callback.ID
	return !s.published[callback.ID]
}

// Settled records that a callback closed without an answer (Python publish_callback_ended).
func (s *CallbackStore) Settled(callbackID string) {
	if _, answered := s.results[callbackID]; answered {
		return
	}
	s.settled[callbackID] = true
}

// WaitingActionIDs are the actions whose open callback still waits for an answer (Python waiting_action_ids).
func (s *CallbackStore) WaitingActionIDs() map[string]bool {
	waiting := map[string]bool{}
	for id := range s.requests {
		if _, answered := s.results[id]; !answered && !s.settled[id] {
			waiting[id] = true
		}
	}
	return waiting
}

// HasResult reports whether the Session took an answer for the callback.
func (s *CallbackStore) HasResult(callbackID string) bool {
	_, ok := s.results[callbackID]
	return ok
}

// Result is the answer the Session took for the callback.
func (s *CallbackStore) Result(callbackID string) (harness.CallbackAnswer, bool) {
	answer, ok := s.results[callbackID]
	return answer, ok
}

// Submit takes the first valid answer to an open callback and says what became of it (Python submit_result).
// The callback id names the answer: another answer to a callback that holds one is accepted again.
func (s *CallbackStore) Submit(callbackID string, answer harness.CallbackAnswer) (CallbackSubmission, *CallbackRejection) {
	runtimeID, ok := s.publicIDs[callbackID]
	if !ok {
		return CallbackUnknown, nil
	}
	if _, answered := s.results[runtimeID]; answered {
		return CallbackAccepted, nil
	}
	if s.settled[runtimeID] {
		return CallbackSettled, nil
	}
	request, ok := s.requests[runtimeID]
	if !ok {
		return CallbackUnknown, nil
	}
	if rejection := validateAnswer(request, answer); rejection != nil {
		return "", rejection
	}
	s.results[runtimeID] = answer
	return CallbackAccepted, nil
}

// validateAnswer refuses an answer that does not fit the callback (Python build_capability_callback_result).
func validateAnswer(request harness.Callback, answer harness.CallbackAnswer) *CallbackRejection {
	switch request.Kind {
	case "approval":
		if answer.Decision == "" {
			return &CallbackRejection{Reason: "An approval answer needs a decision"}
		}
	case "sign_in":
		if len(answer.Connected) == 0 && len(answer.Denied) == 0 {
			return &CallbackRejection{Reason: "A sign-in answer names the sources it connects or denies"}
		}
	case "client_tool":
		if answer.Result == nil {
			return &CallbackRejection{Reason: "A client tool answer needs a result"}
		}
	}
	return nil
}

// Retire forgets the callbacks whose consuming work committed (Python retire_callbacks).
func (s *CallbackStore) Retire(callbackIDs []string) {
	for _, id := range callbackIDs {
		delete(s.requests, id)
		delete(s.results, id)
		delete(s.settled, id)
		delete(s.published, id)
		delete(s.publicIDs, id)
	}
}

// OpenCallbacks lists the callbacks the Session still waits on.
func (s *CallbackStore) OpenCallbacks() []harness.Callback {
	var open []harness.Callback
	for id, request := range s.requests {
		if _, answered := s.results[id]; !answered && !s.settled[id] {
			open = append(open, request)
		}
	}
	return open
}

// callbackAnswerFromCommand reads an answer sent through the submit_command signal (Python callback_result_from_command).
func callbackAnswerFromCommand(command *sessionworkflow.CallbackResultCommand) harness.CallbackAnswer {
	output := command.Result.Payload.Result.Output
	answer := harness.CallbackAnswer{}
	if output.Status == "failed" || output.Error != nil {
		message := "Callback failed"
		if output.Error != nil {
			message = *output.Error
		}
		answer.Result = &harness.ToolOutcome{IsError: true, Content: harness.TextContent(message),
			Error: &harness.ProtocolError{Code: "callback_failed", Message: message}}
		return answer
	}
	if output.Content != nil {
		var content harness.Content
		for _, block := range output.Content {
			encoded, _ := json.Marshal(block)
			content = append(content, encoded)
		}
		answer.Result = &harness.ToolOutcome{Content: content, IsError: output.IsError}
		return answer
	}
	value, _ := json.Marshal(output.Value)
	answer.Result = &harness.ToolOutcome{Content: harness.Content{value}, IsError: output.IsError}
	return answer
}
