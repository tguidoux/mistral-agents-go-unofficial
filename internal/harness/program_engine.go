package harness

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// programRuntimeSource is the harness's replayable TypeScript workflow runtime (program_runtime.js). One round of a
// program runs it in a fresh VM: it replays the operations earlier rounds recorded, records the new ones, and ends
// with the program's result, or with the tool calls it waits on.
//
//go:embed program_runtime.js
var programRuntimeSource string

const (
	// maxProgramEffects bounds the tool calls of one program (harness ProgramExecutionPolicy.max_effects).
	maxProgramEffects = 128
	// maxProgramOperations bounds the operations, tool calls and steps, of one program (max_operations).
	maxProgramOperations = 1024
	// programRoundLimit bounds the run of one round, whatever the program's time budget.
	programRoundLimit = 2 * time.Second
)

// The operation types of a program's tool_state.
const (
	operationPending  = "pending_tool"
	operationResolved = "resolved_tool"
	operationRejected = "rejected_tool"
)

// programOperation is one operation a program recorded: a tool call ("external") or a step ("internal").
type programOperation struct {
	Kind     string          `json:"kind"`
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Function programFunction `json:"function"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    json.RawMessage `json:"error,omitempty"`
}

// programFunction is the function an operation called, with its arguments as the program passed them.
type programFunction struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// programBinding is one function of the tools namespace.
type programBinding struct {
	Namespace    string `json:"namespace"`
	FunctionName string `json:"function_name"`
	RuntimeName  string `json:"runtime_name"`
}

// programRound is the input of one round.
type programRound struct {
	previous    []programOperation
	bindings    []programBinding
	executionID string
	round       int
	code        string
	javascript  string
	timeUnixMs  int64
	seed        uint32
	// budgetError is the error that stops the program at its next step, once its time budget ran out.
	budgetError json.RawMessage
}

// programOutput is what a round ends with: a code_result, the program's result, or a partial_evaluation, the
// operations up to the tool calls it waits on.
type programOutput struct {
	Type         string             `json:"type"`
	Stdout       *string            `json:"stdout,omitempty"`
	Stderr       *string            `json:"stderr,omitempty"`
	ToolState    []programOperation `json:"tool_state"`
	LogPositions []int              `json:"log_positions"`
	Result       *programOutcome    `json:"result,omitempty"`
	Partial      *struct {
		ToolState []programOperation `json:"tool_state"`
	} `json:"partial_evaluation,omitempty"`
	Logs *struct {
		Stdout       *string `json:"stdout,omitempty"`
		Stderr       *string `json:"stderr,omitempty"`
		LogPositions []int   `json:"log_positions"`
	} `json:"logs,omitempty"`
}

// programOutcome is the outcome of main(): its value, or the error it threw, serialized as the runtime does.
type programOutcome struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value,omitempty"`
	Error json.RawMessage `json:"error,omitempty"`
}

// programStop interrupts a round the runtime stopped at its time budget (__harnessStopAtBudget).
type programStop struct{}

// programRoundTimeout interrupts a round that ran longer than programRoundLimit.
type programRoundTimeout struct{}

// errorResult is a code_result whose program failed with error before or outside main().
func errorResult(previous []programOperation, name, message string) programOutput {
	encoded, _ := json.Marshal(struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}{name, message})
	return programOutput{Type: "code_result", ToolState: previous, Result: &programOutcome{Type: "error", Error: encoded}}
}

// runProgramRound runs one round of a program in a fresh VM. It returns an error only when ctx ended.
func runProgramRound(ctx context.Context, round programRound) (programOutput, error) {
	vm := goja.New()
	var stopped json.RawMessage
	err := vm.Set("__harnessStopAtBudget", func(call goja.FunctionCall) goja.Value {
		stopped = jsonStringify(vm, call.Argument(0))
		vm.Interrupt(programStop{})
		return goja.Undefined()
	})
	if err != nil {
		return programOutput{}, err
	}
	timer := time.AfterFunc(programRoundLimit, func() { vm.Interrupt(programRoundTimeout{}) })
	defer timer.Stop()
	stopWatching := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
	defer stopWatching()

	value, runErr := vm.RunString(fillProgramRuntime(round))
	if stopped != nil {
		var out programOutput
		if err := json.Unmarshal(stopped, &out); err != nil {
			return errorResult(round.previous, "ExecutionError", "program state serializes: "+err.Error()), nil
		}
		return out, nil
	}
	if ctx.Err() != nil {
		return programOutput{}, ctx.Err()
	}
	if runErr != nil {
		var interrupted *goja.InterruptedError
		if errors.As(runErr, &interrupted) {
			return errorResult(round.previous, "ExecutionTimeoutError", fmt.Sprintf("run_typescript exceeded its %d s "+
				"execution limit. Each time tool results arrive, the program runs again from the start and replays the "+
				"earlier calls, so the limit covers all the work before the next new tool call. Do less computation in "+
				"one run_typescript call, or split the work across multiple run_typescript calls.",
				int(programRoundLimit/time.Second))), nil
		}
		return errorResult(round.previous, "ExecutionError", runErr.Error()), nil
	}
	promise, ok := value.Export().(*goja.Promise)
	if !ok {
		return errorResult(round.previous, "ExecutionError", "TypeScript runtime did not return a promise"), nil
	}
	switch promise.State() {
	case goja.PromiseStateFulfilled:
		var out programOutput
		if err := json.Unmarshal([]byte(promise.Result().String()), &out); err != nil {
			return errorResult(round.previous, "ExecutionError", "TypeScript isolate result is not valid JSON"), nil
		}
		return out, nil
	case goja.PromiseStateRejected:
		// The runtime itself failed, before the program's own try: a syntax error goja found in the program.
		reason := promise.Result()
		name, message := "ExecutionError", reason.String()
		if object, isObject := reason.(*goja.Object); isObject {
			if n := object.Get("name"); n != nil && !goja.IsUndefined(n) {
				name = n.String()
			}
			if m := object.Get("message"); m != nil && !goja.IsUndefined(m) {
				message = m.String()
			}
		}
		if name == "SyntaxError" {
			return errorResult(round.previous, name, "SyntaxError: "+message+"\n    at file:///run_typescript.ts"), nil
		}
		return errorResult(round.previous, name, message), nil
	}
	return errorResult(round.previous, "ExecutionError",
		"TypeScript execution did not settle; unresolved promises are not supported"), nil
}

// fillProgramRuntime is the runtime source with the round's values in place of its placeholders.
func fillProgramRuntime(round programRound) string {
	previous := round.previous
	if previous == nil {
		previous = []programOperation{}
	}
	bindings := round.bindings
	if bindings == nil {
		bindings = []programBinding{}
	}
	budgetError := round.budgetError
	if budgetError == nil {
		budgetError = json.RawMessage("null")
	}
	replacer := strings.NewReplacer(
		"__PREVIOUS_OPERATIONS__", mustJSON(previous),
		"__INPUT__", "{}",
		"__TOOL_BINDINGS__", mustJSON(bindings),
		"__EXECUTION_ID__", mustJSON(round.executionID),
		"__ROUND__", strconv.Itoa(round.round),
		"__ORIGINAL_CODE__", mustJSON(round.code),
		"__TIME_UNIX_MS__", strconv.FormatInt(round.timeUnixMs, 10),
		"__RANDOM_SEED__", strconv.FormatUint(uint64(round.seed), 10),
		"__MAX_PROGRAM_EFFECTS__", strconv.Itoa(maxProgramEffects),
		"__MAX_PROGRAM_OPERATIONS__", strconv.Itoa(maxProgramOperations),
		"__BUDGET_ERROR__", string(budgetError),
		"__USER_PROGRAM__", mustJSON(round.javascript),
	)
	return replacer.Replace(programRuntimeSource)
}

// mustJSON encodes a value that always encodes, without escaping <, > and & (JSON is the runtime's source here).
func mustJSON(value any) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(fmt.Sprintf("program runtime value does not encode: %v", err))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// jsonStringify is JSON.stringify(value) in vm, or null when the value has no JSON.
func jsonStringify(vm *goja.Runtime, value goja.Value) json.RawMessage {
	stringify, ok := goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("stringify"))
	if !ok {
		return json.RawMessage("null")
	}
	encoded, err := stringify(goja.Undefined(), value)
	if err != nil || goja.IsUndefined(encoded) {
		return json.RawMessage("null")
	}
	return json.RawMessage(encoded.String())
}
