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
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/tests/gotool"
)

// goTool is the go command the tests that build a project use: `go` on the PATH, or under Bazel the hermetic
// Go SDK's (see gotool).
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

// moduleRoot is the repository's root, which a test project replaces the SDK module with.
func moduleRoot(t *testing.T) string {
	t.Helper()
	return gotool.ModuleRoot(t, "internal/app/tests")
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
	goMod := "module " + name + "\n\ngo 1.26\n\nrequire github.com/tguidoux/mistral-agents-go-unofficial v1.2.1\n\nreplace github.com/tguidoux/mistral-agents-go-unofficial => " +
		moduleRoot(t) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(folder, "go.mod"), []byte(goMod), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "main.go"), []byte(body), 0o644))
	// As `agents init` does: resolve the dependencies so the project builds.
	cmd := exec.Command(goTool(t), "mod", "tidy")
	cmd.Dir = folder
	cmd.Env = append(os.Environ(), "GOFLAGS="+gotool.Flags(t))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "go mod tidy: %s", output)
	return folder
}

const helloAgent = `package main

import (
	"context"
	"log"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	_ "github.com/tguidoux/mistral-agents-go-unofficial/agents/serve"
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

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	_ "github.com/tguidoux/mistral-agents-go-unofficial/agents/serve"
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

// fakeGo writes a go command whose build writes a binary that describes an agent named name.
func fakeGo(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	binary := "#!/bin/sh\necho '{\"name\":\"" + name + "\",\"model\":\"mistral-large-latest\"}'\n"
	script := "#!/bin/sh\n# go build -o <binary> .\ncat > \"$3\" <<'EOF_BINARY'\n" + binary + "EOF_BINARY\nchmod +x \"$3\"\n"
	path := filepath.Join(dir, "go")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

// TestLoadedAppRemovesItsBuildDirectory checks that the binary the loader builds goes with the loaded app, and
// that a load that fails after the build leaves nothing behind.
func TestLoadedAppRemovesItsBuildDirectory(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	project := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(project, "main.go"), []byte("package main\n"), 0o644))
	builds := func() []string {
		matches, err := filepath.Glob(filepath.Join(tmp, "agents-project-*"))
		require.NoError(t, err)
		return matches
	}

	loaded, err := (&app.Loader{Go: fakeGo(t, "hello")}).Load(context.Background(), project)
	require.NoError(t, err)
	assert.Equal(t, "hello", loaded.Name)
	assert.FileExists(t, loaded.Binary)
	assert.Len(t, builds(), 1)
	loaded.Close()
	loaded.Close()
	assert.Empty(t, builds(), "Close removes the build directory")

	_, err = (&app.Loader{Go: fakeGo(t, "")}).Load(context.Background(), project)
	require.Error(t, err)
	assert.Empty(t, builds(), "a refused agent leaves no build behind")
}
