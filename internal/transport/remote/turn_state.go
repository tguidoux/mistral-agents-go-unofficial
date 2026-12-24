package remote

import (
	"encoding/json"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// turnStateOf is the SDK's record of a Turn as the projection lists it (Python client.turn_reads._turn_record).
func turnStateOf(sessionID string, view turnView, p *projection) agents.TurnState {
	record := agents.TurnRecord{SessionID: sessionID, TurnID: view.ID}
	if view.TerminatedEventID != nil {
		record.Cursor = *view.TerminatedEventID
	} else if view.StartedAfterEventID != nil {
		record.Cursor = *view.StartedAfterEventID
	}
	termination := objectValue(view.Termination)
	outcome := stringValue(termination["outcome"])
	if view.Status != "terminated" {
		if callbacks := openCallbacksOf(p, view.ID); len(callbacks) > 0 {
			return agents.Blocked{TurnRecord: record, Callbacks: callbacks}
		}
		return agents.Running{TurnRecord: record}
	}
	record.Text = turnText(p, view.ID, termination)
	switch outcome {
	case "completed":
		completed := agents.Completed{TurnRecord: record}
		if stop, ok := termination["stopReason"].(string); ok && stop != "" {
			reason := agents.StopReason(stop)
			completed.StopReason = &reason
		}
		completed.Output = completedOutput(termination, record.Text)
		completed.ToolCalls = toolCallsOf(p, view.ID)
		return completed
	case "cancelled":
		cause, _ := termination["cause"].(string)
		return agents.Interrupted{TurnRecord: record, Cause: cause}
	case "failed":
		return agents.Failed{TurnRecord: record, Error: protocolErrorOf(objectValue(termination["error"]))}
	}
	raw, _ := json.Marshal(termination)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	return agents.UnknownOutcome{TurnRecord: record, Outcome: outcome, Raw: fields}
}

// turnText is the Turn's last assistant text: the termination's output when it holds text, else the last
// assistant message of the Turn.
func turnText(p *projection, turnID string, termination map[string]any) *string {
	if output, ok := termination["output"].(string); ok && output != "" {
		return &output
	}
	var text *string
	for _, entry := range p.rendered.Entries {
		if stringValue(entry["turn_id"]) != turnID || stringValue(entry["role"]) != "assistant" {
			continue
		}
		joined := ""
		for _, block := range listValue(entry["content"]) {
			if object := objectValue(block); object["type"] == "text" {
				joined += stringValue(object["text"])
			}
		}
		text = &joined
	}
	return text
}

// completedOutput is a Completed turn's output as the SDK reports it: the termination's output as JSON when it
// holds one, else the text as a JSON string.
func completedOutput(termination map[string]any, text *string) json.RawMessage {
	if output, ok := termination["output"]; ok && output != nil {
		encoded, _ := json.Marshal(output)
		return encoded
	}
	if text == nil {
		return nil
	}
	encoded, _ := json.Marshal(*text)
	return encoded
}

// toolCallsOf are the tool calls of a Turn, in order.
func toolCallsOf(p *projection, turnID string) []agents.ToolCall {
	var out []agents.ToolCall
	for _, entry := range p.rendered.Entries {
		if stringValue(entry["turn_id"]) != turnID || stringValue(entry["type"]) != "tool_call" {
			continue
		}
		arguments, _ := json.Marshal(entry["arguments"])
		out = append(out, agents.ToolCall{Name: stringValue(entry["name"]), Arguments: arguments})
	}
	return out
}

// openCallbacksOf is the callbacks of turnID the stream reports open.
func openCallbacksOf(p *projection, turnID string) []agents.OpenCallback {
	var out []agents.OpenCallback
	for _, id := range sortedCallbackIDs(p) {
		callback := p.rendered.ActiveCallbacks[id]
		if stringValue(callback["turnId"]) != turnID {
			continue
		}
		if open := openCallbackOf(callback); open != nil {
			out = append(out, open)
		}
	}
	return out
}

func sortedCallbackIDs(p *projection) []string {
	ids := make([]string, 0, len(p.rendered.ActiveCallbacks))
	for id := range p.rendered.ActiveCallbacks {
		ids = append(ids, id)
	}
	sortStrings(ids)
	return ids
}

// openCallbackOf adapts a canonical session callback to the SDK's OpenCallback. The wire kinds are "approval",
// "user_input", "auth" (the SDK's sign-in) and "client_tool"; another kind is an UnknownOpenCallback.
func openCallbackOf(callback map[string]any) agents.OpenCallback {
	header := agents.CallbackHeader{ID: stringValue(callback["id"]), SessionID: stringValue(callback["sessionId"]),
		TurnID: stringValue(callback["turnId"]), Kind: stringValue(callback["kind"])}
	if title, ok := callback["title"].(string); ok {
		header.Title = &title
	}
	switch header.Kind {
	case agents.CallbackKindApproval:
		request := agents.ApprovalRequest{Title: stringValue(callback["title"])}
		if input, ok := callback["input"]; ok && input != nil {
			request.Input, _ = json.Marshal(input)
		}
		if toolID := stringValue(callback["toolId"]); toolID != "" {
			request.Tool.ID = toolID
		}
		request.Tool.Name = stringValue(callback["name"])
		if hook, ok := callback["hook"].(string); ok {
			request.Hook = &hook
		}
		return agents.OpenApproval{CallbackHeader: header, Request: request}
	case agents.CallbackKindSignIn:
		var requests []agents.SignInRequest
		for _, item := range listValue(callback["requests"]) {
			object := objectValue(item)
			requests = append(requests, agents.SignInRequest{Source: agents.SignInSource(stringValue(object["source"])),
				ID: stringValue(object["id"]), Name: stringValue(object["name"]), Mode: agents.SignInMode(stringValue(object["mode"]))})
		}
		return agents.OpenSignIn{CallbackHeader: header, Requests: requests}
	case agents.CallbackKindClientTool:
		call := agents.ClientToolCall{Name: stringValue(callback["name"])}
		if args, ok := callback["input"].(map[string]any); ok {
			call.Arguments = rawMap(args)
		}
		return agents.OpenClientToolCall{CallbackHeader: header, Call: call}
	}
	return agents.UnknownOpenCallback{CallbackHeader: header, Raw: rawMap(callback)}
}

func rawMap(values map[string]any) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(values))
	for key, value := range values {
		encoded, _ := json.Marshal(value)
		out[key] = encoded
	}
	return out
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// protocolErrorOf is the SDK's ProtocolError of a wire one.
func protocolErrorOf(errorObject map[string]any) agents.ProtocolError {
	out := agents.ProtocolError{Message: stringValue(errorObject["message"]), Retryable: errorObject["retryable"] == true}
	if code := stringValue(errorObject["code"]); code != "" {
		out.Code = &code
	}
	if details := errorObject["details"]; details != nil {
		out.Details, _ = json.Marshal(details)
	}
	return out
}

func listValue(value any) []any {
	list, _ := value.([]any)
	return list
}
