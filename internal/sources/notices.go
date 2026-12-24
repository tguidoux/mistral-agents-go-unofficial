package sources

import (
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// Notice is a source the session cannot use, or uses only in part (Python CapabilitySourceNotice).
type Notice struct {
	SourceID string
	// Public is the notice the user reads; Context the message the model reads.
	Public  string
	Context string
	// Reason names why an MCP server's tools are unavailable, or why a connector is.
	Reason string
	// Connector and Status are a connector notice's (Python ConnectorNoticeDetails).
	Connector string
	Status    string
}

// details are the notice's details (Python _capability_notice_details).
func (n Notice) details() map[string]any {
	details := map[string]any{"source_id": n.SourceID}
	switch {
	case n.Connector != "":
		details["connector"] = n.Connector
		details["status"] = n.Status
		if n.Reason != "" {
			details["reason"] = n.Reason
		}
	case n.Reason != "":
		details["reason"] = n.Reason
	}
	return details
}

// key tells notices apart, so a notice is published once while it stands (Python _capability_notice_key).
func (n Notice) key() string {
	key := "capability:" + n.SourceID
	switch {
	case n.Connector != "":
		return key + "#" + n.Status
	case n.Reason == ReasonToolSchemaNotObject:
		return key + "#" + n.Reason + "#" + n.Public
	case n.Reason != "":
		return key + "#" + n.Reason
	}
	return key
}

// LeftOutSource reports whether a notice's details name a source the session started without (Python
// _source_left_out): a notice that left out only some of a server's tools does not.
func LeftOutSource(details map[string]any) bool {
	if _, ok := details["source_id"].(string); !ok {
		return false
	}
	reason, _ := details["reason"].(string)
	return reason != ReasonToolSchemaNotObject
}

// noticeState is what a session has shown of its sources' notices (Python shown_notices).
type noticeState struct {
	shown []string
}

// shownFor reports whether a notice of source was shown.
func (s *noticeState) shownFor(sourceID string) bool {
	key := "capability:" + sourceID
	for _, shown := range s.shown {
		if shown == key || strings.HasPrefix(shown, key+"#") {
			return true
		}
	}
	return false
}

// replace publishes the notices not shown yet and returns the context messages to deliver: the sources that
// recovered and the notices not shown yet (Python replace_capability_notices, with the context delivered at once).
func (s *noticeState) replace(notices []Notice, healthy map[string]string, healthyOrder []string) ([]harness.SourceNotice, []harness.SourceContext) {
	current := map[string]bool{}
	for _, notice := range notices {
		current[notice.key()] = true
	}
	var order []string
	texts := map[string]string{}
	put := func(sourceID, text string) {
		if _, ok := texts[sourceID]; !ok {
			order = append(order, sourceID)
		}
		texts[sourceID] = text
	}
	recovered := map[string]string{}
	for _, sourceID := range healthyOrder {
		if !s.shownFor(sourceID) {
			continue
		}
		stillShown := false
		for _, notice := range notices {
			if notice.SourceID == sourceID && s.isShown(notice.key()) {
				stillShown = true
			}
		}
		if !stillShown {
			recovered[sourceID] = healthy[sourceID]
			put(sourceID, healthy[sourceID])
		}
	}
	for _, notice := range notices {
		if s.isShown(notice.key()) {
			continue
		}
		text := notice.Context
		if prefix, ok := recovered[notice.SourceID]; ok {
			text = prefix + " " + text
		}
		put(notice.SourceID, text)
	}
	var kept []string
	for _, key := range s.shown {
		if current[key] {
			kept = append(kept, key)
		}
	}
	s.shown = kept
	var published []harness.SourceNotice
	for _, notice := range notices {
		if s.isShown(notice.key()) {
			continue
		}
		s.shown = append(s.shown, notice.key())
		published = append(published, harness.SourceNotice{Message: notice.Public, Details: notice.details()})
	}
	contexts := make([]harness.SourceContext, 0, len(order))
	for _, sourceID := range order {
		contexts = append(contexts, harness.SourceContext{SourceID: sourceID, Text: texts[sourceID]})
	}
	return published, contexts
}

func (s *noticeState) isShown(key string) bool {
	for _, shown := range s.shown {
		if shown == key {
			return true
		}
	}
	return false
}

// connectorContextMaxChars bounds the combined connector context message (Python CONNECTOR_CONTEXT_MAX_CHARS).
const connectorContextMaxChars = 1000

// combinedConnectorContext joins the context messages of the connectors an AllConnectors selection lists into one
// (Python capability_context_to_deliver): the failed connectors first, then the ones that recovered, leaving out
// the last ones while the message is too long.
func combinedConnectorContext(contexts []harness.SourceContext, healthy map[string]string) []harness.SourceContext {
	var catalog *string
	var failed, recoveredTexts []string
	var out []harness.SourceContext
	position := -1
	for _, context := range contexts {
		switch {
		case context.SourceID == connectorsSourceID:
			text := context.Text
			catalog = &text
		case strings.HasPrefix(context.SourceID, connectorsSourceID+":"):
			if _, ok := healthy[context.SourceID]; ok {
				recoveredTexts = append(recoveredTexts, context.Text)
			} else {
				failed = append(failed, context.Text)
			}
		default:
			out = append(out, context)
			continue
		}
		if position < 0 {
			position = len(out)
		}
	}
	if position < 0 || len(failed)+len(recoveredTexts) == 0 {
		return contexts
	}
	texts := append(append([]string(nil), failed...), recoveredTexts...)
	shown := len(texts)
	text := connectorText(catalog, texts, len(failed), shown)
	for len(text) > connectorContextMaxChars && shown > 0 {
		shown--
		text = connectorText(catalog, texts, len(failed), shown)
	}
	combined := harness.SourceContext{SourceID: connectorsSourceID, Text: text}
	return append(out[:position:position], append([]harness.SourceContext{combined}, out[position:]...)...)
}

func connectorText(catalog *string, texts []string, failedCount, shown int) string {
	var parts []string
	if catalog != nil {
		parts = append(parts, *catalog)
	}
	parts = append(parts, texts[:shown]...)
	hiddenFailed := max(failedCount-shown, 0)
	hiddenRecovered := len(texts) - max(shown, failedCount)
	if hiddenFailed > 0 {
		parts = append(parts, leftOut(hiddenFailed, parts)+" cannot be used now.")
	}
	if hiddenRecovered > 0 {
		verb := "are"
		if hiddenRecovered == 1 {
			verb = "is"
		}
		parts = append(parts, leftOut(hiddenRecovered, parts)+" "+verb+" available again.")
	}
	return strings.Join(parts, " ")
}

func leftOut(count int, texts []string) string {
	noun := "connectors"
	if count == 1 {
		noun = "connector"
	}
	if len(texts) > 0 {
		return "And " + itoa(count) + " other " + noun
	}
	return itoa(count) + " " + noun
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
