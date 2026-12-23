package sources

import (
	"os"
	"strings"
)

// StrictSourcesEnv turns on AGENTS_SDK_STRICT_SOURCES: a session that starts without an MCP server or a connector
// is cancelled and its start raises (Python strict_sources.py).
const StrictSourcesEnv = "AGENTS_SDK_STRICT_SOURCES"

// StrictSources reports whether AGENTS_SDK_STRICT_SOURCES is on; an empty value is off.
func StrictSources() bool {
	value, ok := os.LookupEnv(StrictSourcesEnv)
	if !ok || strings.TrimSpace(value) == "" {
		return false
	}
	return !(value == "0" || strings.EqualFold(value, "false") || strings.EqualFold(value, "off") ||
		strings.EqualFold(value, "no"))
}
