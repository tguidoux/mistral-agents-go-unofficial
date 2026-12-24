package tests

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/bashkit"
)

func run(t *testing.T, command string) bashkit.Result {
	t.Helper()
	interpreter := bashkit.NewInterpreter(bashkit.NewFileSystem(), nil, "", bashkit.Limits{Timeout: 5 * time.Second})
	return interpreter.Execute(context.Background(), command)
}

func TestInterpreterRunsShellLanguage(t *testing.T) {
	result := run(t, `x=3; y=4; echo "sum: $((x + y))"; for i in 1 2 3; do printf '%s ' "$i"; done; echo`)
	assert.Equal(t, 0, result.ExitCode, result.Stderr)
	assert.Equal(t, "sum: 7\n1 2 3 \n", result.Stdout)

	result = run(t, `if [ -d /workspace ]; then echo dir; else echo nodir; fi`)
	assert.Equal(t, "dir\n", result.Stdout)

	result = run(t, `f() { echo "fn $1"; }; f hello`)
	assert.Equal(t, "fn hello\n", result.Stdout)
}

func TestInterpreterFiles(t *testing.T) {
	interpreter := bashkit.NewInterpreter(bashkit.NewFileSystem(), nil, "", bashkit.Limits{Timeout: 5 * time.Second})
	run := func(command string) bashkit.Result {
		return interpreter.Execute(context.Background(), command)
	}
	result := run(`mkdir -p /workspace/sub && echo "hello world" > /workspace/sub/a.txt && cat /workspace/sub/a.txt | wc -c`)
	assert.Equal(t, 0, result.ExitCode, result.Stderr)
	assert.Contains(t, result.Stdout, "12")

	result = run(`echo one > /workspace/l.txt; echo two >> /workspace/l.txt; cat /workspace/l.txt`)
	assert.Equal(t, "one\ntwo\n", result.Stdout)

	result = run(`printf '%s\n' alpha beta gamma > /workspace/w.txt; sed -n '2p' /workspace/w.txt`)
	assert.Equal(t, "beta\n", result.Stdout)

	result = run(`grep -q beta /workspace/w.txt && echo found`)
	assert.Equal(t, "found\n", result.Stdout)

	result = run(`echo hi > /workspace/h.txt; head -c 2 /workspace/h.txt | base64`)
	assert.Equal(t, "aGk=\n", result.Stdout)

	result = run(`ls /workspace | sort | tr '\n' ' '`)
	assert.Contains(t, result.Stdout, "h.txt")
	assert.Contains(t, result.Stdout, "w.txt")
}

func TestInterpreterMissingCommand(t *testing.T) {
	result := run(t, `no_such_command_xyz`)
	assert.Equal(t, 127, result.ExitCode)
	assert.Contains(t, result.Stderr, "command not found")
}

func TestInterpreterTimeout(t *testing.T) {
	interpreter := bashkit.NewInterpreter(bashkit.NewFileSystem(), nil, "", bashkit.Limits{Timeout: 200 * time.Millisecond})
	result := interpreter.Execute(context.Background(), `while :; do :; done`)
	assert.Equal(t, 124, result.ExitCode)
	assert.True(t, result.TimedOut)
}
