package initcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// The project's `.env`: the Mistral API key the agent calls the API with. `.gitignore` keeps it out of git
// (Python _cli_commands/init/api_key.py).

// StudioAPIKeysURL opens the create-key dialog of the Studio API keys page.
const StudioAPIKeysURL = "https://console.mistral.ai/api-keys/new"

// EnvFile is the project's environment file.
const EnvFile = ".env"

// EnvVariable is the variable the API key is read from.
const EnvVariable = "MISTRAL_API_KEY"

// APIURLEnvVariable is the variable that names the install's API root.
const APIURLEnvVariable = "MISTRAL_API_URL"

// CheckedAPIKey returns the key, stripped. A key with whitespace inside would not survive as one .env line.
func CheckedAPIKey(apiKey string) (string, error) {
	stripped := strings.TrimSpace(apiKey)
	if stripped == "" || strings.ContainsAny(stripped, " \t\n\r") {
		return "", fmt.Errorf("An API key is one word, with no spaces. Paste it again.")
	}
	return stripped, nil
}

// OpenStudio opens the Studio page that creates a key, and says whether a browser opened it.
func OpenStudio() bool {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.Command("open", StudioAPIKeysURL)
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", StudioAPIKeysURL)
	default:
		command = exec.Command("xdg-open", StudioAPIKeysURL)
	}
	return command.Start() == nil
}

// WriteEnv writes .env with the key, or with a commented-out line to fill in without one, and the install's URL.
// Readable by the user only, since it holds a secret. An existing path is refused rather than written through.
func WriteEnv(folder, apiKey, apiURL string) error {
	path := filepath.Join(folder, EnvFile)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if apiKey != "" {
		if _, err := fmt.Fprintf(file, "%s=%s\n", EnvVariable, apiKey); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(file, "# %s=\n", EnvVariable); err != nil {
		return err
	}
	if apiURL != "" {
		_, err = fmt.Fprintf(file, "%s=%s\n", APIURLEnvVariable, apiURL)
	}
	return err
}
