package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
	"github.com/evanw/esbuild/pkg/api"
)

// programBudgetCode is the error code of a program whose time budget ran out.
const programBudgetCode = "ProgramBudgetExceeded"

// programResult is what run_typescript returns to the model (the harness's code_result).
type programResult struct {
	Type      string           `json:"type"`
	Stdout    string           `json:"stdout,omitempty"`
	Stderr    string           `json:"stderr,omitempty"`
	ToolState []any            `json:"tool_state"`
	Result    programCollected `json:"result"`
	// failTurn is the outcome of a tool call that ends the turn (tool_errors "raise"): the program's own
	// outcome carries it, as a direct call's would, instead of a ToolError the program could catch.
	failTurn *ToolOutcome
	// stopReason is set when a tool call of the program reached max_identical_tool_failures.
	stopReason string
	// innerKey is the failure key of the last tool that failed inside the program.
	innerKey string
}

// programCollected is the outcome of main().
type programCollected struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value,omitempty"`
	Error *programError   `json:"error,omitempty"`
}

// programError is a serialized error.
type programError struct {
	Name    string          `json:"name"`
	Message string          `json:"message"`
	Stack   string          `json:"stack,omitempty"`
	Code    string          `json:"code,omitempty"`
	Tool    string          `json:"tool,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
}

// runTypescript runs the program of a run_typescript call.
func (l *loop) runTypescript(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, msgSchemaMismatch+err.Error())
	}
	if strings.TrimSpace(input.Code) == "" {
		return ErrorOutcome(CodeInvalidToolCall, "code must hold the TypeScript program to run")
	}
	javascript, err := transpileProgram(input.Code)
	if err != nil {
		return ErrorOutcome(CodeInvalidToolCall, "the program does not compile: "+err.Error())
	}
	budget := l.config.ProgramTimeout
	if budget <= 0 {
		budget = l.runtime.programTimeout
	}
	if budget <= 0 {
		budget = DefaultProgramTimeout
	}
	result, err := l.evaluateProgram(ctx, javascript, budget, call)
	if err != nil {
		return ErrorOutcome(CodeToolFailed, err.Error())
	}
	// tool_errors "raise": a tool the program called raised, so the turn ends as a direct call's would, whatever
	// the program did with the ToolError it was rejected with (Python: "the caller ends the turn instead").
	if failed := result.failTurn; failed != nil {
		return *failed
	}
	if result.stopReason != "" {
		return ToolOutcome{Content: TextContent(msgRepeatedFailure), StopReason: result.stopReason}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return ErrorOutcome(CodeToolFailed, "the program's result is not JSON: "+err.Error())
	}
	return ToolOutcome{Content: TextContent(string(encoded)), StructuredContent: encoded, InnerFailureKey: result.innerKey}
}

// transpileProgram turns TypeScript into the JavaScript goja runs.
func transpileProgram(code string) (string, error) {
	result := api.Transform(code, api.TransformOptions{
		Loader: api.LoaderTS,
		Target: api.ES2022,
		Format: api.FormatDefault,
	})
	if len(result.Errors) > 0 {
		var messages []string
		for _, e := range result.Errors {
			messages = append(messages, e.Text)
		}
		return "", errors.New(strings.Join(messages, "; "))
	}
	return string(result.Code), nil
}

// evaluateProgram runs javascript with the tools namespace, and returns its result. The event loop runs until
// main()'s promise settles, or the program's budget ends.
func (l *loop) evaluateProgram(ctx context.Context, javascript string, budget time.Duration,
	call ToolInvocation) (programResult, error) {
	programCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	eventLoop := eventloop.NewEventLoop()
	// programRef is written on the loop and read by the caller when the budget ends.
	var programRef atomic.Pointer[programRuntime]
	// resultState guards the outcome the event loop goroutine writes and the caller reads.
	var resultState struct {
		sync.Mutex
		collected programCollected
		failure   error
	}
	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	setFailure := func(err error) {
		resultState.Lock()
		resultState.failure = err
		resultState.Unlock()
	}
	setCollected := func(collected programCollected) {
		resultState.Lock()
		resultState.collected = collected
		resultState.Unlock()
	}
	eventLoop.RunOnLoop(func(vm *goja.Runtime) {
		program := &programRuntime{loop: l, vm: vm, eventLoop: eventLoop, ctx: programCtx, call: call}
		programRef.Store(program)
		// Terminate runs a job the loop did not reach yet: a program whose budget already ran out does not start.
		if programCtx.Err() != nil {
			setFailure(programBudgetError{})
			finish()
			return
		}
		program.install()
		if _, err := vm.RunString(javascript); err != nil {
			setFailure(err)
			finish()
			return
		}
		main, ok := goja.AssertFunction(vm.Get("main"))
		if !ok {
			setFailure(errors.New("run_typescript code must define async function main()."))
			finish()
			return
		}
		value, err := main(goja.Undefined())
		if err != nil {
			setFailure(err)
			finish()
			return
		}
		if _, ok := value.Export().(*goja.Promise); !ok {
			collected, _ := program.collected(value, nil)
			setCollected(collected)
			finish()
			return
		}
		// main()'s promise settles through its own reactions; the loop, started in the background, stays alive
		// until it is terminated, so a tool call can resolve the promise from another goroutine.
		then, _ := goja.AssertFunction(value.ToObject(vm).Get("then"))
		onFulfilled := func(c goja.FunctionCall) goja.Value {
			collected, _ := program.collected(c.Argument(0), nil)
			setCollected(collected)
			finish()
			return goja.Undefined()
		}
		onRejected := func(c goja.FunctionCall) goja.Value {
			collected, _ := program.collected(nil, c.Argument(0))
			setCollected(collected)
			finish()
			return goja.Undefined()
		}
		if _, err := then(value, vm.ToValue(onFulfilled), vm.ToValue(onRejected)); err != nil {
			setFailure(err)
			finish()
		}
	})
	eventLoop.Start()
	timedOut := false
	select {
	case <-done:
	case <-programCtx.Done():
		timedOut = true
		// Interrupt is safe from another goroutine: it makes the VM stop where it runs, a busy loop included.
		// A program that awaits runs no JavaScript: terminating the loop drops its timers, and the late
		// completions of its tool calls (RunOnLoop then refuses them).
		if program := programRef.Load(); program != nil {
			program.vm.Interrupt(programBudgetError{})
		}
	}
	eventLoop.Terminate()
	program := programRef.Load()
	resultState.Lock()
	failure, collected := resultState.failure, resultState.collected
	resultState.Unlock()
	if timedOut {
		// The program's budget ran out: whatever the interrupted program left is not its result.
		failure = programBudgetError{}
	}
	if failure != nil {
		return programResult{}, program.failure(failure)
	}
	return programResult{Type: "code_result", Stdout: strings.Join(program.stdout, "\n"), Stderr: strings.Join(program.stderr, "\n"),
		ToolState: []any{}, Result: collected, failTurn: program.failing.Load(), stopReason: program.stopReason(), innerKey: program.innerKeyOf()}, nil
}

// programBudgetError interrupts the VM when the program's time budget ran out.
type programBudgetError struct{}

func (programBudgetError) Error() string { return "the program's time budget ran out" }

// programRuntime is one program's sandbox: its tools, console and timers.
type programRuntime struct {
	loop      *loop
	vm        *goja.Runtime
	eventLoop *eventloop.EventLoop
	ctx       context.Context
	call      ToolInvocation
	stdout    []string
	stderr    []string
	// failing is the first outcome of a tool call that ends the turn, if a program's call raised one.
	failing atomic.Pointer[ToolOutcome]
	// stopped is set when a tool call of the program reached max_identical_tool_failures.
	stopped atomic.Bool
	// innerKey is the failure key of the last tool that failed inside the program.
	innerKey atomic.Value
}

// innerKeyOf is the failure key of the last tool that failed inside the program, or "".
func (p *programRuntime) innerKeyOf() string {
	key, _ := p.innerKey.Load().(string)
	return key
}

// stopReason is the stop reason a tool call of the program reached the identical-failure limit with.
func (p *programRuntime) stopReason() string {
	if p.stopped.Load() {
		return StopRepeatedToolFailure
	}
	return ""
}

// install builds the sandbox's globals.
func (p *programRuntime) install() {
	tools := map[string]any{}
	for _, tool := range p.loop.programmaticTools() {
		group, function := toolGroup(tool.ID), toolFunction(tool.ID)
		if tools[group] == nil {
			tools[group] = map[string]any{}
		}
		tools[group].(map[string]any)[function] = p.toolCall(tool)
	}
	if p.loop.config.ProgramSleep {
		tools["self"] = map[string]any{"sleep": p.sleep}
	}
	p.vm.Set("tools", tools)
	p.vm.Set("ToolError", p.toolErrorConstructor())
	console := map[string]any{}
	log := func(args ...goja.Value) string {
		var parts []string
		for _, arg := range args {
			parts = append(parts, p.format(arg))
		}
		return strings.Join(parts, " ")
	}
	console["log"] = func(call goja.FunctionCall) goja.Value {
		p.stdout = append(p.stdout, log(call.Arguments...))
		return goja.Undefined()
	}
	console["info"] = console["log"]
	console["debug"] = console["log"]
	console["error"] = func(call goja.FunctionCall) goja.Value {
		p.stderr = append(p.stderr, log(call.Arguments...))
		return goja.Undefined()
	}
	console["warn"] = console["error"]
	p.vm.Set("console", console)
	for _, name := range []string{"fetch", "setInterval", "atob", "btoa", "DOMParser", "Buffer", "require", "eval"} {
		name := name
		p.vm.Set(name, func(call goja.FunctionCall) goja.Value {
			panic(p.vm.NewGoError(fmt.Errorf("%s() is not supported in the sandbox", name)))
		})
	}
	p.vm.Set("setTimeout", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Arguments[1]) && !goja.IsNull(call.Arguments[1]) &&
			call.Arguments[1].ToFloat() != 0 {
			panic(p.vm.NewGoError(errors.New("Only zero-delay setTimeout() is supported in this sandbox.")))
		}
		callback, _ := goja.AssertFunction(call.Arguments[0])
		p.eventLoop.SetTimeout(func(vm *goja.Runtime) { _, _ = callback(goja.Undefined()) }, 0)
		return goja.Undefined()
	})
	p.vm.Set("setImmediate", p.vm.Get("setTimeout"))
	p.vm.Set("clearTimeout", func(goja.FunctionCall) goja.Value { return goja.Undefined() })
	p.vm.Set("clearInterval", func(goja.FunctionCall) goja.Value {
		panic(p.vm.NewGoError(errors.New("clearInterval() is not supported in the sandbox because timers are disabled.")))
	})
	p.vm.Set("clearImmediate", p.vm.Get("clearTimeout"))
}

// format renders a console argument as the harness does: a string as is, anything else as JSON.
func (p *programRuntime) format(value goja.Value) string {
	if value == nil || goja.IsUndefined(value) {
		return "undefined"
	}
	if value.Export() == nil {
		return "null"
	}
	if s, ok := value.Export().(string); ok {
		return s
	}
	encoded, err := json.Marshal(value.Export())
	if err != nil {
		return value.String()
	}
	return string(encoded)
}

// toolCall is the function a program calls as tools.<group>.<function>(args): it runs the tool as a direct call
// does (permission, hooks, client callback) and resolves with its result, or rejects with a ToolError.
func (p *programRuntime) toolCall(tool *ToolSpec) func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		args := map[string]any{}
		if len(call.Arguments) > 0 && !goja.IsUndefined(call.Arguments[0]) && !goja.IsNull(call.Arguments[0]) {
			exported := call.Arguments[0].Export()
			if encoded, err := json.Marshal(exported); err == nil {
				_ = json.Unmarshal(encoded, &args)
			}
		}
		arguments, _ := json.Marshal(args)
		promise, resolve, reject := p.vm.NewPromise()
		go func() {
			pending := &pendingCall{model: ModelToolCall{ID: p.loop.runtime.idFunc(), Name: tool.ModelName}, tool: tool,
				toolID: tool.ID, arguments: arguments}
			_, checked, refused := p.loop.checkCall(tool, tool.ModelName, arguments)
			pending.arguments = checked
			var outcome ToolOutcome
			if refused != nil {
				outcome = *refused
			} else {
				outcome = p.loop.runCall(p.ctx, pending)
			}
			// A call a program makes counts towards max_identical_tool_failures, as a direct call's does; at
			// the limit, the turn ends as Completed with that stop reason.
			p.loop.lock()
			if p.loop.countFailure(pending, outcome) {
				outcome.StopReason = StopRepeatedToolFailure
				p.stopped.Store(true)
			}
			if outcome.IsError {
				p.innerKey.Store(p.loop.turn.failureKey)
			}
			p.loop.unlock()
			if outcome.FailTurn {
				failed := outcome
				p.failing.CompareAndSwap(nil, &failed)
			}
			p.eventLoop.RunOnLoop(func(vm *goja.Runtime) {
				if p.ctx.Err() != nil {
					_ = reject(vm.NewGoError(errors.New("the program's time budget ran out")))
					return
				}
				if outcome.Error != nil {
					_ = reject(p.toolErrorValue(programError{Name: "ToolError", Message: outcome.Content.Text(),
						Code: outcome.Error.Code, Tool: "tools." + toolGroup(tool.ID) + "." + toolFunction(tool.ID),
						Details: outcome.StructuredContent}))
					return
				}
				var value any
				if len(outcome.StructuredContent) > 0 {
					_ = json.Unmarshal(outcome.StructuredContent, &value)
				} else {
					value = outcome.Content.Text()
				}
				_ = resolve(vm.ToValue(value))
			})
		}()
		return p.vm.ToValue(promise)
	}
}

// sleep is tools.self.sleep(seconds).
func (p *programRuntime) sleep(call goja.FunctionCall) goja.Value {
	seconds := 0.0
	if len(call.Arguments) > 0 {
		seconds = call.Arguments[0].ToFloat()
	}
	if seconds <= 0 {
		panic(p.vm.NewGoError(errors.New("Sleep seconds must be a finite positive number.")))
	}
	if time.Duration(seconds*float64(time.Second)) > MaxProgramSleep {
		panic(p.vm.NewGoError(errors.New("Sleep exceeds the Runtime's per-call limit.")))
	}
	promise, resolve, _ := p.vm.NewPromise()
	p.eventLoop.SetTimeout(func(vm *goja.Runtime) { _ = resolve(goja.Undefined()) },
		time.Duration(seconds*float64(time.Second)))
	return p.vm.ToValue(promise)
}

// toolErrorConstructor is the sandbox's ToolError class.
func (p *programRuntime) toolErrorConstructor() goja.Value {
	constructor, _ := p.vm.RunString(`(function ToolError(message, options) {
		options = options || {};
		const error = new Error(message);
		error.name = "ToolError";
		error.code = options.code;
		error.tool = options.tool;
		if (options.details !== undefined && options.details !== null) error.details = options.details;
		if (options.structuredContent !== undefined) error.structuredContent = options.structuredContent;
		return error;
	})`)
	return constructor
}

// toolErrorValue is the ToolError a failed call rejects with.
func (p *programRuntime) toolErrorValue(err programError) goja.Value {
	constructor, _ := goja.AssertFunction(p.vm.Get("ToolError"))
	value, _ := constructor(goja.Undefined(), p.vm.ToValue(err.Message), p.vm.ToValue(map[string]any{
		"code": err.Code, "tool": err.Tool, "details": err.Details}))
	return value
}

// collected turns main()'s outcome into the result's "result" member.
func (p *programRuntime) collected(value goja.Value, rejected goja.Value) (programCollected, error) {
	if rejected != nil {
		return programCollected{Type: "error", Error: p.serializeError(rejected)}, nil
	}
	encoded, err := p.jsonValue(value)
	if err != nil {
		return programCollected{Type: "error", Error: &programError{Name: "Error", Message: "the result is not JSON: " +
			err.Error()}}, nil
	}
	return programCollected{Type: "success", Value: encoded}, nil
}

// jsonValue is the JSON of a program value, as the harness's __serialize (JSON.parse(JSON.stringify(value))).
func (p *programRuntime) jsonValue(value goja.Value) (json.RawMessage, error) {
	if value == nil || goja.IsUndefined(value) {
		return json.RawMessage("null"), nil
	}
	stringify, ok := goja.AssertFunction(p.vm.Get("JSON").ToObject(p.vm).Get("stringify"))
	if !ok {
		return json.RawMessage("null"), nil
	}
	encoded, err := stringify(goja.Undefined(), value)
	if err != nil {
		return nil, err
	}
	if goja.IsUndefined(encoded) {
		return json.RawMessage("null"), nil
	}
	return json.RawMessage(encoded.String()), nil
}

// serializeError is the harness's __serializeError: a ToolError keeps its code, tool and details.
func (p *programRuntime) serializeError(value goja.Value) *programError {
	if value == nil || goja.IsUndefined(value) {
		return &programError{Name: "Error", Message: "<nil>"}
	}
	if object, ok := value.(*goja.Object); ok {
		m := map[string]any{}
		for _, key := range []string{"name", "message", "stack", "code", "tool"} {
			if v := object.Get(key); v != nil && !goja.IsUndefined(v) {
				m[key] = v.Export()
			}
		}
		if v := object.Get("details"); v != nil && !goja.IsUndefined(v) {
			m["details"] = v.Export()
		}
		if len(m) > 0 {
			return serializeErrorMap(m)
		}
	}
	exported := value.Export()
	if err, ok := exported.(error); ok {
		return &programError{Name: "Error", Message: err.Error()}
	}
	if m, ok := exported.(map[string]any); ok {
		return serializeErrorMap(m)
	}
	return &programError{Name: "Error", Message: fmt.Sprint(exported)}
}

func serializeErrorMap(m map[string]any) *programError {
	out := &programError{Name: "Error", Message: fmt.Sprint(m["message"])}
	if name, ok := m["name"].(string); ok && name != "" {
		out.Name = name
	}
	if message, ok := m["message"].(string); ok {
		out.Message = message
	}
	if stack, ok := m["stack"].(string); ok {
		out.Stack = stack
	}
	if code, ok := m["code"].(string); ok {
		out.Code = code
	}
	if tool, ok := m["tool"].(string); ok {
		out.Tool = tool
	}
	if details, ok := m["details"]; ok && details != nil {
		if encoded, marshalErr := json.Marshal(details); marshalErr == nil {
			out.Details = encoded
		}
	}
	return out
}

// failure maps a VM error to the message the model reads.
func (p *programRuntime) failure(err error) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) || errors.As(err, &programBudgetError{}) {
		return fmt.Errorf("%s: the program's time budget ran out", programBudgetCode)
	}
	if exception, ok := err.(*goja.Exception); ok {
		if message := exception.Value(); message != nil && message != goja.Undefined() {
			if object, isObject := message.(*goja.Object); isObject {
				if msg := object.Get("message"); msg != nil && msg != goja.Undefined() {
					return errors.New(msg.String())
				}
			}
			return errors.New(message.String())
		}
	}
	return err
}
