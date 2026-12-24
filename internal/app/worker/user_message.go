package worker

import (
	"encoding/json"
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// readUserMessage reads a Workflow user message's blocks and context messages as Harness content (Python
// user_message.read_user_message). A block this worker cannot read refuses the message.
func readUserMessage(message, context []map[string]any) (harness.Content, []harness.Content, error) {
	var content harness.Content
	for _, block := range message {
		encoded, err := json.Marshal(block)
		if err != nil {
			return nil, nil, err
		}
		if err := checkRunnableBlock(encoded); err != nil {
			return nil, nil, err
		}
		content = append(content, encoded)
	}
	var contexts []harness.Content
	for _, contextMessage := range context {
		var blocks []map[string]any
		if raw, ok := contextMessage["content"].([]any); ok {
			for _, item := range raw {
				if block, ok := item.(map[string]any); ok {
					blocks = append(blocks, block)
				}
			}
		}
		var content harness.Content
		for _, block := range blocks {
			encoded, _ := json.Marshal(block)
			content = append(content, encoded)
		}
		contexts = append(contexts, content)
	}
	return content, contexts, nil
}

// checkRunnableBlock refuses a block the harness cannot run (Python refuse_unsupported_blocks).
func checkRunnableBlock(encoded []byte) error {
	view := harness.ViewOf(encoded)
	switch view.Type {
	case "text", "image", "resource_link", "audio", "embedded_resource":
		return nil
	case "":
		return fmt.Errorf("a message block needs a type")
	}
	return fmt.Errorf("the Session Workflow message contract cannot carry a %q block", view.Type)
}
