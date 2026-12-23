package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/agentsclient"
	"github.com/tguidoux/mistralai-agents-go/internal/mustunderstand"
	"github.com/tguidoux/mistralai-agents-go/internal/orderedjson"
	"github.com/tguidoux/mistralai-agents-go/internal/pyfmt"
)

// `agents deploy` (Python deploy.py): check the environment and the project, resolve what a deploy sends, then
// create the deployment and wait for it.

// gitTimeout bounds each git command.
const gitTimeout = 30 * time.Second

var (
	githubRemotePattern   = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:)(.+?)(?:\.git)?$`)
	urlCredentialsPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*://)[^/@]*@`)
)

// DeployError is a failure of a deploy.
type DeployError struct{ Message string }

func (e *DeployError) Error() string { return e.Message }

// WorkerStartError says the image was built and the worker did not come up: its own output may say why.
type WorkerStartError struct {
	Message string
	// DeploymentName is the Workflows deployment whose logs hold that output.
	DeploymentName string
}

func (e *WorkerStartError) Error() string { return e.Message }

// BuildFilesMissing says the project lacks build files that WriteBuildFiles can write; the caller decides
// whether to.
type BuildFilesMissing struct {
	Project string
	Names   []string
}

func (e *BuildFilesMissing) Error() string {
	return fmt.Sprintf("%s has no %s.", e.Project, strings.Join(e.Names, " and no "))
}

// BuildRequired says the control plane refused an agent sent without a build.
type BuildRequired struct {
	Message string
	Reasons []string
}

func (e *BuildRequired) Error() string { return e.Message }

// GitContext is the GitHub repository and commit to build.
type GitContext struct {
	GitHubURL  string
	Revision   string
	WorkingDir string
}

// DeploySpec lets the control plane build a deployment of the agent's own.
type DeploySpec struct {
	AgentName      string
	WorkflowName   string
	GitHubURL      string
	Revision       string
	WorkingDir     *string
	DockerfilePath *string
}

// DeployPlan is everything a deploy sends, resolved and checked before anything is created.
type DeployPlan struct {
	AgentName    string
	WorkflowName string
	// Spec lets the control plane build a deployment of the agent's own; nil when the project cannot be built.
	Spec *DeploySpec
	// BuildIssues say why the project cannot be built; empty when Spec is set.
	BuildIssues []string
	// BuildFilesMissing names the files a deploy could write to make the project buildable.
	BuildFilesMissing []string
	SecretBindings    []agentsclient.SecretBindingInput
	// DeployConfig is the agent's configuration, as the project's binary describes it.
	DeployConfig *agents.DeployConfiguration
	Settings     *DeploySettings
	Hardened     bool
	// UncommittedChanges are the changes under the project that the pushed commit lacks.
	UncommittedChanges []string
	Warnings           []string
	// SDKVersion is the Agents SDK release the image installs, or "".
	SDKVersion string
	// AllowUnsupportedSettings are the settings the control plane may drop for this deploy.
	AllowUnsupportedSettings []string
	// NonDefault publishes a version the agent name does not resolve to.
	NonDefault bool
}

// ResolveGitContext returns the GitHub repository and commit to build: HEAD, pushed to the remote the current
// branch tracks. Each error says what the deploy needs, what it found and the git commands that fix it.
func ResolveGitContext(path string) (*GitContext, error) {
	toplevel, err := runGit(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, &DeployError{Message: fmt.Sprintf("`agents deploy` builds the agent from a commit pushed to GitHub, "+
			"but %s is not in a git repository. Run `git init`, commit the project, create a GitHub repository for it, "+
			"then run `git remote add origin <repository-url>` and `git push -u origin HEAD`, and deploy again.", path)}
	}
	root := strings.TrimSpace(toplevel)
	remotes, err := remoteURLs(root)
	if err != nil {
		return nil, err
	}
	if len(remotes) == 0 {
		return nil, &DeployError{Message: "`agents deploy` builds the agent from a commit pushed to GitHub, but this " +
			"repository has no remote. Create a GitHub repository for the project, then run `git remote add origin " +
			"<repository-url>` and `git push -u origin HEAD`, and deploy again."}
	}
	push := pushToGitHub(remotes)
	branch, _ := runGit(root, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil, &DeployError{Message: fmt.Sprintf("`agents deploy` builds the commit of a branch pushed to GitHub, but "+
			"HEAD is detached. Run `git switch <branch>` to go back to a branch, or `git switch -c <new-branch>` to keep "+
			"this commit on a new one. Then %s, and deploy again.", push)}
	}
	remoteName, _ := runGit(root, "for-each-ref", "--format=%(upstream:remotename)", "refs/heads/"+branch)
	remoteName = strings.TrimSpace(remoteName)
	if _, tracked := remotes[remoteName]; !tracked {
		return nil, &DeployError{Message: fmt.Sprintf("`agents deploy` builds from the GitHub repository that the current "+
			"branch tracks, but branch '%s' tracks no remote branch. Remotes: %s. To fix it, %s, and deploy again.",
			branch, describeRemotes(remotes), push)}
	}
	remoteURL := remotes[remoteName]
	match := githubRemotePattern.FindStringSubmatch(remoteURL)
	if match == nil {
		return nil, &DeployError{Message: fmt.Sprintf("`agents deploy` builds from GitHub only, but branch '%s' tracks "+
			"remote '%s', which is not a GitHub URL: %s. To fix it, %s, and deploy again.", branch, remoteName,
			redactURL(remoteURL), push)}
	}
	counted, err := runGit(root, "rev-list", "--count", "@{u}..HEAD")
	if err != nil {
		return nil, &DeployError{Message: fmt.Sprintf("`agents deploy` builds the commit pushed to GitHub, but branch '%s' "+
			"tracks a branch of '%s' that this repository does not have: it was deleted on GitHub, or never fetched. Run "+
			"`git fetch %s` if it still exists, or `git push -u %s HEAD` to push it again, and deploy again.", branch,
			remoteName, remoteName, remoteName)}
	}
	if unpushed := strings.TrimSpace(counted); unpushed != "0" {
		return nil, &DeployError{Message: fmt.Sprintf("`agents deploy` builds the commit pushed to GitHub, but branch '%s' "+
			"has %s commit(s) not pushed to '%s'. Run `git push`, and deploy again.", branch, unpushed, remoteName)}
	}
	revision := strings.TrimSpace(mustGit(root, "rev-parse", "HEAD"))
	return &GitContext{GitHubURL: "https://github.com/" + match[1], Revision: revision,
		WorkingDir: relativeWorkingDir(path, root)}, nil
}

// remoteURLs maps each remote of the repository to its fetch URL.
func remoteURLs(root string) (map[string]string, error) {
	names, err := runGit(root, "remote")
	if err != nil {
		return nil, err
	}
	remotes := map[string]string{}
	for _, name := range strings.Fields(names) {
		remote, err := runGit(root, "remote", "get-url", name)
		if err != nil {
			return nil, err
		}
		remotes[name] = strings.TrimSpace(remote)
	}
	return remotes, nil
}

func pushToGitHub(remotes map[string]string) string {
	for _, name := range sortedKeys(remotes) {
		if githubRemotePattern.MatchString(remotes[name]) {
			return fmt.Sprintf("run `git push -u %s HEAD`", name)
		}
	}
	name := "origin"
	if _, taken := remotes["origin"]; taken {
		name = "github"
	}
	return fmt.Sprintf("create a GitHub repository for the project, then run `git remote add %s <repository-url>` and "+
		"`git push -u %s HEAD`", name, name)
}

func describeRemotes(remotes map[string]string) string {
	var parts []string
	for _, name := range sortedKeys(remotes) {
		parts = append(parts, fmt.Sprintf("'%s' (%s)", name, redactURL(remotes[name])))
	}
	return strings.Join(parts, ", ")
}

// redactURL drops the credentials of a URL such as https://user:token@host/repo.git.
func redactURL(rawURL string) string {
	return urlCredentialsPattern.ReplaceAllString(rawURL, "$1")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// RequireCommitted raises unless files, relative to path, are in HEAD: the platform builds that commit.
func RequireCommitted(path string, files []string) error {
	var missing []string
	for _, file := range files {
		if _, err := runGit(path, "cat-file", "-e", "HEAD:./"+file); err != nil {
			missing = append(missing, file)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if len(missing) == 1 {
		return &DeployError{Message: fmt.Sprintf("%s is not committed. Commit and push it, then run `agents deploy` again.",
			missing[0])}
	}
	return &DeployError{Message: fmt.Sprintf("%s are not committed. Commit and push them, then run `agents deploy` again.",
		strings.Join(missing, ", "))}
}

// UncommittedChanges returns the files under path that differ from HEAD, untracked ones included, relative to path.
// The list only feeds a warning: when git cannot read the checkout, it is empty rather than an error.
func UncommittedChanges(path string) []string {
	prefix, err := runGit(path, "rev-parse", "--show-prefix")
	if err != nil {
		return nil
	}
	status, err := runGit(path, "status", "--porcelain", "-z", "--untracked-files=normal", "--renames", "--", ".")
	if err != nil {
		return nil
	}
	var changes []string
	fields := strings.Split(status, "\x00")
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		if field == "" {
			continue
		}
		if len(field) < 3 {
			continue
		}
		changes = append(changes, strings.TrimPrefix(field[3:], strings.TrimRight(prefix, "\n")))
		// A rename or copy is followed by its old path.
		if strings.ContainsAny(field[:2], "RC") {
			i++
		}
	}
	return changes
}

// ParseSecretBindings turns repeated `--secret-binding ENV_VAR=secret:workspace:NAME` values into bindings. Only
// a reference is accepted, never a secret's value.
func ParseSecretBindings(values []string) ([]agentsclient.SecretBindingInput, error) {
	var bindings []agentsclient.SecretBindingInput
	seen := map[string]bool{}
	for _, value := range values {
		envVarName, reference, _ := strings.Cut(value, "=")
		if !strings.Contains(value, "=") {
			return nil, &DeployError{Message: "--secret-binding must be ENV_VAR=secret:workspace:NAME"}
		}
		if problem := agentsclient.EnvVarNameError(envVarName); problem != "" {
			return nil, &DeployError{Message: fmt.Sprintf("--secret-binding environment variable %s %s.", pyfmt.Repr(envVarName), problem)}
		}
		if seen[envVarName] {
			return nil, &DeployError{Message: fmt.Sprintf("--secret-binding sets %s more than once.", envVarName)}
		}
		if !agentsclient.IsValidSecretReference(reference) {
			// The rejected value is never echoed: it may be a secret pasted by mistake.
			return nil, &DeployError{Message: fmt.Sprintf("--secret-binding %s %s", envVarName, agentsclient.SecretReferenceError)}
		}
		seen[envVarName] = true
		bindings = append(bindings, agentsclient.SecretBindingInput{EnvVarName: envVarName, Reference: reference})
	}
	return bindings, nil
}

// ResolveSecretBindings resolves each declared secret, and returns what the worker gets as env vars. A declared
// secret left without any reference fails the deploy, so every secret the agent gets shows in the code or on the
// command line.
func ResolveSecretBindings(declared []string, overrides []agentsclient.SecretBindingInput) ([]agentsclient.SecretBindingInput, error) {
	byName := map[string]string{}
	for _, binding := range overrides {
		byName[binding.EnvVarName] = binding.Reference
	}
	bindings := make([]agentsclient.SecretBindingInput, 0, len(overrides))
	for _, binding := range overrides {
		if !containsString(declared, binding.EnvVarName) {
			bindings = append(bindings, binding)
		}
	}
	var unbound []string
	for _, name := range declared {
		if _, bound := byName[name]; !bound {
			unbound = append(unbound, name)
		} else {
			bindings = append(bindings, agentsclient.SecretBindingInput{EnvVarName: name, Reference: byName[name]})
		}
	}
	if len(unbound) > 0 {
		var flags []string
		for _, name := range unbound {
			flags = append(flags, fmt.Sprintf("--secret-binding %s=secret:workspace:NAME", name))
		}
		return nil, &DeployError{Message: fmt.Sprintf("Secrets %s have no reference. Pass %s, or use "+
			"agents.WorkspaceSecret(...).", strings.Join(unbound, ", "), strings.Join(flags, " "))}
	}
	return bindings, nil
}

func containsString(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// PlanDeploy checks the environment and the project, and resolves what `agents deploy` would send. An agent with
// code must be buildable: pushed to GitHub, with a Dockerfile.
func PlanDeploy(ctx context.Context, path string, options PlanOptions) (*DeployPlan, error) {
	stage := options.OnStage
	if stage == nil {
		stage = func(string) {}
	}
	if issues := WorkerConfigIssues(options.Env); len(issues) > 0 {
		return nil, &PreflightError{Issues: issues}
	}
	if strings.TrimSpace(options.Env.get("AGENTS_SDK_ENCRYPTION_KEY")) != "" {
		return nil, &DeployError{Message: "Encrypted sessions need a worker you run: `agents deploy` sends the agent to " +
			"a Mistral-run worker. Unset AGENTS_SDK_ENCRYPTION_KEY, or run the worker with `agents serve`."}
	}
	settings, err := LoadDeploySettings(options.Env)
	if err != nil {
		return nil, &DeployError{Message: err.Error()}
	}
	bindings, err := ParseSecretBindings(options.SecretBindings)
	if err != nil {
		return nil, err
	}
	stage("Loading agent...")
	loader := options.Loader
	if loader == nil {
		loader = &Loader{}
	}
	app, err := loader.Load(ctx, path)
	if err != nil {
		return nil, err
	}
	defer app.Close()
	agentName := ResolveAgentName(app.Name, options.Name)
	if options.NonDefault && len(app.Description.Deploy.Connectors) > 0 && hasInbounds(app.Description.Deploy) {
		return nil, &DeployError{Message: NoDefaultInboundsRefusal}
	}
	hardened, err := resolveHardened(app, options.Hardened)
	if err != nil {
		return nil, err
	}
	var spec *DeploySpec
	var buildIssues, buildFiles []string
	built := options.Dockerfile
	if built == "" {
		built = DefaultDockerfile
	}
	err = func() error {
		if issues := deployProjectIssues(path, options.Dockerfile); len(issues) > 0 {
			return &PreflightError{Issues: issues}
		}
		if options.Dockerfile == "" {
			if missing := MissingBuildFiles(absPath(path), DefaultDockerfile); len(missing) > 0 {
				return &BuildFilesMissing{Project: absPath(path), Names: missing}
			}
		}
		stage("Detecting git context...")
		git, err := ResolveGitContext(path)
		if err != nil {
			return err
		}
		if err := RequireCommitted(path, append([]string{built}, BuildInputs(filepath.Join(path, built))...)); err != nil {
			return err
		}
		workflowName := app.Name
		spec = &DeploySpec{AgentName: agentName, WorkflowName: workflowName, GitHubURL: git.GitHubURL, Revision: git.Revision,
			WorkingDir: optionalString(git.WorkingDir), DockerfilePath: optionalString(options.Dockerfile)}
		return nil
	}()
	if err != nil {
		// A Go agent always has code, so it must be buildable.
		return nil, err
	}
	resolvedBindings, err := ResolveSecretBindings(app.Description.Deploy.SecretNames, bindings)
	if err != nil {
		return nil, err
	}
	var warnings []string
	if options.Hardened != nil && !*options.Hardened && hardened {
		warnings = append(warnings, "--no-hardened: the agent acts on behalf of the session user, so it cannot register "+
			"on an unhardened deployment and the deployment will not come up.")
	}
	return &DeployPlan{AgentName: agentName, WorkflowName: app.Name, Spec: spec, BuildIssues: buildIssues,
		BuildFilesMissing: buildFiles, SecretBindings: resolvedBindings, DeployConfig: app.Description.Deploy,
		Settings: settings, Hardened: hardened, UncommittedChanges: UncommittedChanges(path), Warnings: warnings,
		AllowUnsupportedSettings: options.AllowUnsupportedSettings, NonDefault: options.NonDefault}, nil
}

// PlanOptions are the arguments of PlanDeploy.
type PlanOptions struct {
	Env                      Env
	Name                     string
	Dockerfile               string
	SecretBindings           []string
	Hardened                 *bool
	OnStage                  func(string)
	AllowUnsupportedSettings []string
	NonDefault               bool
	Loader                   *Loader
}

// NoDefaultInboundsRefusal refuses --no-default for an agent that declares inbounds.
const NoDefaultInboundsRefusal = "This agent declares inbounds (channels=), which reach the version its name " +
	"resolves to: drop --no-default, or remove the inbounds."

func hasInbounds(config *agents.DeployConfiguration) bool {
	// A Go agent declares no channels in this version.
	return false
}

// ResolveAgentName is the name serve and deploy register the agent under: the override, else the agent's own.
func ResolveAgentName(definedName, override string) string {
	name := override
	if name == "" {
		name = definedName
	}
	return name
}

// resolveHardened decides whether the deployment is hardened: an explicit choice wins, else an agent that acts
// on behalf of the session user is.
func resolveHardened(app *AgentApp, hardened *bool) (bool, error) {
	if hardened != nil {
		if !*hardened && app.Description.Deploy.FileUploads {
			return false, &DeployError{Message: "Agent(file_uploads=True) requires a hardened deployment; remove " +
				"--no-hardened (hardened=False)"}
		}
		return *hardened, nil
	}
	return app.Description.Deploy.FileUploads || requiresOnBehalfOf(app), nil
}

// requiresOnBehalfOf reports whether the agent acts on behalf of the session's user.
func requiresOnBehalfOf(app *AgentApp) bool {
	for _, connector := range app.Description.Deploy.Connectors {
		if connector.RunAs == "auto" {
			return true
		}
	}
	return false
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// deployProjectIssues checks the project can be built before anything is created.
func deployProjectIssues(path, dockerfile string) []string {
	project := absPath(path)
	var issues []string
	if dockerfile != "" {
		if !isFile(filepath.Join(project, dockerfile)) {
			issues = append(issues, fmt.Sprintf("No Dockerfile at %s. Check the path passed to --dockerfile.", dockerfile))
		}
	} else if !isFile(filepath.Join(project, DefaultDockerfile)) {
		issues = append(issues, GenerationIssues(project)...)
	}
	return issues
}

// CreateDeployment sends the plan to the control plane and returns the agent it created.
func CreateDeployment(ctx context.Context, plan *DeployPlan, httpClient *http.Client) (*agentsclient.ManagedAgentResponse, error) {
	request := agentsclient.CreateManagedAgentRequest{
		AgentName: plan.AgentName, WorkflowName: plan.WorkflowName, IsHardened: plan.Hardened,
		SecretBindings: plan.SecretBindings, SDKVersion: optionalString(plan.SDKVersion),
		HasCode: true, Default: !plan.NonDefault,
	}
	if plan.Spec != nil {
		request.GithubURL = optionalString(plan.Spec.GitHubURL)
		request.Revision = optionalString(plan.Spec.Revision)
		request.WorkingDir = plan.Spec.WorkingDir
		request.DockerfilePath = plan.Spec.DockerfilePath
	}
	if config := plan.DeployConfig; config != nil {
		request.Description = config.Description
		request.HarnessConfig = HarnessConfigInput(config.HarnessConfig)
		request.SandboxConfig = config.SandboxConfig
		request.Skills = SkillInputs(config.Skills)
		request.Connectors = ConnectorInputs(config.Connectors)
		request.MCPServers = MCPServerInputs(config.MCPServers)
	}
	client, err := agentsclient.New(plan.Settings.DeployControlPlaneURL, plan.Settings.APIKey, httpClient)
	if err != nil {
		return nil, &DeployError{Message: err.Error()}
	}
	defer client.Close()
	response, err := client.CreateManagedAgent(ctx, request, plan.AllowUnsupportedSettings)
	if err != nil {
		return nil, deployCreateError(err, plan.Settings.DeployControlPlaneURL, request.GithubURL == nil)
	}
	return response, nil
}

// deployCreateError words a refused creation.
func deployCreateError(err error, controlPlaneURL string, withoutBuild bool) error {
	var apiErr *agentsclient.APIError
	if !errors.As(err, &apiErr) {
		return &DeployError{Message: "Failed to create the deployment: " + TerminalSafe(err.Error())}
	}
	if refusal := mustunderstand.RefusalOf(apiErr.StatusCode, apiErr.Detail); refusal != nil {
		return &DeployError{Message: "Cannot deploy: " + refusal.WithHint()}
	}
	if message := managedDeploymentsUnavailable(apiErr, controlPlaneURL); message != "" {
		return &DeployError{Message: message}
	}
	if apiErr.StatusCode == http.StatusFailedDependency {
		return &DeployError{Message: "Cannot deploy: " + responseDetail(apiErr)}
	}
	message := fmt.Sprintf("Failed to create the deployment (HTTP %d)", apiErr.StatusCode)
	if detail := strings.TrimSpace(string(apiErr.Body)); detail != "" {
		message += ": " + detail
	}
	if withoutBuild {
		if reasons := buildReasons(apiErr); len(reasons) > 0 {
			return &BuildRequired{Message: message, Reasons: reasons}
		}
	}
	return &DeployError{Message: message}
}

// managedDeploymentsUnavailable is the one-line error for a control plane that cannot create a managed
// deployment, or "".
func managedDeploymentsUnavailable(apiErr *agentsclient.APIError, controlPlaneURL string) string {
	detail := responseDetail(apiErr)
	if apiErr.StatusCode == http.StatusNotImplemented ||
		(apiErr.StatusCode == http.StatusServiceUnavailable && strings.Contains(detail, "Workflows managed deployment support is not configured")) {
		return fmt.Sprintf("Cannot deploy: managed deployments are not available on this install (%s). Run the agent "+
			"with `agents serve` instead.", controlPlaneURL)
	}
	if apiErr.StatusCode != http.StatusBadGateway || detail != "Upstream service error" {
		return ""
	}
	if IsPublicMistralAPI(controlPlaneURL) {
		return fmt.Sprintf("Cannot deploy: the control plane at %s could not reach its managed deployment backend "+
			"(HTTP 502: Upstream service error). Retry later.", controlPlaneURL)
	}
	return fmt.Sprintf("Cannot deploy: the control plane at %s could not reach a managed deployment backend (HTTP 502: "+
		"Upstream service error). A self-hosted install without managed deployments always answers so: run the agent "+
		"with `agents serve` there. Otherwise, retry later.", controlPlaneURL)
}

// buildReasons are why the control plane answered that the agent needs a build: a 422 whose detail lists them.
func buildReasons(apiErr *agentsclient.APIError) []string {
	if apiErr.StatusCode != http.StatusUnprocessableEntity {
		return nil
	}
	var body struct {
		Detail []string `json:"detail"`
	}
	if json.Unmarshal(apiErr.Body, &body) != nil {
		return nil
	}
	return body.Detail
}

// responseDetail is the server's reason: its detail, or its whole body.
func responseDetail(apiErr *agentsclient.APIError) string {
	var body map[string]any
	if json.Unmarshal(apiErr.Body, &body) == nil {
		if detail, ok := body["detail"].(string); ok && strings.TrimSpace(detail) != "" {
			return strings.TrimSpace(detail)
		}
		if nested, ok := body["detail"].(map[string]any); ok {
			if detail, ok := nested["detail"].(string); ok {
				return strings.TrimSpace(detail)
			}
		}
	}
	if text := strings.TrimSpace(string(apiErr.Body)); text != "" {
		return text
	}
	return fmt.Sprintf("HTTP %d", apiErr.StatusCode)
}

func HarnessConfigInput(config *agents.DeployHarnessConfig) *agentsclient.HarnessConfigInput {
	if config == nil {
		return nil
	}
	return &agentsclient.HarnessConfigInput{ModelName: config.ModelName, Instructions: config.Instructions,
		PermissionMode: string(config.PermissionMode), PermissionPolicy: marshalOrNil(config.PermissionPolicy),
		AutoCompactThreshold: config.AutoCompactThreshold, MaxIterations: config.MaxIterations,
		Temperature: config.Temperature, Thinking: stringPointer(config.Thinking), FirstOutputTimeoutSeconds: config.FirstOutputTimeoutSeconds,
		BashTimeout: marshalOrNil(config.BashTimeout), Builtins: builtinsMap(config.Builtins), Provider: stringPointer(config.Provider),
		ToolErrors:               stringPointer(config.ToolErrors),
		KeyedInstructions:        keyedInstructionsInput(config.KeyedInstructions),
		MaxIdenticalToolFailures: config.MaxIdenticalToolFailures, StreamIdleTimeoutSeconds: config.StreamIdleTimeoutSeconds,
		ProgramTimeoutSeconds: config.ProgramTimeoutSeconds}
}

// keyedInstructionsInput is the keyed instructions as the control plane takes them, in their order.
func keyedInstructionsInput(keyed agents.KeyedInstructions) agentsclient.KeyedInstructions {
	if len(keyed) == 0 {
		return nil
	}
	pairs := make(agentsclient.KeyedInstructions, len(keyed))
	for i, instruction := range keyed {
		pairs[i] = orderedjson.Pair{Key: instruction.Key, Value: instruction.Content}
	}
	return pairs
}

// stringPointer is a typed string pointer as a plain one.
func stringPointer[T ~string](value *T) *string {
	if value == nil {
		return nil
	}
	plain := string(*value)
	return &plain
}

// builtinsMap is the builtins as the control plane's loose map.
func builtinsMap(builtins *agents.Builtins) map[string]any {
	if builtins == nil {
		return nil
	}
	encoded, err := json.Marshal(builtins)
	if err != nil {
		return nil
	}
	var decoded map[string]any
	if json.Unmarshal(encoded, &decoded) != nil {
		return nil
	}
	return decoded
}

func SkillInputs(skills []agents.DeploySkill) []agentsclient.SkillInput {
	out := make([]agentsclient.SkillInput, 0, len(skills))
	for _, skill := range skills {
		out = append(out, agentsclient.SkillInput{Name: skill.Name, Body: skill.Body, Description: skill.Description})
	}
	return out
}

func ConnectorInputs(connectors []agents.DeployConnector) []agentsclient.ConnectorInput {
	out := make([]agentsclient.ConnectorInput, 0, len(connectors))
	for _, connector := range connectors {
		out = append(out, agentsclient.ConnectorInput{ConnectorName: connector.ConnectorName, RunAs: connector.RunAs,
			AutoAuth: connector.AutoAuth, CredentialsName: connector.CredentialsName, AllowMCPUI: connector.AllowMCPUI})
	}
	return out
}

func MCPServerInputs(servers []agents.DeployMCPServer) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(servers))
	for _, server := range servers {
		encoded, err := json.Marshal(agentsclient.PlainMCPServerInput{Name: server.Name, URL: server.URL,
			DisabledTools: server.DisabledTools, StartupTimeoutSec: server.StartupTimeoutSec, ToolTimeoutSec: server.ToolTimeoutSec,
			ModelAccess: server.ModelAccess, Namespace: server.Namespace, SourceID: server.SourceID, DisplayName: server.DisplayName})
		if err == nil {
			out = append(out, encoded)
		}
	}
	return out
}

func marshalOrNil(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}

// IsLive reports whether a worker polls the agent's workflow now.
func IsLive(ctx context.Context, plan *DeployPlan, agentID string, httpClient *http.Client) bool {
	client, err := agentsclient.New(plan.Settings.DeployControlPlaneURL, plan.Settings.APIKey, httpClient)
	if err != nil {
		return false
	}
	defer client.Close()
	agent, err := client.GetAgent(ctx, agentID)
	return err == nil && agent.IsActive
}

// WorkerOutput is what the deployed worker printed on its latest start, or nil if its logs could not be read.
func WorkerOutput(ctx context.Context, plan *DeployPlan, deploymentName string) []string {
	return FetchWorkerOutput(ctx, deploymentName, plan.Settings.APIKey, plan.Settings.DeployWorkflowDeploymentsURL)
}

// WorkerLogsCommand is the equivalent request, for when the CLI could not read the logs.
func WorkerLogsCommand(plan *DeployPlan, deploymentName string) string {
	return LogsCommand(plan.Settings.DeployWorkflowDeploymentsURL, deploymentName)
}

// relativeWorkingDir is path relative to the repository's root, or "" at its root.
func relativeWorkingDir(path, root string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(absRoot, abs)
	if err != nil || rel == "." {
		return ""
	}
	return rel
}

// runGit runs a git command in dir and returns its output, or a DeployError.
func runGit(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		return "", &DeployError{Message: gitFailure(args, err)}
	}
	return string(output), nil
}

func mustGit(dir string, args ...string) string {
	output, _ := runGit(dir, args...)
	return output
}

func gitFailure(args []string, err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
		return strings.TrimSpace(string(exitErr.Stderr))
	}
	return fmt.Sprintf("Git command failed: git %s (%v)", strings.Join(args, " "), err)
}
