package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// The background process tools (Python harness runtime/tools/processes.py): process_start, process_output,
// process_wait, process_stop and process_dispose. They need a sandbox that keeps processes between commands
// ([BackgroundProcesses]); one that does not offers none.

// ProcessHolder is the sandbox the process tools run on: commands and files, and background processes.
type ProcessHolder interface {
	Commands
	// StartProcess starts a command in the background and returns its ID.
	StartProcess(ctx context.Context, command string, cwd string, env map[string]string) (string, error)
	// ProcessOutput returns what a process wrote since the last call, and whether it ended.
	ProcessOutput(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error)
	// ProcessWait waits for a process to end, or for the timeout.
	ProcessWait(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error)
	// StopProcess ends a process.
	StopProcess(ctx context.Context, id string) error
	// DisposeProcess forgets a process that ended.
	DisposeProcess(ctx context.Context, id string) error
}

// ProcessTools returns the background process tools of sandbox, or nil when it keeps no process.
func ProcessTools(sandbox ProcessHolder) []Tool {
	return processToolsOn(sandbox)
}

func processTools(t *Tools) []Tool {
	holder, ok := t.sandbox.(ProcessHolder)
	if !ok {
		return nil
	}
	return processToolsOn(holder)
}

func processToolsOn(holder ProcessHolder) []Tool {
	start := Tool{ID: "process.start", Name: "process_start",
		Description: "Start a command in the background and return its ID. Read its output with process_output.",
		InputSchema: objectSchema(`"command":{"type":"string"},"cwd":{"type":"string"},`+
			`"timeout_seconds":{"type":"integer","minimum":1}`, "command"),
		Run: func(ctx context.Context, arguments json.RawMessage) Outcome {
			input, failed := decode[struct {
				Command        string            `json:"command"`
				Cwd            string            `json:"cwd"`
				Env            map[string]string `json:"env"`
				TimeoutSeconds *int              `json:"timeout_seconds"`
			}](arguments)
			if failed != nil {
				return *failed
			}
			id, err := holder.StartProcess(ctx, input.Command, input.Cwd, input.Env)
			if err != nil {
				return failure(CodeToolFailed, err.Error())
			}
			return success(fmt.Sprintf("Started process %s", id), map[string]any{"process_id": id, "status": "running"})
		}}
	output := Tool{ID: "process.output", Name: "process_output",
		Description: "Read what a background process wrote since the last call.",
		InputSchema: objectSchema(`"process_id":{"type":"string"},"wait_ms":{"type":"integer","minimum":0}`, "process_id"),
		Run: func(ctx context.Context, arguments json.RawMessage) Outcome {
			input, failed := decode[struct {
				ProcessID string `json:"process_id"`
				WaitMs    int    `json:"wait_ms"`
			}](arguments)
			if failed != nil {
				return *failed
			}
			status, err := holder.ProcessOutput(ctx, input.ProcessID, time.Duration(input.WaitMs)*time.Millisecond)
			if err != nil {
				return failure(CodeToolFailed, err.Error())
			}
			return successProcessStatus(status)
		}}
	wait := Tool{ID: "process.wait", Name: "process_wait",
		Description: "Wait for a background process to end, or for timeout_ms, and return its status.",
		InputSchema: objectSchema(`"process_id":{"type":"string"},"timeout_ms":{"type":"integer","minimum":0}`, "process_id"),
		Run: func(ctx context.Context, arguments json.RawMessage) Outcome {
			input, failed := decode[struct {
				ProcessID string `json:"process_id"`
				TimeoutMs int    `json:"timeout_ms"`
			}](arguments)
			if failed != nil {
				return *failed
			}
			status, err := holder.ProcessWait(ctx, input.ProcessID, time.Duration(input.TimeoutMs)*time.Millisecond)
			if err != nil {
				return failure(CodeToolFailed, err.Error())
			}
			return successProcessStatus(status)
		}}
	stop := Tool{ID: "process.stop", Name: "process_stop",
		Description: "End a background process.",
		InputSchema: objectSchema(`"process_id":{"type":"string"}`, "process_id"),
		Run: func(ctx context.Context, arguments json.RawMessage) Outcome {
			input, failed := decode[struct {
				ProcessID string `json:"process_id"`
			}](arguments)
			if failed != nil {
				return *failed
			}
			if err := holder.StopProcess(ctx, input.ProcessID); err != nil {
				return failure(CodeToolFailed, err.Error())
			}
			return success(fmt.Sprintf("Stopped process %s", input.ProcessID), map[string]any{"stopped": true})
		}}
	dispose := Tool{ID: "process.dispose", Name: "process_dispose",
		Description: "Forget a background process that ended.",
		InputSchema: objectSchema(`"process_id":{"type":"string"}`, "process_id"),
		Run: func(ctx context.Context, arguments json.RawMessage) Outcome {
			input, failed := decode[struct {
				ProcessID string `json:"process_id"`
			}](arguments)
			if failed != nil {
				return *failed
			}
			if err := holder.DisposeProcess(ctx, input.ProcessID); err != nil {
				return failure(CodeToolFailed, err.Error())
			}
			return success(fmt.Sprintf("Disposed process %s", input.ProcessID), map[string]any{"disposed": true})
		}}
	return []Tool{start, output, wait, stop, dispose}
}

func successProcessStatus(status ProcessStatus) Outcome {
	result := map[string]any{"process_id": status.ID, "stdout": status.Stdout, "stderr": status.Stderr,
		"running": status.Running}
	if status.ExitCode != nil {
		result["exit_code"] = *status.ExitCode
	}
	encoded, _ := json.Marshal(result)
	return Outcome{Content: string(encoded), Structured: encoded}
}

// ProcessCommand is the shell helper a sandbox that only runs commands uses to keep a process in the background:
// it starts the command with nohup, writing its output to a file, and prints its PID.
const ProcessCommand = "nohup"

// StartProcessCommand builds the command that starts command in the background under a shell-only sandbox, writing
// its output to logFile, and prints the PID.
func StartProcessCommand(command, logFile string) string {
	return ShellJoin("sh", "-c", "( "+command+" ) > "+ShellQuote(logFile)+" 2>&1 & echo $!")
}

// ProcessOutputCommand reads what a process wrote to logFile since offset bytes.
func ProcessOutputCommand(logFile string, offset int64) string {
	return fmt.Sprintf("tail -c +%d %s", offset+1, ShellQuote(logFile))
}

// ProcessWaitCommand reports whether a PID still runs.
func ProcessWaitCommand(pid string) string {
	return "kill -0 " + ShellQuote(pid) + " 2>/dev/null && echo running || echo done"
}
