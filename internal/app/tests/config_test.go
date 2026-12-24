package tests

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func TestControlPlaneSettingsDefaultToThePublicAPI(t *testing.T) {
	settings, err := app.LoadControlPlaneSettings(app.Env{"MISTRAL_API_KEY": " key "})
	require.NoError(t, err)
	assert.Equal(t, "https://api.mistral.ai/v2/agents", settings.DeployControlPlaneURL)
	assert.Equal(t, "key", settings.APIKey)
}

func TestControlPlaneSettingsFollowTheAPIURLOfAnInstall(t *testing.T) {
	settings, err := app.LoadControlPlaneSettings(app.Env{"MISTRAL_API_KEY": "k", "MISTRAL_API_URL": "https://mistral.example.com/v1/"})
	require.NoError(t, err)
	assert.Equal(t, "https://mistral.example.com/v1/v2/agents", settings.DeployControlPlaneURL)
	assert.Equal(t, "https://mistral.example.com", app.OtherInstallAPIRoot(app.Env{"MISTRAL_API_URL": "https://mistral.example.com/v1"}))
	assert.Equal(t, "", app.OtherInstallAPIRoot(app.Env{"MISTRAL_API_URL": "https://api.mistral.ai"}))
}

func TestControlPlaneSettingsNameWhatIsMissing(t *testing.T) {
	_, err := app.LoadControlPlaneSettings(app.Env{})
	require.Error(t, err)
	assert.Equal(t, "MISTRAL_API_KEY must be set", err.Error())
	_, err = app.LoadControlPlaneSettings(app.Env{"MISTRAL_API_KEY": "k", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": " "})
	require.Error(t, err)
	assert.Equal(t, "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL must be set", err.Error())
}

func TestDeploySettingsReadTheirTimeouts(t *testing.T) {
	settings, err := app.LoadDeploySettings(app.Env{"MISTRAL_API_KEY": "k", "AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS": "10",
		"AGENTS_SDK_DEPLOY_POLL_INTERVAL_SECONDS": "0.5"})
	require.NoError(t, err)
	assert.Equal(t, 10.0, settings.DeployWaitTimeoutSeconds)
	assert.Equal(t, 0.5, settings.DeployPollIntervalSeconds)
	assert.Equal(t, "https://api.mistral.ai/v1/workflows/deployments", settings.DeployWorkflowDeploymentsURL)
	_, err = app.LoadDeploySettings(app.Env{"MISTRAL_API_KEY": "k", "AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS": "0"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS must be greater than 0")
}

func TestStrictModeRefusesAnUnknownVariable(t *testing.T) {
	var warned string
	err := app.CheckEnvironment(app.Env{"AGENTS_SDK_TYPO_SETTING": "1"}, func(message string) { warned = message })
	require.NoError(t, err)
	assert.Contains(t, warned, "AGENTS_SDK_TYPO_SETTING is not an agents SDK setting")
	err = app.CheckEnvironment(app.Env{"AGENTS_SDK_TYPO_SETTING": "1", "AGENTS_SDK_STRICT_SETTINGS": "on"}, func(string) {})
	require.Error(t, err)
	assert.True(t, errors.Is(err, app.ErrUnusedEnvironment))
	assert.Contains(t, err.Error(), "AGENTS_SDK_STRICT_SETTINGS is on")
	// A known setting is read without a word.
	assert.Empty(t, app.UnusedEnvMessages(app.Env{"AGENTS_SDK_DEPLOY_WAIT_TIMEOUT_SECONDS": "1"}, app.KnownEnvNames))
	// A retired name says what to do.
	messages := app.UnusedEnvMessages(app.Env{"AGENTS_SDK_REMOTE_RUNTIME": "1"}, app.KnownEnvNames)
	require.Len(t, messages, 1)
	assert.Contains(t, messages[0], "the SDK no longer reads it; remove it")
}

func TestStrictModeRefusesAValueThatIsNotABoolean(t *testing.T) {
	_, err := app.StrictMode(app.Env{"AGENTS_SDK_STRICT_SETTINGS": "maybe"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a boolean")
	on, err := app.StrictMode(app.Env{"AGENTS_SDK_STRICT_SETTINGS": "yes"})
	require.NoError(t, err)
	assert.True(t, on)
}

func TestTerminalSafeDropsEscapeSequences(t *testing.T) {
	assert.Equal(t, "hello", app.TerminalSafe("\x1b[31mhello\x1b[0m"))
	assert.Equal(t, "ab", app.TerminalSafe("a\r\x08b"))
	assert.Equal(t, "line1\nline2", app.TerminalSafeKeepNewlines("line1\nline2\r"))
	assert.Equal(t, "x", app.TerminalSafe("\x9b31mx"))
}

func TestLogsCommandQuotesTheURL(t *testing.T) {
	command := app.LogsCommand("https://api.example.com/v1/workflows/deployments", "my agent")
	assert.True(t, strings.HasPrefix(command, "curl -s 'https://api.example.com/v1/workflows/deployments/my%20agent/logs?log_type=runtime"))
	assert.True(t, strings.HasSuffix(command, ` -H "Authorization: Bearer $MISTRAL_API_KEY"`))
}
