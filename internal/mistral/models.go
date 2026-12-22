package mistral

import (
	"context"
	"net/http"
)

// ModelCapabilities says what a model can do.
type ModelCapabilities struct {
	CompletionChat  bool `json:"completion_chat"`
	CompletionFIM   bool `json:"completion_fim"`
	FunctionCalling bool `json:"function_calling"`
	FineTuning      bool `json:"fine_tuning"`
	Vision          bool `json:"vision"`
	OCR             bool `json:"ocr"`
	Classification  bool `json:"classification"`
	Moderation      bool `json:"moderation"`
	Audio           bool `json:"audio"`
	Reasoning       bool `json:"reasoning"`
	Embedding       bool `json:"embedding"`
}

// ModelCard describes a model (Python `BaseModelCard | FTModelCard`; Type is "base" or "fine-tuned").
type ModelCard struct {
	ID                          string            `json:"id"`
	Object                      string            `json:"object,omitempty"`
	Created                     int64             `json:"created,omitempty"`
	OwnedBy                     string            `json:"owned_by,omitempty"`
	Name                        *string           `json:"name,omitempty"`
	Description                 *string           `json:"description,omitempty"`
	Aliases                     []string          `json:"aliases,omitempty"`
	Capabilities                ModelCapabilities `json:"capabilities"`
	MaxContextLength            int               `json:"max_context_length,omitempty"`
	DefaultModelTemperature     *float64          `json:"default_model_temperature,omitempty"`
	Deprecation                 *string           `json:"deprecation,omitempty"`
	DeprecationReplacementModel *string           `json:"deprecation_replacement_model,omitempty"`
	Type                        string            `json:"type,omitempty"`
	// Archived and Job are set on fine-tuned models.
	Archived bool   `json:"archived,omitempty"`
	Job      string `json:"job,omitempty"`
	Root     string `json:"root,omitempty"`
}

// ContextWindow returns the model's context length in tokens, the API default (32768) when it names none.
func (m ModelCard) ContextWindow() int {
	if m.MaxContextLength > 0 {
		return m.MaxContextLength
	}
	return 32768
}

// ModelList is the answer of GET /v1/models.
type ModelList struct {
	Object string      `json:"object"`
	Data   []ModelCard `json:"data"`
}

// ListModels lists the models available to the caller (Python `client.models.list`).
func (c *Client) ListModels(ctx context.Context, opts ...RequestOption) (*ModelList, error) {
	var list ModelList
	if err := c.Do(ctx, http.MethodGet, "/v1/models", nil, &list, opts...); err != nil {
		return nil, err
	}
	return &list, nil
}

// RetrieveModel returns one model (GET /v1/models/{model_id}).
func (c *Client) RetrieveModel(ctx context.Context, modelID string, opts ...RequestOption) (*ModelCard, error) {
	var card ModelCard
	if err := c.Do(ctx, http.MethodGet, "/v1/models/"+PathEscape(modelID), nil, &card, opts...); err != nil {
		return nil, err
	}
	return &card, nil
}
