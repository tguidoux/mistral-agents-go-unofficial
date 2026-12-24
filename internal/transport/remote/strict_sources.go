package remote

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// AGENTS_SDK_STRICT_SOURCES: raise at session start when an MCP server or a connector cannot be used (Python
// strict_sources.py). By default a Session starts without such a source, behind a notice for the developer
// and a context message for the model. With the setting on, the client that starts the Session reads the
// start's notices, cancels the Session and raises instead.

// StrictSourcesEnv is the setting's environment variable.
const StrictSourcesEnv = "AGENTS_SDK_STRICT_SOURCES"

// toolSchemaNotObject is the reason of a notice that left out only some of a server's tools.
const toolSchemaNotObject = "tool_schema_not_object"

// StrictSources reports whether AGENTS_SDK_STRICT_SOURCES is on; an empty value is off.
func StrictSources() bool {
	value, ok := os.LookupEnv(StrictSourcesEnv)
	if !ok || strings.TrimSpace(value) == "" {
		return false
	}
	return !(value == "0" || strings.EqualFold(value, "false") || strings.EqualFold(value, "off") || strings.EqualFold(value, "no"))
}

// unusableSources is the notice message of each MCP server or connector the Session started without (Python
// unusable_sources). Only the start's notices count: they name no Turn and come before the first Turn's
// entries.
func unusableSources(projection *projection) []string {
	var messages []string
	firstTurnIndex := -1
	for _, entry := range projection.rendered.Entries {
		if stringValue(entry["turn_id"]) != "" {
			index := int(numberValue(entry["index"]))
			if firstTurnIndex == -1 || index < firstTurnIndex {
				firstTurnIndex = index
			}
		}
	}
	for _, entry := range projection.rendered.Entries {
		if stringValue(entry["type"]) != "notice" || stringValue(entry["turn_id"]) != "" {
			continue
		}
		index := int(numberValue(entry["index"]))
		if firstTurnIndex != -1 && index >= firstTurnIndex {
			continue
		}
		if sourceLeftOut(entry["details"]) {
			messages = append(messages, stringValue(entry["message"]))
		}
	}
	return messages
}

// sourceLeftOut reports whether a notice's details name a capability source the Session started without.
func sourceLeftOut(details any) bool {
	object, ok := details.(map[string]any)
	if !ok {
		return false
	}
	if _, ok := object["source_id"].(string); !ok {
		return false
	}
	// The server and its other tools work when only some of its tools were left out.
	return stringValue(object["reason"]) != toolSchemaNotObject
}

// sourcesLeftOutError is the error for a Session that projection shows started without a source, or nil.
func sourcesLeftOutError(projection *projection) error {
	messages := unusableSources(projection)
	if len(messages) == 0 {
		return nil
	}
	var listed strings.Builder
	for _, message := range messages {
		listed.WriteString("- ")
		listed.WriteString(message)
		listed.WriteString("\n")
	}
	return agents.NewSourcesLeftOutError(fmt.Sprintf("%s is on, and Session %s started without these sources:\n%s"+
		"Fix them, or turn %s off to start without them.", StrictSourcesEnv, projection.sessionID(), listed.String(),
		StrictSourcesEnv))
}

// raiseIfSourcesLeftOut cancels the started Session and raises SourcesLeftOutError when it has no tools of a
// source, with strict on (Python raise_if_sources_left_out). Only the root's sources are read.
func (t *Transport) raiseIfSourcesLeftOut(ctx context.Context, projection *projection, strict bool) error {
	if !strict {
		return nil
	}
	err := sourcesLeftOutError(projection)
	if err == nil {
		return nil
	}
	cancelErr := t.Cancel(ctx, t.sessionID)
	if cancelErr != nil {
		return agents.NewSourcesLeftOutError(err.Error() + fmt.Sprintf(" Session %s could not be cancelled: %v. To end "+
			"it: session(%s).Cancel().", t.sessionID, cancelErr, pyfmt.Repr(t.sessionID)))
	}
	return err
}

func numberValue(value any) float64 {
	number, _ := value.(float64)
	return number
}
