// Package hook mirrors mistralai.agents.pattern.hook: StructuredOutputHook.
package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/harness"
)

// StructuredOutputHook validates the final answer of each turn with an output type, and asks the model to correct
// it (Python StructuredOutputHook[T], where T is a Pydantic model; here it is the Go type of the JSON Schema).
//
//	hook, err := patternHook.NewStructuredOutputHook[City](nil)
//	agent, err := agents.New(model, agents.WithHooks(hook.Hook))
//
// The hook asks for a correction only while MaxRetries allows it and the turn has an iteration left under the
// agent's max_iterations, and never for an answer cut off at the output token limit. When it stops asking, it
// accepts the invalid answer or, when OnLimit is "reject", fails the turn. A valid answer passes, cut off or not.
// Set SchemaInPrompt to false to leave the JSON Schema out of the user message, for example when output_type
// already gives it to the model; corrections still include it. Set Enabled to false to let answers through
// unchecked.
type StructuredOutputHook[T any] struct {
	// Hook is the hook to give the agent.
	Hook *agents.Hook
	// MaxRetries is how many corrections the hook asks for in one turn. Default: 2.
	MaxRetries int
	// OnLimit is what the hook does with an invalid answer it no longer corrects: "accept" (the default) keeps it;
	// "reject" fails the turn.
	OnLimit string
	// SchemaInPrompt is whether the user message includes the JSON Schema. Default: true. Corrections always do.
	SchemaInPrompt bool
	// Enabled is whether the hook checks answers. Default: true.
	Enabled bool

	outputType reflect.Type
	schema     string
	mu         sync.Mutex
	turn       *turnCount
}

// turnCount is the model calls and corrections of one turn (Python _TurnCount).
type turnCount struct {
	turnID     string
	modelCalls int
	retries    int
}

// The values of OnLimit.
const (
	OnLimitAccept = "accept"
	OnLimitReject = "reject"
)

// lastAnswerLimit is the longest part of the last answer that the turn's error repeats.
const lastAnswerLimit = 1000

// NewStructuredOutputHook returns a StructuredOutputHook that validates answers against T's JSON Schema. opts
// sets the fields; nil keeps their defaults.
func NewStructuredOutputHook[T any](opts *StructuredOutputHookOptions) (*StructuredOutputHook[T], error) {
	schema, err := agents.JSONSchemaFor(reflect.TypeFor[T]())
	if err != nil {
		return nil, agents.NewSdkError(fmt.Sprintf("StructuredOutputHook output type cannot form a JSON Schema: %v", err))
	}
	encoded, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, agents.NewSdkError(fmt.Sprintf("StructuredOutputHook output type cannot form a JSON Schema: %v", err))
	}
	h := &StructuredOutputHook[T]{
		MaxRetries:     2,
		OnLimit:        OnLimitAccept,
		SchemaInPrompt: true,
		Enabled:        true,
		outputType:     reflect.TypeFor[T](),
		schema:         string(encoded),
	}
	if opts != nil {
		if opts.MaxRetries != nil {
			h.MaxRetries = *opts.MaxRetries
		}
		if opts.OnLimit != "" {
			h.OnLimit = opts.OnLimit
		}
		if opts.SchemaInPrompt != nil {
			h.SchemaInPrompt = *opts.SchemaInPrompt
		}
		if opts.Enabled != nil {
			h.Enabled = *opts.Enabled
		}
	}
	if h.MaxRetries < 0 {
		return nil, agents.NewSdkError(fmt.Sprintf("1 validation error for StructuredOutputHook\nmax_retries\n  "+
			"Input should be greater than or equal to 0 [type=greater_than_equal, input_value=%d, input_type=int]",
			h.MaxRetries))
	}
	if h.OnLimit != OnLimitAccept && h.OnLimit != OnLimitReject {
		return nil, agents.NewSdkError(fmt.Sprintf("1 validation error for StructuredOutputHook\non_limit\n  "+
			"Input should be 'accept' or 'reject' [type=literal_error, input_value=%s, input_type=str]",
			pyRepr(h.OnLimit)))
	}
	h.Hook = &agents.Hook{
		Name:         "StructuredOutputHook",
		PreAgentTurn: h.preAgentTurn,
		PreLlmCall:   h.preLlmCall,
		PostLlmCall:  h.postLlmCall,
	}
	return h, nil
}

// StructuredOutputHookOptions are the fields of StructuredOutputHook a constructor sets; nil keeps a default.
type StructuredOutputHookOptions struct {
	MaxRetries     *int
	OnLimit        string
	SchemaInPrompt *bool
	Enabled        *bool
}

// Schema is the JSON Schema of the output type, as the hook shows it to the model.
func (h *StructuredOutputHook[T]) Schema() string { return h.schema }

func (h *StructuredOutputHook[T]) preAgentTurn(_ context.Context, _ *agents.HookCallbackContext,
	request agents.PreAgentTurn) (agents.HookResult, error) {
	if !h.Enabled || !h.SchemaInPrompt {
		return agents.PreAgentTurnContinue{UserContent: request.UserContent}, nil
	}
	instruction := "Return the final answer as one JSON object that matches the JSON Schema below. " +
		"Do not wrap the JSON in Markdown.\n\nJSON Schema:\n" + h.schema
	return agents.PreAgentTurnContinue{UserContent: append(agents.ContentBlocks{}, append(request.UserContent,
		agents.TextBlock(instruction))...)}, nil
}

func (h *StructuredOutputHook[T]) preLlmCall(_ context.Context, _ *agents.HookCallbackContext,
	invocation agents.PreLlmCall) (agents.HookResult, error) {
	// Counted here, where every model call passes, so a call whose answer a guardrail or an earlier hook retries,
	// and that post_llm_call never sees, still counts.
	if h.Enabled {
		h.count(invocation.TurnID).modelCalls++
	}
	return agents.PreLlmCallContinue{}, nil
}

func (h *StructuredOutputHook[T]) postLlmCall(_ context.Context, hc *agents.HookCallbackContext,
	invocation agents.PostLlmCall) (agents.HookResult, error) {
	if !h.Enabled {
		return agents.PostLlmCallAccept{}, nil
	}
	if len(invocation.ToolCalls) > 0 {
		return agents.PostLlmCallAccept{}, nil
	}
	count := h.count(invocation.TurnID)
	text := invocation.Text
	validationErr := h.validate(text)
	if validationErr == nil {
		return agents.PostLlmCallAccept{}, nil
	}
	failure := failedCheck(text, validationErr)
	// A correction asks for the same full answer under the same output limit, so it is cut off again.
	cutOff := invocation.FinishReason == agents.FinishReason("length")
	maxIterations := hc.MaxIterations()
	if !cutOff && count.retries < h.MaxRetries && (maxIterations == 0 || count.modelCalls < maxIterations) {
		count.retries++
		feedback := fmt.Sprintf("Your previous answer %s. Return only a corrected JSON object.\n\n"+
			"Validation error:\n%v\n\nJSON Schema:\n%s\n\nPrevious answer:\n%s", failure, validationErr, h.schema, text)
		return agents.PostLlmCallRetry{Feedback: agents.ContentBlocks{agents.TextBlock(feedback)}}, nil
	}
	if h.OnLimit == OnLimitReject {
		lastAnswer := text
		if len(text) > lastAnswerLimit {
			lastAnswer = text[:lastAnswerLimit] + "..."
		}
		if cutOff {
			failure = "was cut off at the output token limit and " + failure
		}
		if count.retries > 0 {
			plural := "s"
			if count.retries == 1 {
				plural = ""
			}
			failure = fmt.Sprintf("%s after %d correction%s", failure, count.retries, plural)
		}
		return nil, agents.NewSdkError(fmt.Sprintf("The final answer %s. Output model: %s.\n\nValidation error:\n%v\n\n"+
			"Last answer:\n%s", failure, h.outputType.Name(), validationErr, lastAnswer))
	}
	return agents.PostLlmCallAccept{}, nil
}

// validate checks text against the output type's JSON Schema, then decodes it as the output type; the error says
// whether the answer is JSON at all and whether it matches the schema. An extra field passes, as it does in Python.
func (h *StructuredOutputHook[T]) validate(text string) error {
	var generic any
	decoder := json.NewDecoder(strings.NewReader(text))
	if err := decoder.Decode(&generic); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("%w: %v", errNotJSON, err)
		}
		return fmt.Errorf("%w: %v", errSchemaMismatch, err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("%w: trailing data after the JSON value", errNotJSON)
	}
	if err := harness.ValidateJSON(json.RawMessage(h.schema), json.RawMessage(text)); err != nil {
		return fmt.Errorf("%w: %v", errSchemaMismatch, err)
	}
	// As Pydantic's model_validate_json, an extra field is ignored unless the schema forbids it.
	var value T
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		return fmt.Errorf("%w: %v", errSchemaMismatch, err)
	}
	return nil
}

// count returns the counter of turnID, starting a new one for a new turn.
func (h *StructuredOutputHook[T]) count(turnID string) *turnCount {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.turn == nil || h.turn.turnID != turnID {
		h.turn = &turnCount{turnID: turnID}
	}
	return h.turn
}

var (
	errNotJSON        = errors.New("not valid JSON")
	errSchemaMismatch = errors.New("schema mismatch")
)

// failedCheck names what the answer failed, as Python _failed_check does.
func failedCheck(text string, err error) string {
	switch {
	case errors.Is(err, errNotJSON):
		return "is not valid JSON"
	case errors.Is(err, errSchemaMismatch):
		return "does not match the required JSON Schema"
	}
	return "does not pass a validator of the output model"
}

// pyRepr is the Python repr of a string, for messages that quote one.
func pyRepr(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
}
