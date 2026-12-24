package initcmd

import (
	"context"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

// The model a new project's agent runs on: one that the install it calls serves (Python
// _cli_commands/init/model.py).

// DefaultModel is the model a new project's agent runs on when the install's cannot be read.
const DefaultModel = "mistral-large-latest"

// preferredModels are the models a new project prefers, the largest first.
var preferredModels = []string{"mistral-large-latest", "mistral-medium-latest", "mistral-small-latest"}

// ServedModel is a model apiRoot serves for chat with tools, the largest preferred first, or "" if it cannot tell.
func ServedModel(ctx context.Context, apiRoot, apiKey string, httpClient *http.Client) string {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	client, err := mistral.New(mistral.WithAPIKey(apiKey), mistral.WithServerURL(apiRoot), mistral.WithHTTPClient(httpClient))
	if err != nil {
		return ""
	}
	listed, err := client.ListModels(ctx)
	if err != nil {
		return ""
	}
	var cards []mistral.ModelCard
	for _, card := range listed.Data {
		if card.Archived && card.Type == "fine-tuned" {
			continue
		}
		if card.Capabilities.CompletionChat && card.Capabilities.FunctionCalling {
			cards = append(cards, card)
		}
	}
	names := map[string]bool{}
	for _, card := range cards {
		names[card.ID] = true
		for _, alias := range card.Aliases {
			names[alias] = true
		}
	}
	for _, preferred := range preferredModels {
		if names[preferred] {
			return preferred
		}
	}
	if len(cards) == 0 {
		return ""
	}
	sort.Slice(cards, func(i, j int) bool { return cards[i].ID < cards[j].ID })
	return cards[0].ID
}

// LoadDotEnv reads KEY=VALUE lines of the .env files named, into the environment, without overriding one that
// is set. It is what `uv run --env-file .env` does for a Python project.
func LoadDotEnv(paths []string) error {
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		for _, line := range strings.Split(string(content), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			name, value, found := strings.Cut(line, "=")
			if !found {
				continue
			}
			name = strings.TrimSpace(name)
			value = strings.Trim(strings.TrimSpace(value), `"'`)
			if os.Getenv(name) == "" {
				if err := os.Setenv(name, value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
