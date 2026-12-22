package agents

import (
	"log/slog"
	"os"
	"strings"
	"sync"
)

// ExperimentalWarningsEnv turns the experimental warnings off when set to 0, false, no or off.
const ExperimentalWarningsEnv = "AGENTS_SDK_EXPERIMENTAL_WARNINGS"

// ExperimentalWarning is the slog message key of the warning an experimental feature logs once per process
// (Python agents.ExperimentalWarning, a UserWarning category).
const ExperimentalWarning = "ExperimentalWarning"

var (
	experimentalMu     sync.Mutex
	experimentalWarned = map[string]bool{}
)

// warnExperimental logs once per process that keyword is experimental.
func warnExperimental(keyword string) {
	warnExperimentalOnce(keyword, keyword+" is experimental: a minor release may change or remove it.")
}

func warnExperimentalOnce(key, message string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(ExperimentalWarningsEnv))) {
	case "0", "false", "no", "off":
		return
	}
	experimentalMu.Lock()
	if experimentalWarned[key] {
		experimentalMu.Unlock()
		return
	}
	experimentalWarned[key] = true
	experimentalMu.Unlock()
	slog.Warn(message+" Set "+ExperimentalWarningsEnv+"=0 to hide experimental warnings.",
		slog.String("category", ExperimentalWarning))
}
