package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/initcmd"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/tests/gotool"
)

// agentsBinary is the built CLI, shared by the tests. Under Bazel it is a runfile of the test, at the
// location the BUILD file names under the test's runfiles root; under go test it is built once.
func agentsBinary(t *testing.T) string {
	t.Helper()
	if location := os.Getenv("AGENTS_CLI_BINARY"); location != "" {
		return runfile(t, location)
	}
	binary := filepath.Join(t.TempDir(), "agents")
	cmd := exec.Command(goTool(t), "build", "-o", binary, "github.com/tguidoux/mistral-agents-go-unofficial/cmd/agents")
	cmd.Dir = moduleRoot(t)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "go build the CLI: %s", output)
	return binary
}

// runfile is the path of a data dependency of the test under Bazel: $(rootpath) is relative to the runfiles
// root, which the test's own directory ends with.
func runfile(t *testing.T, rootpath string) string {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	i := strings.Index(self, ".runfiles/")
	require.True(t, i >= 0, "a data dependency's location is only known under Bazel: %s", rootpath)
	root := self[:i+len(".runfiles/")]
	candidate := filepath.Join(root, "_main", rootpath)
	if _, err := os.Stat(candidate); err != nil {
		// A data dependency of another repository is under its own name, not the workspace's.
		candidate = filepath.Join(root, rootpath)
	}
	_, err = os.Stat(candidate)
	require.NoError(t, err, "the data dependency is not a runfile of the test")
	return candidate
}

// goTool is the go command the tests that build a project use: `go` on the PATH, or under Bazel the hermetic
// Go SDK's, which gotool also puts first on the PATH of the CLI the tests run.
func goTool(t *testing.T) string {
	t.Helper()
	return gotool.Setup(t)
}

// requireGoTool skips a test that builds a Go project when no go command can run it.
func requireGoTool(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a Go project")
	}
	if _, err := exec.LookPath(goTool(t)); err != nil {
		t.Skip("builds a Go project: no go command on the PATH")
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	return gotool.ModuleRoot(t, "cmd/agents/tests")
}

// devEnv is the environment an init'd project needs before the SDK is published: it builds against this
// checkout.
func devEnv(t *testing.T) []string {
	t.Helper()
	return []string{"GOFLAGS=" + gotool.Flags(t), initcmd.LocalPathEnv + "=" + moduleRoot(t)}
}

// run runs the CLI and returns its combined output and exit code.
func run(t *testing.T, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(agentsBinary(t), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	output, err := cmd.CombinedOutput()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run the CLI: %v", err)
	}
	return string(output), code
}

// fakeControlPlane answers the Agents API routes the CLI uses. Its agents are set through add, which the
// server's handler reads under the same lock.
func fakeControlPlane(t *testing.T) (*httptest.Server, *fakeAgents) {
	t.Helper()
	listed := &fakeAgents{byName: map[string]*agentsclient.AgentDetailResponse{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/agents":
			items := []agentsclient.AgentResponse{}
			for _, agent := range listed.snapshot() {
				items = append(items, agentsclient.AgentResponse{AgentName: agent.AgentName, Source: agent.Source,
					IsActive: agent.IsActive, Managed: agent.Managed})
			}
			_ = json.NewEncoder(w).Encode(agentsclient.ListAgentsResponse{Items: items})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/agents/by-name/"):
			agent, ok := listed.snapshot()[strings.TrimPrefix(r.URL.Path, "/agents/by-name/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"detail":"not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(agent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/agents/"):
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, listed
}

// fakeAgents is the agents a fake control plane knows, safe to change while it serves.
type fakeAgents struct {
	mu     sync.Mutex
	byName map[string]*agentsclient.AgentDetailResponse
}

func (f *fakeAgents) add(agent *agentsclient.AgentDetailResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byName[agent.AgentName] = agent
}

func (f *fakeAgents) snapshot() map[string]*agentsclient.AgentDetailResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := make(map[string]*agentsclient.AgentDetailResponse, len(f.byName))
	for name, agent := range f.byName {
		copied[name] = agent
	}
	return copied
}

func TestVersionAndHelp(t *testing.T) {
	output, code := run(t, t.TempDir(), nil, "--version")
	require.Equal(t, 0, code)
	assert.Equal(t, "agents version "+agents.ModuleVersion+"\n", output)
	output, code = run(t, t.TempDir(), nil, "--help")
	require.Equal(t, 0, code)
	assert.Contains(t, output, "Run agents defined in Go.")
	for _, command := range []string{"init", "chat", "info", "list", "logs", "serve", "app-server", "deploy", "shutdown", "skills"} {
		assert.Contains(t, output, command, "the help lists %s", command)
	}
	assert.NotContains(t, output, "run-worker", "the worker commands stay hidden")
}

func TestInitCreatesAProjectThatBuilds(t *testing.T) {
	requireGoTool(t)
	dir := t.TempDir()
	output, code := run(t, dir, devEnv(t), "init", "--yes", "--no-git", "weather")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "Created weather/")
	assert.Contains(t, output, "Next steps")
	for _, name := range []string{"go.mod", "main.go", "Dockerfile", ".gitignore", "README.md", ".env"} {
		assert.FileExists(t, filepath.Join(dir, "weather", name))
	}
	// The project pins this SDK and builds.
	goMod, err := os.ReadFile(filepath.Join(dir, "weather", "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(goMod), "github.com/tguidoux/mistral-agents-go-unofficial v"+agents.ModuleVersion)
	cmd := exec.Command(goTool(t), "build", "-o", filepath.Join(t.TempDir(), "weather"), ".")
	cmd.Dir = filepath.Join(dir, "weather")
	cmd.Env = append(os.Environ(), devEnv(t)...)
	build, err := cmd.CombinedOutput()
	require.NoError(t, err, "go build the project: %s", build)
	// The .env holds no key, and a commented line to fill in.
	env, err := os.ReadFile(filepath.Join(dir, "weather", ".env"))
	require.NoError(t, err)
	assert.Equal(t, "# MISTRAL_API_KEY=\n", string(env))
}

func TestInitRefusesABadNameAndANonEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	_, code := run(t, dir, nil, "init", "--no-git", "Bad Name")
	assert.Equal(t, 1, code)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "taken"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "taken", "x"), []byte("x"), 0o644))
	_, code = run(t, dir, nil, "init", "--no-git", "taken")
	assert.Equal(t, 1, code)
}

func TestInitCommitsTheProjectInANewRepository(t *testing.T) {
	requireGoTool(t)
	dir := t.TempDir()
	output, code := run(t, dir, append(devEnv(t), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"), "init", "--yes", "weather")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "Created a git repository and committed the project")
	log := exec.Command("git", "log", "--oneline")
	log.Dir = filepath.Join(dir, "weather")
	out, err := log.Output()
	require.NoError(t, err)
	assert.Contains(t, string(out), "Create the agent with agents init")
}

func TestInfoShowsTheAgentOfAProject(t *testing.T) {
	requireGoTool(t)
	dir := t.TempDir()
	_, code := run(t, dir, devEnv(t), "init", "--yes", "--no-git", "weather")
	require.Equal(t, 0, code)
	output, code := run(t, filepath.Join(dir, "weather"), []string{"GOFLAGS=" + gotool.Flags(t)}, "info")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "weather  mistral-large-latest")
	assert.Contains(t, output, "instructions")
	assert.Contains(t, output, "client.get_weather")
}

func TestListPrintsTheWorkspaceAgents(t *testing.T) {
	server, listed := fakeControlPlane(t)
	listed.add(&agentsclient.AgentDetailResponse{AgentName: "weather", Source: "workspace", IsActive: true, Managed: true})
	listed.add(&agentsclient.AgentDetailResponse{AgentName: "notes", Source: "workspace"})
	env := []string{"MISTRAL_API_KEY=key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL=" + server.URL}
	output, code := run(t, t.TempDir(), env, "list")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "NAME     KIND      STATUS")
	assert.Contains(t, output, "weather  deployed  running")
	assert.Contains(t, output, "notes    served    not observed")
}

func TestListSaysWhenTheWorkspaceHasNoAgent(t *testing.T) {
	server, _ := fakeControlPlane(t)
	output, code := run(t, t.TempDir(), []string{"MISTRAL_API_KEY=key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL=" + server.URL}, "list")
	require.Equal(t, 0, code)
	assert.Contains(t, output, "No agents in this workspace.")
}

func TestShutdownShutsTheNamedVersionDown(t *testing.T) {
	server, listed := fakeControlPlane(t)
	listed.add(&agentsclient.AgentDetailResponse{AgentID: "ag-1", AgentName: "weather", DeploymentName: "weather",
		Source: "workspace", Managed: true, IsDefault: true})
	env := []string{"MISTRAL_API_KEY=key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL=" + server.URL}
	output, code := run(t, t.TempDir(), env, "shutdown", "--yes", "weather")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "Agent weather is shut down. Sessions can no longer reach it.")
	assert.Contains(t, output, "Its deployment weather was deleted.")
	_, code = run(t, t.TempDir(), env, "shutdown", "weather", "--agent-id", "ag-1")
	assert.Equal(t, 1, code)
}

func TestLogsPrintADeployedAgentsLines(t *testing.T) {
	server, listed := fakeControlPlane(t)
	listed.add(&agentsclient.AgentDetailResponse{AgentID: "ag-1", AgentName: "weather", DeploymentName: "weather",
		Source: "workspace", Managed: true})
	logs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"body":"hello","log_attributes":{"stream":"stdout"}}]}`))
	}))
	t.Cleanup(logs.Close)
	env := []string{"MISTRAL_API_KEY=key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL=" + server.URL,
		"AGENTS_SDK_DEPLOY_WORKFLOW_DEPLOYMENTS_URL=" + logs.URL}
	output, code := run(t, t.TempDir(), env, "logs", "weather")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "hello")
	_, code = run(t, t.TempDir(), env, "logs", "weather", "--level", "verbose")
	assert.Equal(t, 1, code)
}

func TestSkillsAddInstallsABundledSkill(t *testing.T) {
	dir := t.TempDir()
	output, code := run(t, dir, nil, "skills", "add", "migrate-1.1")
	require.Equal(t, 0, code, output)
	assert.Contains(t, output, "Added .agents/skills/migrate-1-1/SKILL.md")
	assert.FileExists(t, filepath.Join(dir, ".agents", "skills", "migrate-1-1", "SKILL.md"))
	output, code = run(t, dir, nil, "skills", "add", "migrate-1.1")
	require.Equal(t, 0, code)
	assert.Contains(t, output, "is up to date")
	_, code = run(t, dir, nil, "skills", "add", "nope")
	assert.Equal(t, 1, code)
}

func TestRunWorkerSaysTheWorkerIsNotAvailable(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644))
	_, code := run(t, dir, []string{"MISTRAL_API_KEY=key"}, "run-worker")
	assert.Equal(t, 1, code)
	_, code = run(t, dir, nil, "run-shared-worker")
	assert.Equal(t, 1, code)
}

// TestEnvFileGoesBeforeTheCommand runs the commands `agents init` tells the user to run, with --env-file before
// the command: the flag is the root's, so every command reads it.
func TestEnvFileGoesBeforeTheCommand(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(envFile, []byte("MISTRAL_API_KEY=from-the-file\n"), 0o600))
	cmd := exec.Command(agentsBinary(t), "--env-file", envFile, "skills", "--help")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

// TestAnErrorNoCommandPrintedIsShown runs the CLI with a flag it does not have: cobra's error, which the root
// silences so that a command's own message is not repeated, is printed instead of an empty failure.
func TestAnErrorNoCommandPrintedIsShown(t *testing.T) {
	cmd := exec.Command(agentsBinary(t), "--no-such-flag", "info")
	output, err := cmd.CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(output), "unknown flag: --no-such-flag")
}
