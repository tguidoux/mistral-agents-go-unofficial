package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// The sign-in tools (Python REQUEST_SIGN_IN_TOOL and LIST_UNAUTHENTICATED_SOURCES_TOOL).
const (
	requestSignInID     = "builtin.auth.request_sign_in"
	listUnauthenticated = "builtin.auth.list_unauthenticated_sources"
)

const requestSignInSchema = `{"type": "object", "additionalProperties": false, "properties": {"sources": {"type": ` +
	`"array", "items": {"type": "object", "properties": {"type": {"description": "The kind of source.", "type": ` +
	`"string", "enum": ["connector"]}, "id": {"description": "The source's id.", "type": "string", "minLength": 1}}, ` +
	`"additionalProperties": false, "required": ["type", "id"]}, "description": "The sources to sign in to.", ` +
	`"minItems": 1}}, "required": ["sources"]}`

const listUnauthenticatedSchema = `{"type": "object", "additionalProperties": false, "properties": {"query": ` +
	`{"type": ["string", "null"], "description": "Keep only the sources whose name contains this text, ignoring case."}}}`

// requestSignInDescription is the tool's description; {where} names where the model finds the ids.
const requestSignInDescription = "Ask the user to sign in to sources you need, such as connectors. This call is " +
	"itself the prompt the user answers: do not ask them first. It waits for their answer. Pass each source's type " +
	"and id, as {where} them. A source that is already signed in can be signed in to again: do that only after its " +
	"tools or commands failed because it is signed out or its credentials expired. The result lists the sources " +
	"connected, with what each gives (its tools, credentials your commands use, or both), denied, or not connected."

const listUnauthenticatedDescription = "List the sources the user has not signed in to, with the type and id " +
	"request_sign_in takes. Pass query to keep only the sources whose name contains it. Sources that are already " +
	"connected are never in this list, and neither are sources that cannot be connected, so a source missing from " +
	"it is not necessarily connected: this tool cannot tell you which sources are connected."

// The reasons a sign-in did not connect a source (Python _NotConnectedReason), in the order the result lists them.
var notConnectedText = []struct{ reason, text string }{
	{"timeout", "The sign-in timed out without an answer for"},
	{"closed", "The sign-in ended without an answer for"},
	{"still_signed_out", "Still not signed in:"},
}

// deniedGuidance tells the model what to do after a refusal (Python denied_sign_in_guidance).
func deniedGuidance(labels string) string {
	return fmt.Sprintf("Do not request a sign-in to %s again or look for other credentials for them in this turn. "+
		"Tell the user what is still blocked, and continue with work that does not need it, including public access "+
		"that works. If an attempt without this sign-in fails on the same protected resource, do not keep trying "+
		"other routes to it.", labels)
}

// signInTools are the sign-in tools the session's connectors offer (Python the sign_in and
// list_unauthenticated_sources capabilities).
func (s *Set) signInTools(state *sessionState) []*harness.ToolSpec {
	c := s.config.Connectors
	if c == nil || !c.Interactive || state.connectorsFailed {
		return nil
	}
	unauthenticated, authenticated := false, false
	for _, conn := range state.connectors {
		unauthenticated = unauthenticated || conn.status == statusUnauthenticated
		authenticated = authenticated || conn.status == statusAuthenticated
	}
	if !unauthenticated && !authenticated {
		return nil
	}
	lists := unauthenticated && c.Discovery != nil
	var tools []*harness.ToolSpec
	if lists {
		tools = append(tools, &harness.ToolSpec{ID: listUnauthenticated, ModelName: "list_unauthenticated_sources",
			Kind: "builtin", Description: listUnauthenticatedDescription,
			InputSchema: json.RawMessage(listUnauthenticatedSchema), Run: s.listUnauthenticatedSources})
	}
	where := "a notice gives"
	if lists {
		where = "list_unauthenticated_sources or a notice gives"
	}
	tools = append(tools, &harness.ToolSpec{ID: requestSignInID, ModelName: "request_sign_in", Kind: "builtin",
		Description: strings.ReplaceAll(requestSignInDescription, "{where}", where),
		InputSchema: json.RawMessage(requestSignInSchema), Run: s.requestSignIn})
	return tools
}

func invalidArguments(tool string) harness.ToolOutcome {
	return harness.ErrorOutcome("invalid_arguments", tool+" got arguments outside its input schema")
}

// listUnauthenticatedSources lists the connectors the user can sign in to (Python list_unauthenticated_sources).
func (s *Set) listUnauthenticatedSources(_ context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	var arguments struct {
		Query *string `json:"query"`
	}
	if err := strictDecode(call.Arguments, &arguments); err != nil {
		return invalidArguments(listUnauthenticated)
	}
	query := ""
	if arguments.Query != nil {
		query = strings.ToLower(strings.TrimSpace(*arguments.Query))
	}
	type source struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	sources := []source{}
	state := s.state(call.SessionID)
	state.mu.Lock()
	for _, conn := range state.connectors {
		if conn.status != statusUnauthenticated {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(conn.name), query) {
			continue
		}
		sources = append(sources, source{Type: "connector", ID: conn.id, Name: conn.name})
	}
	state.mu.Unlock()
	output := map[string]any{"sources": sources}
	encoded, _ := json.Marshal(output)
	return harness.ToolOutcome{Content: harness.TextContent(string(encoded)), StructuredContent: encoded}
}

func strictDecode(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

// signInResult is what a sign-in reports (Python ConnectorSignInHandler._result).
type signInResult struct {
	requested    []string
	connected    []string
	denied       []string
	refused      []string
	notConnected map[string]string
}

// requestSignIn asks the user to sign in to connectors, then checks them (Python execute_sign_in).
func (s *Set) requestSignIn(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	var arguments struct {
		Sources []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"sources"`
	}
	if err := strictDecode(call.Arguments, &arguments); err != nil || len(arguments.Sources) == 0 {
		return invalidArguments(requestSignInID)
	}
	var requested []string
	for _, source := range arguments.Sources {
		if source.Type != "connector" || source.ID == "" {
			return invalidArguments(requestSignInID)
		}
		if !contains(requested, source.ID) {
			requested = append(requested, source.ID)
		}
	}
	state := s.state(call.SessionID)
	state.mu.Lock()
	byID := map[string]*connector{}
	for _, conn := range state.connectors {
		byID[conn.id] = conn
	}
	lists := s.config.Connectors.Discovery != nil
	var unknown, blocked, admitted, refused []string
	for _, id := range requested {
		conn, ok := byID[id]
		switch {
		case !ok:
			unknown = append(unknown, id)
		case conn.status != statusAuthenticated && conn.status != statusUnauthenticated:
			blocked = append(blocked, id)
		case state.refusals[call.TurnID][id]:
			refused = append(refused, id)
		default:
			admitted = append(admitted, id)
		}
	}
	requests := make([]harness.SignInRequest, 0, len(admitted))
	for _, id := range admitted {
		mode := "connect"
		if byID[id].status == statusAuthenticated {
			mode = "reconnect"
		}
		requests = append(requests, harness.SignInRequest{Source: "connector", ID: id, Name: byID[id].name, Mode: mode})
	}
	labels := map[string]string{}
	for id, conn := range byID {
		labels[id] = conn.name + " (" + id + ")"
	}
	refusal := s.signInRefusal(blocked, byID, len(blocked) < len(requested))
	state.mu.Unlock()
	if len(unknown) > 0 {
		where := "a notice gives"
		if lists {
			where = "list_unauthenticated_sources or a notice gives"
		}
		return harness.ErrorOutcome("invalid_arguments", fmt.Sprintf("No source the user can sign in to has the id "+
			"%s. Pass the type and id that %s.", strings.Join(unknown, ", "), where))
	}
	if len(blocked) > 0 {
		return harness.ErrorOutcome("invalid_arguments", refusal)
	}
	result := signInResult{requested: requested, refused: refused, notConnected: map[string]string{}}
	if len(admitted) == 0 {
		return result.outcome(labels)
	}
	if call.OpenSignIn == nil {
		for _, id := range admitted {
			result.notConnected[id] = "closed"
		}
		return result.outcome(labels)
	}
	answer, answered, timedOut := call.OpenSignIn(ctx, requests)
	if !answered {
		reason := "closed"
		if timedOut {
			reason = "timeout"
		}
		for _, id := range admitted {
			result.notConnected[id] = reason
		}
		return result.outcome(labels)
	}
	for _, id := range admitted {
		switch {
		case contains(answer.Connected, id):
			result.connected = append(result.connected, id)
		case contains(answer.Denied, id):
			result.denied = append(result.denied, id)
		default:
			result.notConnected[id] = "still_signed_out"
		}
	}
	if len(result.denied) > 0 {
		state.mu.Lock()
		if state.refusals[call.TurnID] == nil {
			state.refusals[call.TurnID] = map[string]bool{}
		}
		for _, id := range result.denied {
			state.refusals[call.TurnID][id] = true
		}
		state.mu.Unlock()
	}
	if len(result.connected) > 0 {
		result.connected = s.confirmSignIns(ctx, state, result.connected, result.notConnected)
	}
	return result.outcome(labels)
}

// signInRefusal is the failure of a sign-in to sources the user cannot sign in to (Python _refusal).
func (s *Set) signInRefusal(blocked []string, byID map[string]*connector, others bool) string {
	if len(blocked) == 0 {
		return ""
	}
	reasons := make([]string, 0, len(blocked))
	for _, id := range blocked {
		conn := byID[id]
		label := conn.name + " (" + id + ")"
		switch conn.status {
		case statusUnavailable:
			reasons = append(reasons, fmt.Sprintf("%s was temporarily unavailable when the connectors were last "+
				"listed (%s); they are listed again at the start of a later turn, less often while that keeps "+
				"failing", label, conn.reason))
		case statusUnsupported:
			reasons = append(reasons, fmt.Sprintf("%s is unavailable: %s", label, conn.reason))
		default:
			reasons = append(reasons, label+" cannot be signed in to from here")
		}
	}
	message := "The user cannot sign in to these sources now: " + strings.Join(reasons, "; ") + "."
	if others {
		message += " Call request_sign_in again without them."
	}
	return message
}

// confirmSignIns checks the connectors the user says they connected, then lists the connectors again when one is
// (Python apply_connected_connectors, then the refresh): it returns the connected ones and marks the others.
func (s *Set) confirmSignIns(ctx context.Context, state *sessionState, connected []string, notConnected map[string]string) []string {
	c := s.config.Connectors
	client, err := c.Client()
	if err != nil {
		for _, id := range connected {
			notConnected[id] = "still_signed_out"
		}
		return nil
	}
	api := connectorAPI{client: client}
	state.mu.Lock()
	byID := map[string]*connector{}
	for _, conn := range state.connectors {
		byID[conn.id] = conn
	}
	state.mu.Unlock()
	var bootstrap []bootstrapped
	var kept []string
	for _, id := range connected {
		conn := byID[id]
		var probed *connector
		if conn.discovered {
			if bootstrap == nil {
				bootstrap, err = api.bootstrap(ctx)
			}
			if err == nil {
				for _, found := range c.discovered(bootstrap) {
					if found.id == id {
						probed = found
					}
				}
			}
		} else {
			probed = c.describeSlot(ctx, api, ConnectorSlot{Name: id, CredentialsName: conn.credentialsName}, nil)
		}
		if probed != nil && probed.status == statusAuthenticated {
			kept = append(kept, id)
			continue
		}
		notConnected[id] = "still_signed_out"
	}
	if len(kept) > 0 {
		s.refreshConnectors(ctx, state)
	}
	return kept
}

// outcome is the sign-in's result: the text the model reads and the value a program reads.
func (r signInResult) outcome(labels map[string]string) harness.ToolOutcome {
	join := func(ids []string) string {
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = labels[id]
		}
		return strings.Join(out, ", ")
	}
	type ref struct {
		Type   string   `json:"type"`
		ID     string   `json:"id"`
		Access []string `json:"access,omitempty"`
		Reason string   `json:"reason,omitempty"`
	}
	output := struct {
		Connected    []ref `json:"connected"`
		Denied       []ref `json:"denied"`
		NotConnected []ref `json:"not_connected"`
	}{Connected: []ref{}, Denied: []ref{}, NotConnected: []ref{}}
	deniedSet := append(append([]string(nil), r.denied...), r.refused...)
	for _, id := range r.requested {
		switch {
		case contains(r.connected, id):
			output.Connected = append(output.Connected, ref{Type: "connector", ID: id, Access: []string{"tools"}})
		case contains(deniedSet, id):
			output.Denied = append(output.Denied, ref{Type: "connector", ID: id})
		case r.notConnected[id] != "":
			output.NotConnected = append(output.NotConnected, ref{Type: "connector", ID: id, Reason: r.notConnected[id]})
		}
	}
	var lines []string
	if len(r.connected) > 0 {
		lines = append(lines, fmt.Sprintf("Connected %s: their tools are now available.", join(r.connected)))
	}
	if len(r.denied) > 0 {
		lines = append(lines, fmt.Sprintf("The user denied %s.", join(r.denied)))
	}
	if len(r.refused) > 0 {
		lines = append(lines, fmt.Sprintf("The user denied %s earlier in this turn, so no sign-in opened for them "+
			"again.", join(r.refused)))
	}
	if len(deniedSet) > 0 {
		var ordered []string
		for _, id := range r.requested {
			if contains(deniedSet, id) {
				ordered = append(ordered, id)
			}
		}
		lines = append(lines, deniedGuidance(join(ordered)))
	}
	for _, entry := range notConnectedText {
		var ids []string
		for _, id := range r.requested {
			if r.notConnected[id] == entry.reason {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			lines = append(lines, fmt.Sprintf("%s %s.", entry.text, join(ids)))
		}
	}
	return harness.SourceToolResult(strings.Join(lines, " "), output)
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
