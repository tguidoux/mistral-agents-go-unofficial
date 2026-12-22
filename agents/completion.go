package agents

import (
	"encoding/json"
)

// CompletionConfig is a full model provider configuration, which replaces Agent provider (Python CompletionConfig:
// the Harness's MistralCompletionConfig, OpenAICompletionConfig, AnthropicCompletionConfig, ... or a custom
// CompletionConfigBase). The runtime phase builds the provider from it.
type CompletionConfig interface {
	// CompletionType is the config's wire "type", such as "mistral" or "openai".
	CompletionType() string
	// CompletionModel is the model the config calls; it must match the agent's model.
	CompletionModel() string
}

// ProviderCompletionConfig is a CompletionConfig given as its wire fields: Type, Model and the provider's other
// fields in Fields.
type ProviderCompletionConfig struct {
	Type   string
	Model  string
	Fields map[string]json.RawMessage
}

// CompletionType is the config's "type".
func (c ProviderCompletionConfig) CompletionType() string { return c.Type }

// CompletionModel is the config's "model".
func (c ProviderCompletionConfig) CompletionModel() string { return c.Model }

// MarshalJSON writes type, model and the other fields.
func (c ProviderCompletionConfig) MarshalJSON() ([]byte, error) {
	fields := unknownObject(c.Fields).clone()
	for key, value := range map[string]string{"type": c.Type, "model": c.Model} {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		fields[key] = encoded
	}
	return json.Marshal(fields)
}

// UnmarshalJSON reads type, model and keeps the other fields.
func (c *ProviderCompletionConfig) UnmarshalJSON(data []byte) error {
	var head struct {
		Type  string `json:"type"`
		Model string `json:"model"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	fields, err := extraFields(data, "type", "model")
	if err != nil {
		return err
	}
	*c = ProviderCompletionConfig{Type: head.Type, Model: head.Model, Fields: fields}
	return nil
}
