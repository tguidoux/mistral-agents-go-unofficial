// Package outcome explains, for the examples, why a turn did not end with an answer.
package outcome

import (
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// Check returns nil for a Completed turn that answered normally, and otherwise an error that says why the turn
// did not: the failure's message and code, the interruption's cause, the stop reason, or the open callbacks.
func Check(state agents.TurnState) error {
	switch s := state.(type) {
	case agents.Completed:
		if s.InvalidOutput != nil {
			return fmt.Errorf("turn %s answered with invalid output: %s", s.TurnID, s.InvalidOutput.Error)
		}
		if s.StopReason != nil {
			return fmt.Errorf("turn %s stopped early: %s", s.TurnID, *s.StopReason)
		}
		return nil
	case agents.Failed:
		code := "none"
		if s.Error.Code != nil {
			code = *s.Error.Code
		}
		return fmt.Errorf("turn %s failed: %s (code %s, retryable %t)", s.TurnID, s.Error.Message, code, s.Error.Retryable)
	case agents.Interrupted:
		return fmt.Errorf("turn %s was interrupted: %s", s.TurnID, s.Cause)
	case agents.Blocked:
		return fmt.Errorf("turn %s is waiting on %d callback(s)", s.TurnID, len(s.Callbacks))
	case agents.UnknownOutcome:
		return fmt.Errorf("turn %s ended with an outcome this SDK does not know: %s", s.TurnID, s.Outcome)
	case nil:
		return fmt.Errorf("no turn state")
	default:
		return fmt.Errorf("turn %s did not complete: %T", state.Record().TurnID, state)
	}
}
