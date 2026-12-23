package tests

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/app"
)

// goTool is the go command the tests that build a project use: `go` on the PATH. Under Bazel the sandbox has
// no plain go (the SDK's wrapper shells out to Bazel and the sandbox has no module cache), so those tests skip.
func goTool() string { return "go" }

// requireGoTool skips a test that builds a Go project when no go command can run it.
func requireGoTool(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a Go project")
	}
	if _, err := exec.LookPath(goTool()); err != nil {
		t.Skip("builds a Go project: no go command on the PATH")
	}
}

// moduleRoot is the repository's root, which a test project replaces the SDK module with.
func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	return root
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

// writeProject writes a Go agent project that builds against this repository.
func writeProject(t *testing.T, name, body string) string {
	t.Helper()
	folder := t.TempDir()
	goMod := "module " + name + "\n\ngo 1.26\n\nrequire github.com/tguidoux/mistralai-agents-go v1.2.1\n\nreplace github.com/tguidoux/mistralai-agents-go => " +
		moduleRoot(t) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(folder, "go.mod"), []byte(goMod), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "main.go"), []byte(body), 0o644))
	// As `agents init` does: resolve the dependencies so the project builds.
	cmd := exec.Command(goTool(), "mod", "tidy")
	cmd.Dir = folder
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "go mod tidy: %s", output)
	return folder
}

const helloAgent = `package main

import (
	"context"
	"log"

	"github.com/tguidoux/mistralai-agents-go/agents"
	_ "github.com/tguidoux/mistralai-agents-go/agents/serve"
)

func main() {
	agent, err := agents.New("mistral-large-latest", agents.WithName("hello"),
		agents.WithInstructions("Say hello."))
	if err != nil {
		log.Fatal(err)
	}
	if err := agents.Serve(context.Background(), agent); err != nil {
		log.Fatal(err)
	}
}
`

func TestLoadAppBuildsTheProjectAndReadsItsAgent(t *testing.T) {
	requireGoTool(t)
	folder := writeProject(t, "hello", helloAgent)
	loaded, err := app.LoadApp(context.Background(), folder)
	require.NoError(t, err)
	assert.Equal(t, "hello", loaded.Name)
	assert.Equal(t, "mistral-large-latest", loaded.Description.Model)
	require.NotNil(t, loaded.Description.Instructions)
	assert.Equal(t, "Say hello.", *loaded.Description.Instructions)
	require.NotNil(t, loaded.Description.Deploy)
	assert.Equal(t, "mistral-large-latest", loaded.Description.Deploy.HarnessConfig.ModelName)
	assert.True(t, loaded.Description.Deploy.HasCode)
	assert.FileExists(t, loaded.Binary)
}

func TestLoadAppRefusesAProjectWithoutAMainGo(t *testing.T) {
	folder := t.TempDir()
	_, err := app.LoadApp(context.Background(), folder)
	require.Error(t, err)
	var projectErr *app.AgentProjectError
	require.ErrorAs(t, err, &projectErr)
	assert.Contains(t, projectErr.Message, "No agent found in")
}

func TestLoadAppRefusesAFile(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "main.go")
	require.NoError(t, os.WriteFile(path, []byte("package main"), 0o644))
	_, err := app.LoadApp(context.Background(), path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a file. Pass the project folder that holds it instead")
}

func TestLoadAppRefusesAnAgentWithoutAName(t *testing.T) {
	requireGoTool(t)
	body := `package main

import (
	"context"
	"log"

	"github.com/tguidoux/mistralai-agents-go/agents"
	_ "github.com/tguidoux/mistralai-agents-go/agents/serve"
)

func main() {
	agent, err := agents.New("mistral-large-latest")
	if err != nil {
		log.Fatal(err)
	}
	_ = agents.Serve(context.Background(), agent)
}
`
	folder := writeProject(t, "nameless", body)
	_, err := app.LoadApp(context.Background(), folder)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must set an explicit name")
}

func TestLoadAppReportsABuildFailure(t *testing.T) {
	requireGoTool(t)
	folder := writeProject(t, "broken", "package main\n\nfunc main() { undefined() }\n")
	_, err := app.LoadApp(context.Background(), folder)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Cannot build")
}

func TestDescribeReadsTheAgentItself(t *testing.T) {
	tool, err := agents.NewTool("get_weather", func(ctx context.Context, in struct {
		City string `json:"city"`
	}) (string, error) {
		return "sunny in " + in.City, nil
	}, agents.ToolDescription("Weather for a city."))
	require.NoError(t, err)
	agent, err := agents.New("mistral-large-latest", agents.WithName("weather"), agents.WithTools(tool),
		agents.WithDescription("A weather agent."))
	require.NoError(t, err)
	description := agents.Describe(agent)
	assert.Equal(t, "weather", description.Name)
	assert.Equal(t, []string{"client.get_weather"}, description.Tools)
	require.NotNil(t, description.Description)
	assert.Equal(t, "A weather agent.", *description.Description)
	assert.Equal(t, agents.Version, description.SDKVersion)
}
