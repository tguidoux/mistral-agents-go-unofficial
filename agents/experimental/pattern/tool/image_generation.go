// Package tool mirrors mistralai.agents.experimental.pattern.tool: generate_image and edit_image, with the
// image_generation connector calls they share. Experimental: a minor release may change or remove them.
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/mistral"
)

// imageGenerationConnector is the connector the image tools call.
const imageGenerationConnector = "image_generation"

// ClientAPIKeyEnv is the second variable, after MISTRAL_API_KEY, the image tools read the key from.
const ClientAPIKeyEnv = "MISTRAL_CLIENT_API_KEY"

const (
	unavailable         = "Tell the user image generation is unavailable."
	cannotActAsUser     = "Image generation cannot act as the session user. " + unavailable
	notAvailableForUser = "The image_generation connector is not available for this API key or environment " +
		"(HTTP 404). " + unavailable
)

// ImageToolOption configures an image tool.
type ImageToolOption func(*imageToolConfig)

type imageToolConfig struct {
	client *mistral.Client
}

// ImageToolClient is Go only: the Mistral client the tool calls the connector with. It defaults to a client of
// MISTRAL_API_KEY or MISTRAL_CLIENT_API_KEY.
func ImageToolClient(client *mistral.Client) ImageToolOption {
	return func(c *imageToolConfig) { c.client = client }
}

// GenerateImageArgs are the arguments the model gives the image generation (Python GenerateImageArgs).
type GenerateImageArgs struct {
	Prompt string `json:"prompt" jsonschema:"description=Description of the image to generate.,minLength=1"`
}

// EditImageArgs are the arguments the model gives the image edit (Python EditImageArgs).
type EditImageArgs struct {
	Prompt   string `json:"prompt" jsonschema:"description=Description of the change to make to the image.,minLength=1"`
	ImageURL string `json:"image_url" jsonschema:"description=URL of the image to edit\\, such as one generate_image returned.,minLength=1"`
}

// GenerateImage is the generate_image tool: it generates an image with Mistral's image_generation connector.
//
// Give it to the agent in tools=:
//
//	generate, err := experimentalTool.GenerateImage()
//	agent, err := agents.New(model, agents.WithTools(generate))
//
// It returns one ImageContentBlock with the signed URL of the image. The model reads the URL, not the image. The
// URL expires, so download the image before it does. In your process, the tool uses MISTRAL_API_KEY or
// MISTRAL_CLIENT_API_KEY; on a deployed agent, it acts as the session user. A missing key, a refused call, a
// connector error or a response without a valid URL returns a ToolError.
func GenerateImage(opts ...ImageToolOption) (*agents.FuncTool, error) {
	config, err := newImageToolConfig(opts)
	if err != nil {
		return nil, err
	}
	return agents.NewTool("generate_image", func(ctx context.Context, in GenerateImageArgs) (agents.ImageContentBlock, error) {
		return callImageTool(ctx, config.client, "generate_image", map[string]any{"prompt": in.Prompt}, in.Prompt)
	}, agents.ToolDescription("Generate an image from a text prompt. Returns the URL of the image. You cannot see "+
		"the image: do not describe its content. The URL is signed and expires."), agents.ToolAccess(agents.ToolAccessDirect))
}

// EditImage is the edit_image tool: it edits an image with Mistral's image_generation connector.
//
// Give it to the agent in tools=:
//
//	edit, err := experimentalTool.EditImage()
//	agent, err := agents.New(model, agents.WithTools(edit))
//
// It returns one ImageContentBlock with the signed URL of the new image. The model reads the URL, not the image.
// The URL expires, so download the image before it does. In your process, the tool uses MISTRAL_API_KEY or
// MISTRAL_CLIENT_API_KEY; on a deployed agent, it acts as the session user. A missing key, a refused call, a
// connector error (for example, an image it cannot read) or a response without a valid URL returns a ToolError.
func EditImage(opts ...ImageToolOption) (*agents.FuncTool, error) {
	config, err := newImageToolConfig(opts)
	if err != nil {
		return nil, err
	}
	return agents.NewTool("edit_image", func(ctx context.Context, in EditImageArgs) (agents.ImageContentBlock, error) {
		return callImageTool(ctx, config.client, "edit_image", map[string]any{"prompt": in.Prompt,
			"image_url": in.ImageURL}, "")
	}, agents.ToolDescription("Edit an image from a text prompt and the URL of the image. Returns the URL of the new "+
		"image. You cannot see the image: do not describe its content. The URL is signed and expires."),
		agents.ToolAccess(agents.ToolAccessDirect))
}

func newImageToolConfig(opts []ImageToolOption) (*imageToolConfig, error) {
	config := &imageToolConfig{}
	for _, opt := range opts {
		opt(config)
	}
	if config.client != nil {
		return config, nil
	}
	key := strings.TrimSpace(os.Getenv(mistral.EnvAPIKey))
	if key == "" {
		key = strings.TrimSpace(os.Getenv(ClientAPIKeyEnv))
	}
	if key == "" {
		return nil, agents.NewToolError(fmt.Sprintf("Image generation is not configured: set MISTRAL_API_KEY or "+
			"%s. %s", ClientAPIKeyEnv, unavailable))
	}
	client, err := mistral.New(mistral.WithAPIKey(key))
	if err != nil {
		// The message names the variable, never the key.
		return nil, agents.NewToolError(fmt.Sprintf("Image generation is not configured: %v. %s", err, unavailable))
	}
	config.client = client
	return config, nil
}

// callImageTool calls a tool of the image_generation connector, and returns a block that links to the new image.
// The block has no media type: the URL's extension does not always match the file.
func callImageTool(ctx context.Context, client *mistral.Client, toolName string, arguments map[string]any,
	altText string) (agents.ImageContentBlock, error) {
	result, err := client.CallConnectorTool(ctx, imageGenerationConnector, toolName, arguments, "")
	if err != nil {
		return agents.ImageContentBlock{}, imageStatusError(err)
	}
	if result.IsError() {
		return agents.ImageContentBlock{}, agents.NewToolError("The image service reported an error: " + result.Text())
	}
	var image struct {
		URL string `json:"url"`
	}
	// The connector answers the URL as JSON in a text block; a bare object is read too.
	text := strings.TrimSpace(result.Text())
	if text == "" && len(result.Content) > 0 {
		text = strings.TrimSpace(string(result.Content[0]))
	}
	if err := json.Unmarshal([]byte(text), &image); err != nil || strings.TrimSpace(image.URL) == "" {
		return agents.ImageContentBlock{}, agents.NewToolError(
			"The image service returned a response this tool cannot read. Try again later.")
	}
	imageURL := strings.TrimSpace(image.URL)
	if !isValidImageURL(imageURL) {
		return agents.ImageContentBlock{}, agents.NewToolError("The image service returned an image URL that is not valid.")
	}
	block := agents.ImageContentBlock{URI: imageURL}
	if altText != "" {
		block.AltText = &altText
	}
	return block, nil
}

// imageStatusError maps a failed connector call to the message the model reads.
func imageStatusError(err error) *agents.ToolError {
	var status *mistral.APIStatusError
	if errors.As(err, &status) {
		switch {
		case status.StatusCode == 404:
			return agents.NewToolError(notAvailableForUser)
		case status.StatusCode == 429 || status.StatusCode >= 500:
			return agents.NewToolError(fmt.Sprintf("The image service is busy (HTTP %d). Try again later.",
				status.StatusCode))
		case status.StatusCode == 400 || status.StatusCode == 403:
			return agents.NewToolError(cannotActAsUser)
		}
		return agents.NewToolError(fmt.Sprintf("The image service refused the call (HTTP %d).", status.StatusCode))
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return agents.NewToolError("The image service did not answer in time. Try again later.")
	}
	var connection *mistral.APIConnectionError
	if errors.As(err, &connection) {
		return agents.NewToolError("The image service cannot be reached. Try again later.")
	}
	return agents.NewToolError(fmt.Sprintf("The image service returned an error (%T).", err))
}

// isValidImageURL reports whether the harness takes url as a link: HTTP or HTTPS, a host, and no character that
// needs percent-encoding.
func isValidImageURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return false
	}
	return !strings.ContainsAny(value, " \t\n\r\"<>\\^`{|}")
}
