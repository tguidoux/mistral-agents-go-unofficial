package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

// gitProject is a project committed in a git repository whose origin tracks a GitHub URL, pushed.
func gitProject(t *testing.T, files map[string]string) string {
	t.Helper()
	folder := t.TempDir()
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(folder, name), []byte(content), 0o644))
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = folder
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@t")
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, output)
	}
	git("init", "--quiet", "-b", "main")
	git("add", "--all")
	git("commit", "--quiet", "-m", "init")
	git("remote", "add", "origin", "https://github.com/example/weather.git")
	// The branch tracks a remote branch at the same commit: nothing is left unpushed.
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("config", "branch.main.remote", "origin")
	git("config", "branch.main.merge", "refs/heads/main")
	return folder
}

// stubLoader loads a project without building it: the deploy plan only reads what the agent declares.
func stubLoader(description *agents.Description) *app.Loader {
	return &app.Loader{Describe: func(context.Context, string) (*agents.Description, error) { return description, nil }}
}

func TestPlanDeploySendsTheGitContextAndTheConfiguration(t *testing.T) {
	plane := newControlPlane(t)
	folder := gitProject(t, map[string]string{"go.mod": "module weather\n\ngo 1.26\n", "main.go": "package main\n", "Dockerfile": "FROM x\n"})
	deploy := &agents.DeployConfiguration{HarnessConfig: &agents.DeployHarnessConfig{ModelName: "mistral-large-latest"},
		Connectors: []agents.DeployConnector{}, MCPServers: []agents.DeployMCPServer{}, HasCode: true}
	plan, err := app.PlanDeploy(context.Background(), folder, app.PlanOptions{
		Env: app.Env{"MISTRAL_API_KEY": "key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": plane.URL}, Loader: stubLoader(
			&agents.Description{Name: "weather", Model: "mistral-large-latest", Deploy: deploy}),
	})
	require.NoError(t, err)
	assert.Equal(t, "weather", plan.AgentName)
	require.NotNil(t, plan.Spec)
	assert.Equal(t, "https://github.com/example/weather", plan.Spec.GitHubURL)
	assert.Len(t, plan.Spec.Revision, 40)
	assert.Empty(t, plan.UncommittedChanges)

	response, err := app.CreateDeployment(context.Background(), plan, nil)
	require.NoError(t, err)
	assert.Equal(t, "ag-1", response.AgentID)
	require.Len(t, plane.created, 1)
	assert.Equal(t, "weather", plane.created[0].AgentName)
	assert.Equal(t, "https://github.com/example/weather", *plane.created[0].GithubURL)
	assert.Equal(t, "mistral-large-latest", plane.created[0].HarnessConfig.ModelName)
	// has_code is a must-understand setting whose default is true: it is left out at its default.
	_, sent := plane.createdBodies[0]["has_code"]
	assert.False(t, sent, "a Go agent always has code, so the control plane assumes it")
}

func TestPlanDeployRefusesAProjectOutsideGit(t *testing.T) {
	folder := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(folder, "Dockerfile"), []byte("FROM x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "main.go"), []byte("package main\n"), 0o644))
	_, err := app.PlanDeploy(context.Background(), folder, app.PlanOptions{
		Env:    app.Env{"MISTRAL_API_KEY": "key"},
		Loader: stubLoader(&agents.Description{Name: "weather", Deploy: &agents.DeployConfiguration{}}),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not in a git repository")
}

func TestPlanDeployNamesTheMissingDockerfile(t *testing.T) {
	folder := gitProject(t, map[string]string{"go.mod": "module weather\n\ngo 1.26\n", "main.go": "package main\n"})
	_, err := app.PlanDeploy(context.Background(), folder, app.PlanOptions{
		Env:    app.Env{"MISTRAL_API_KEY": "key"},
		Loader: stubLoader(&agents.Description{Name: "weather", Deploy: &agents.DeployConfiguration{}}),
	})
	require.Error(t, err)
	var missing *app.BuildFilesMissing
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, []string{"Dockerfile"}, missing.Names)
	written, err := app.WriteBuildFiles(missing.Project, "Dockerfile")
	require.NoError(t, err)
	assert.Equal(t, []string{"Dockerfile"}, written)
	assert.FileExists(t, filepath.Join(folder, "Dockerfile"))
}

func TestPlanDeployRefusesAnUnboundSecret(t *testing.T) {
	folder := gitProject(t, map[string]string{"go.mod": "module weather\n\ngo 1.26\n", "main.go": "package main\n", "Dockerfile": "FROM x\n"})
	_, err := app.PlanDeploy(context.Background(), folder, app.PlanOptions{
		Env:    app.Env{"MISTRAL_API_KEY": "key"},
		Loader: stubLoader(&agents.Description{Name: "weather", Deploy: &agents.DeployConfiguration{SecretNames: []string{"TOKEN"}}}),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Secrets TOKEN have no reference")
	plan, err := app.PlanDeploy(context.Background(), folder, app.PlanOptions{
		Env:            app.Env{"MISTRAL_API_KEY": "key"},
		SecretBindings: []string{"TOKEN=secret:workspace:MY_TOKEN"},
		Loader:         stubLoader(&agents.Description{Name: "weather", Deploy: &agents.DeployConfiguration{SecretNames: []string{"TOKEN"}}}),
	})
	require.NoError(t, err)
	require.Len(t, plan.SecretBindings, 1)
	assert.Equal(t, "secret:workspace:MY_TOKEN", plan.SecretBindings[0].Reference)
}

func TestParseSecretBindingsRefusesASecretValue(t *testing.T) {
	_, err := app.ParseSecretBindings([]string{"TOKEN=sk-1234"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "sk-1234", "the rejected value is never echoed")
	_, err = app.ParseSecretBindings([]string{"TOKEN"})
	require.Error(t, err)
	assert.Equal(t, "--secret-binding must be ENV_VAR=secret:workspace:NAME", err.Error())
}

func TestWaitUntilActiveReportsProgressUntilLive(t *testing.T) {
	plane := newControlPlane(t)
	reads := 0
	plane.agents["ag-1"] = agentsclient.AgentDetailResponse{AgentID: "ag-1", AgentName: "weather", IsActive: false,
		BuildPhase: stringPointer("running")}
	plane.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		agent := plane.agents["ag-1"]
		if reads >= 3 {
			agent.IsActive = true
			agent.BuildPhase = stringPointer("succeeded")
		}
		plane.writeJSON(t, w, agent)
	})
	client, err := agentsclient.New(plane.URL, "key", nil)
	require.NoError(t, err)
	defer client.Close()
	var labels []string
	elapsed, err := app.WaitUntilActive(context.Background(), client, "ag-1", 10, 0.01,
		func(progress app.DeployProgress, _ float64) { labels = append(labels, progress.Label) }, "", nil)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, elapsed, 0.0)
	assert.Contains(t, labels, "Building image")
	assert.Contains(t, labels, "Deployment active")
}

func TestProgressFromStatusWordsEachPhase(t *testing.T) {
	status := func(phase, rollout *string, active bool) *agentsclient.AgentDetailResponse {
		return &agentsclient.AgentDetailResponse{BuildPhase: phase, RolloutStatus: rollout, IsActive: active}
	}
	assert.Equal(t, "Build failed", app.ProgressFromStatus(status(stringPointer("failed"), nil, false), "", nil).Label)
	assert.Equal(t, "Rollout failed", app.ProgressFromStatus(status(nil, stringPointer("failed"), false), "", nil).Label)
	assert.True(t, app.ProgressFromStatus(status(stringPointer("succeeded"), nil, true), "", nil).IsLive)
	assert.Equal(t, "Queued", app.ProgressFromStatus(status(nil, nil, false), "", nil).Label)
	assert.Equal(t, "1m05s", app.FormatElapsed(65))
	assert.Equal(t, "12s", app.FormatElapsed(12))
}

func TestLatestAttemptOutputKeepsTheLastStart(t *testing.T) {
	entries := []app.LogEntry{
		{Body: "Instance is starting", LogAttributes: map[string]string{"stream": "koyeb"}},
		{Body: "second start", LogAttributes: map[string]string{"stream": "stdout"}},
		{Body: "Instance is starting", LogAttributes: map[string]string{"stream": "koyeb"}},
		{Body: "first start", LogAttributes: map[string]string{"stream": "stdout"}},
	}
	assert.Equal(t, []string{"second start"}, app.LatestAttemptOutput(entries))
}

func TestWorkerOutputIsReadFromTheDeploymentsAPI(t *testing.T) {
	logs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/dep-1/logs", r.URL.Path)
		_, _ = w.Write([]byte(`{"results":[{"body":"panic: boom","log_attributes":{"stream":"stderr"}}]}`))
	}))
	t.Cleanup(logs.Close)
	assert.Equal(t, []string{"panic: boom"}, app.FetchWorkerOutput(context.Background(), "dep-1", "key", logs.URL))
	assert.Nil(t, app.FetchWorkerOutput(context.Background(), "dep-1", "key", "http://127.0.0.1:1"))
}

func TestHarnessConfigInputCarriesToolErrorsAndKeyedOrder(t *testing.T) {
	agent, err := agents.New("mistral-large-latest", agents.WithToolErrors(agents.ToolErrorsShow),
		agents.WithKeyedInstruction("zeta", "first"), agents.WithKeyedInstruction("alpha", "second"))
	require.NoError(t, err)
	encoded, err := json.Marshal(app.HarnessConfigInput(agents.DeployConfigurationOf(agent).HarnessConfig))
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"tool_errors":"show"`)
	assert.Contains(t, string(encoded), `"keyed_instructions":{"zeta":"first","alpha":"second"}`)

	plain, err := agents.New("mistral-large-latest")
	require.NoError(t, err)
	encoded, err = json.Marshal(app.HarnessConfigInput(agents.DeployConfigurationOf(plain).HarnessConfig))
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "tool_errors")
	assert.NotContains(t, string(encoded), "keyed_instructions")
}
