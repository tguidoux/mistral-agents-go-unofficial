package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
)

// The loader (Python loader.py): resolve a project directory into the agent the CLI runs. A Go project is a
// Go module whose main.go builds an agent and hands it to agents.Serve; the CLI builds that binary and runs it
// in the describe mode, where it prints what the agent declares as one JSON line.

// DefaultEntrypoint is the file a single-file agent needs: main.go at the project's root.
const DefaultEntrypoint = "main.go"

// AgentApp is a loaded project: what its agent declares, and where the project is.
type AgentApp struct {
	// Name is the agent's name.
	Name string
	// Root is the project's directory.
	Root string
	// Description is what the project's binary said about its agent.
	Description *agents.Description
	// Binary is the project's built binary, which the CLI runs in its other modes. Close removes it.
	Binary string
	// buildDir is the temporary directory the loader built Binary in, or "".
	buildDir string
	// ProjectSkills are the skills the project ships, as the catalog `agents info` and the deploy payload read.
	ProjectSkills []ProjectSkill
}

// Close removes the binary the loader built for the app. The app's binary cannot run after it.
func (a *AgentApp) Close() {
	if a == nil || a.buildDir == "" {
		return
	}
	_ = os.RemoveAll(a.buildDir)
	a.buildDir = ""
}

// ProjectSkill is a skill the project ships.
type ProjectSkill struct {
	Name        string
	Description string
}

// Loader builds and runs a project's binary. The zero value builds with the Go toolchain on the PATH.
type Loader struct {
	// Go is the go command; "go" by default.
	Go string
	// BuildTimeout bounds one build; 0 for 5 minutes.
	BuildTimeout time.Duration
	// RunTimeout bounds one run of the project's binary; 0 for 2 minutes.
	RunTimeout time.Duration
	// GOFLAGS is passed to the build as GOFLAGS.
	GOFLAGS string
	// BuildCommand, when set, replaces `go build -o <binary> .`: it returns the binary it built.
	BuildCommand func(ctx context.Context, root string) (string, error)
	// Describe, when set, replaces the run of the project's binary: it returns what the agent declares.
	Describe func(ctx context.Context, root string) (*agents.Description, error)
}

// LoadApp resolves a project directory into the agent the CLI runs.
func LoadApp(ctx context.Context, root string) (*AgentApp, error) {
	return (&Loader{}).Load(ctx, root)
}

// Load builds the project at root and reads what its agent declares. The caller closes the app once it no longer
// runs its binary.
func (l *Loader) Load(ctx context.Context, root string) (_ *AgentApp, err error) {
	if info, err := os.Stat(root); err == nil && !info.IsDir() {
		return nil, projectError("%s is a file. Pass the project folder that holds it instead: %s", root,
			absPath(filepath.Dir(root)))
	}
	if _, err := os.Stat(filepath.Join(root, DefaultEntrypoint)); err != nil {
		return nil, projectError("No agent found in %s. Put one in main.go: build the agent with "+
			"`agents.New(model, agents.WithName(...))` and end with `agents.Serve(ctx, agent)`.", absPath(root))
	}
	var binary, buildDir string
	var description *agents.Description
	if l.Describe != nil {
		description, err = l.Describe(ctx, root)
		if err != nil {
			return nil, err
		}
	} else {
		binary, err = l.build(ctx, root)
		if err != nil {
			return nil, err
		}
		if l.BuildCommand == nil {
			buildDir = filepath.Dir(binary)
			defer func() {
				if err != nil {
					_ = os.RemoveAll(buildDir)
				}
			}()
		}
		description, err = l.describe(ctx, root, binary)
		if err != nil {
			return nil, err
		}
	}
	if description.Name == "" || description.Name == agents.DefaultAgentName {
		return nil, missingAgentName(root)
	}
	if agentsclient.IsReservedAgentName(description.Name) {
		return nil, reservedAgentName(description.Name)
	}
	app := &AgentApp{Name: description.Name, Root: root, Description: description, Binary: binary, buildDir: buildDir}
	for _, skill := range description.Skills {
		app.ProjectSkills = append(app.ProjectSkills, ProjectSkill{Name: skill.Name, Description: skill.Description})
	}
	return app, nil
}

// build compiles the project into a binary in a temporary directory.
func (l *Loader) build(ctx context.Context, root string) (string, error) {
	if l.BuildCommand != nil {
		return l.BuildCommand(ctx, root)
	}
	goCommand := l.Go
	if goCommand == "" {
		goCommand = "go"
	}
	dir, err := os.MkdirTemp("", "agents-project-")
	if err != nil {
		return "", err
	}
	binary := filepath.Join(dir, "agent")
	ctx, cancel := l.withTimeout(ctx, l.BuildTimeout, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, goCommand, "build", "-o", binary, ".")
	cmd.Dir = root
	if l.GOFLAGS != "" {
		cmd.Env = append(os.Environ(), "GOFLAGS="+l.GOFLAGS)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", projectError("Cannot build %s: %v\n%s", root, err, strings.TrimSpace(string(output)))
	}
	return binary, nil
}

// describe runs the project's binary in the describe mode and reads what it prints.
func (l *Loader) describe(ctx context.Context, root, binary string) (*agents.Description, error) {
	ctx, cancel := l.withTimeout(ctx, l.RunTimeout, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), agents.ServeModeEnv+"="+agents.ServeModeDescribe)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, projectError("Cannot load the agent from %s: %v", root, exitReason(err))
	}
	line := strings.TrimSpace(stdout.String())
	if line == "" {
		return nil, projectError("%s printed nothing about its agent: its main.go must call agents.Serve(ctx, agent).",
			DefaultEntrypoint)
	}
	var description agents.Description
	if err := json.Unmarshal([]byte(line), &description); err != nil {
		return nil, projectError("%s did not describe its agent as the CLI expects (%v): its main.go must call "+
			"agents.Serve(ctx, agent).", DefaultEntrypoint, err)
	}
	return &description, nil
}

func (l *Loader) withTimeout(ctx context.Context, configured, fallback time.Duration) (context.Context, context.CancelFunc) {
	if configured <= 0 {
		configured = fallback
	}
	return context.WithTimeout(ctx, configured)
}

func exitReason(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Sprintf("exit status %s", exitErr.String())
	}
	return err.Error()
}

// absPath is root made absolute, for messages.
func absPath(root string) string {
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}
