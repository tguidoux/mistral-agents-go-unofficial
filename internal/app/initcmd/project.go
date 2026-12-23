// Package initcmd is `agents init` (Python _cli_commands/init): create a new agent project that `agents deploy`
// deploys in one step. The command only renders: this package checks and writes the files, and git commits them.
package initcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// Distribution is the Go module a new project depends on.
const Distribution = "github.com/tguidoux/mistralai-agents-go"

// DocsURL is where the new project's README points.
const DocsURL = "https://docs.mistral.ai/studio/agents/overview"

// The control plane's agent name rule, which a folder also accepts: lowercase letters, digits and hyphens, a
// letter or digit at both ends.
var (
	namePattern    = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)
	nameMaxLength  = 63
	windowsDevices = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true}
)

func init() {
	for n := 1; n < 10; n++ {
		windowsDevices[fmt.Sprintf("com%d", n)] = true
		windowsDevices[fmt.Sprintf("lpt%d", n)] = true
	}
}

// ProjectError says init cannot create the project. Nothing has been written.
type ProjectError struct{ Message string }

func (e *ProjectError) Error() string { return e.Message }

// CheckName refuses a name the control plane, or a folder, cannot take.
func CheckName(name string) error {
	if len(name) > nameMaxLength || !namePattern.MatchString(name) {
		return &ProjectError{Message: fmt.Sprintf("%s cannot name an agent. Use 1 to %d lowercase letters, digits and "+
			"hyphens (-), starting and ending with a letter or digit.", pyRepr(name), nameMaxLength)}
	}
	if windowsDevices[name] {
		return &ProjectError{Message: fmt.Sprintf("%s names a device on Windows, so it cannot name a folder. Choose "+
			"another name.", pyRepr(name))}
	}
	return nil
}

// CheckFolder refuses a folder that exists and is not empty, or is not a folder.
func CheckFolder(folder string) error {
	info, err := os.Stat(folder)
	if err != nil {
		return nil
	}
	if !info.IsDir() {
		return &ProjectError{Message: fmt.Sprintf("%s exists and is not a folder. Choose another name.", folder)}
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return &ProjectError{Message: err.Error()}
	}
	if len(entries) > 0 {
		return &ProjectError{Message: fmt.Sprintf("%s is not empty. `agents init` only creates a new project; choose "+
			"another name.", folder)}
	}
	return nil
}

// SDKVersion is the released SDK version the project pins: the one running init.
func SDKVersion() string { return agents.Version }

// LocalPathEnv names a checkout of the SDK a new project builds against instead of the released module: a
// development aid, as `uv`'s sources are for a Python project.
const LocalPathEnv = "AGENTS_SDK_LOCAL_PATH"

// GoMod is the project's go.mod. With AGENTS_SDK_LOCAL_PATH set, it replaces the SDK with that checkout.
func GoMod(name, sdk, localPath string) string {
	goMod := fmt.Sprintf("module %s\n\ngo 1.26\n\nrequire %s v%s\n", name, Distribution, sdk)
	if localPath != "" {
		goMod += fmt.Sprintf("\nreplace %s => %s\n", Distribution, localPath)
	}
	return goMod
}

// MainGo is the project's main.go: an agent with one tool, served to the CLI.
func MainGo(name, model string) string {
	return fmt.Sprintf(`package main

import (
	"context"
	"log"

	"github.com/tguidoux/mistralai-agents-go/agents"
	_ "github.com/tguidoux/mistralai-agents-go/agents/serve" // serves the agent to the agents CLI
)

type weatherIn struct {
	City string `+"`json:\"city\"`"+`
}

func main() {
	weather, err := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (string, error) {
		return "sunny in " + in.City, nil
	}, agents.ToolDescription("Weather for a city."))
	if err != nil {
		log.Fatal(err)
	}
	agent, err := agents.New(%q, agents.WithName(%q),
		agents.WithInstructions("You are a friendly agent. Tell us the weather in a city."),
		agents.WithTools(weather))
	if err != nil {
		log.Fatal(err)
	}
	if err := agents.Serve(context.Background(), agent); err != nil {
		log.Fatal(err)
	}
}
`, model, name)
}

// Gitignore is the project's .gitignore.
const Gitignore = ".env\nagents\nbin/\n"

// Readme is the project's README.md.
func Readme(name, keySource string) string {
	return fmt.Sprintf(`# %s

An agent built with the [Mistral Agents SDK for Go](%s). The agent is in `+"`main.go`"+`.

Set `+"`MISTRAL_API_KEY`"+` in `+"`.env`"+`, with %s, unless `+"`agents init`"+` already did. `+"`.env`"+` is
git-ignored: never commit it. If you export `+"`MISTRAL_API_KEY`"+` in your shell instead, it takes precedence.
Then:

`+"```bash"+`
agents --env-file .env info     # show what the CLI loads
agents --env-file .env chat     # chat with the agent in this process
agents --env-file .env serve    # run it as a durable worker
agents --env-file .env deploy   # deploy it as a managed agent
`+"```"+`

`+"`agents deploy`"+` builds the commit you pushed: the project must be in a GitHub repository, and the GitHub
Connector must be enabled on your Mistral account in Studio.
`, name, DocsURL, keySource)
}

// Write writes the project's files in folder, which CheckFolder accepted, and returns their names.
func Write(folder, name, sdk, model string) ([]string, error) {
	files := map[string]string{
		"go.mod":     GoMod(name, sdk, os.Getenv(LocalPathEnv)),
		"main.go":    MainGo(name, model),
		".gitignore": Gitignore,
		"README.md":  Readme(name, "a key from Studio's [API keys](https://console.mistral.ai/api-keys) page"),
		"Dockerfile": Dockerfile,
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return nil, err
	}
	names := []string{"go.mod", "main.go", ".gitignore", "README.md", "Dockerfile"}
	for _, fileName := range names {
		if err := os.WriteFile(filepath.Join(folder, fileName), []byte(files[fileName]), 0o644); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// Discard removes what init wrote in folder, and the folder if init created it.
func Discard(folder string, created bool) {
	if created {
		_ = os.RemoveAll(folder)
		return
	}
	entries, _ := os.ReadDir(folder)
	for _, entry := range entries {
		_ = os.RemoveAll(filepath.Join(folder, entry.Name()))
	}
}

// Dockerfile is the Dockerfile a new project ships, so one commit deploys.
const Dockerfile = `# Written by ` + "`agents init`" + `. It is yours to edit: deploys build it as it is.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /agent .

FROM gcr.io/distroless/base-debian12
COPY --from=build /agent /agent
CMD ["agents", "run-worker"]
`

// pyRepr formats s as Python's repr() of a str, which the CLI's messages follow.
func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
