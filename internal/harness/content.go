// Package harness is the Go re-implementation of the closed `mistralai-vibe-harness` wheel that the Python SDK runs
// agents with: the agent loop (model calls, tool dispatch, hooks, permissions, callbacks, compaction, subagents), the
// in-process session store (history, events, turns, idempotency) and its journals, and the completion providers.
//
// The package does not import the public `agents` package: the SDK assembles an [AgentConfig] from an authored agent
// (Python `vibe_agents.sdk.assembly`) and reads sessions through [Runtime] (Python `app_server.session` procedures).
// Content blocks, history entries and events keep the session protocol's JSON shapes, so the SDK decodes them with
// its own types.
package harness

import (
	"encoding/json"
	"strings"
)

// Content is a list of content blocks, each kept as its session-protocol JSON object ({"type": "text", ...}).
type Content []json.RawMessage

// BlockView is the decoded fields of a content block the harness reads.
type BlockView struct {
	Type        string  `json:"type"`
	Text        *string `json:"text,omitempty"`
	URI         string  `json:"uri,omitempty"`
	MediaType   string  `json:"mediaType,omitempty"`
	AltText     string  `json:"altText,omitempty"`
	Name        string  `json:"name,omitempty"`
	Title       string  `json:"title,omitempty"`
	Description string  `json:"description,omitempty"`
	Size        *int64  `json:"size,omitempty"`
	Blob        *string `json:"blob,omitempty"`
}

// ViewOf decodes the fields of block; a block that does not decode has an empty view.
func ViewOf(block json.RawMessage) BlockView {
	var view BlockView
	_ = json.Unmarshal(block, &view)
	return view
}

// TextBlock returns a text block.
func TextBlock(text string) json.RawMessage {
	encoded, _ := json.Marshal(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{"text", text})
	return encoded
}

// TextContent returns content of one text block.
func TextContent(text string) Content { return Content{TextBlock(text)} }

// Text joins the text of the text blocks.
func (c Content) Text() string {
	var b strings.Builder
	for _, block := range c {
		view := ViewOf(block)
		if view.Type == "text" && view.Text != nil {
			b.WriteString(*view.Text)
		}
	}
	return b.String()
}

// Clone returns a copy of the content that shares no bytes.
func (c Content) Clone() Content {
	if c == nil {
		return nil
	}
	out := make(Content, len(c))
	for i, block := range c {
		out[i] = append(json.RawMessage(nil), block...)
	}
	return out
}

// IsBlank reports whether the content has no block, or only blank text blocks.
func (c Content) IsBlank() bool {
	for _, block := range c {
		view := ViewOf(block)
		if view.Type != "text" || (view.Text != nil && strings.TrimSpace(*view.Text) != "") {
			return false
		}
	}
	return true
}
