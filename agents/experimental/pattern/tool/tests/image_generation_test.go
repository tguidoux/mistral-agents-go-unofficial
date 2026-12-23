package tests

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	experimentalTool "github.com/tguidoux/mistralai-agents-go/agents/experimental/pattern/tool"
	"github.com/tguidoux/mistralai-agents-go/internal/mistral"
)

// imageService fakes the connectors API: it records the call and answers as told.
type imageService struct {
	server   *httptest.Server
	status   int
	response string
	calls    []map[string]any
	paths    []string
}

func newImageService(t *testing.T) *imageService {
	t.Helper()
	service := &imageService{status: http.StatusOK,
		response: `{"content":[{"type":"text","text":"{\"url\":\"https://img.example.com/a.png\"}"}]}`}
	service.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.paths = append(service.paths, r.URL.Path)
		var body struct {
			Arguments map[string]any `json:"arguments"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		service.calls = append(service.calls, body.Arguments)
		w.WriteHeader(service.status)
		_, _ = io.WriteString(w, service.response)
	}))
	t.Cleanup(service.server.Close)
	return service
}

func imageClient(t *testing.T, service *imageService) experimentalTool.ImageToolOption {
	t.Helper()
	client, err := mistral.New(mistral.WithAPIKey("k"), mistral.WithServerURL(service.server.URL),
		mistral.WithMaxAttempts(1))
	require.NoError(t, err)
	return experimentalTool.ImageToolClient(client)
}

func TestGenerateImageReturnsImageBlock(t *testing.T) {
	service := newImageService(t)
	tool, err := experimentalTool.GenerateImage(imageClient(t, service))
	require.NoError(t, err)
	assert.Equal(t, agents.ToolAccessDirect, tool.ModelAccess())
	value, err := tool.Call(context.Background(), nil, json.RawMessage(`{"prompt":"a cat"}`))
	require.NoError(t, err)
	block, ok := value.(agents.ImageContentBlock)
	require.True(t, ok, "%T", value)
	assert.Equal(t, "https://img.example.com/a.png", block.URI)
	require.NotNil(t, block.AltText)
	assert.Equal(t, "a cat", *block.AltText)
	assert.Nil(t, block.MediaType)
	require.Len(t, service.calls, 1)
	assert.Equal(t, map[string]any{"prompt": "a cat"}, service.calls[0])
	assert.Equal(t, "/v1/connectors/image_generation/tools/generate_image/call", service.paths[0])
}

func TestEditImageSendsImageURL(t *testing.T) {
	service := newImageService(t)
	tool, err := experimentalTool.EditImage(imageClient(t, service))
	require.NoError(t, err)
	value, err := tool.Call(context.Background(), nil, json.RawMessage(
		`{"prompt":"a hat","image_url":"https://img.example.com/a.png"}`))
	require.NoError(t, err)
	block, ok := value.(agents.ImageContentBlock)
	require.True(t, ok, "%T", value)
	assert.Nil(t, block.AltText)
	assert.Equal(t, map[string]any{"prompt": "a hat", "image_url": "https://img.example.com/a.png"}, service.calls[0])
}

func TestImageToolsReadKeyFromEnvironment(t *testing.T) {
	t.Setenv(mistral.EnvAPIKey, "")
	t.Setenv(experimentalTool.ClientAPIKeyEnv, "")
	_, err := experimentalTool.GenerateImage()
	var toolError *agents.ToolError
	require.True(t, errors.As(err, &toolError), "%v", err)
	assert.Contains(t, toolError.Message, "Image generation is not configured: set MISTRAL_API_KEY or "+
		"MISTRAL_CLIENT_API_KEY.")

	service := newImageService(t)
	t.Setenv(experimentalTool.ClientAPIKeyEnv, "client-key")
	t.Setenv(mistral.EnvAPIURL, service.server.URL)
	tool, err := experimentalTool.GenerateImage()
	require.NoError(t, err)
	_, err = tool.Call(context.Background(), nil, json.RawMessage(`{"prompt":"x"}`))
	require.NoError(t, err)
	assert.Len(t, service.calls, 1)
}

func TestImageToolsMapErrors(t *testing.T) {
	service := newImageService(t)
	cases := []struct {
		status   int
		response string
		message  string
	}{
		{404, "", "The image_generation connector is not available for this API key or environment (HTTP 404)."},
		{429, "", "The image service is busy (HTTP 429). Try again later."},
		{503, "", "The image service is busy (HTTP 503). Try again later."},
		{403, "", "Image generation cannot act as the session user."},
		{418, "", "The image service refused the call (HTTP 418)."},
		{200, `{"content":[{"type":"text","text":"bad image"}],"metadata":{"mcp_meta":{"is_error":true}}}`,
			"The image service reported an error: bad image"},
		{200, `{"content":[{"type":"text","text":"not json"}]}`,
			"The image service returned a response this tool cannot read. Try again later."},
		{200, `{"content":[{"type":"text","text":"{\"url\":\"https:cat.png\"}"}]}`,
			"The image service returned an image URL that is not valid."},
	}
	for _, c := range cases {
		service.status, service.response = c.status, c.response
		tool, err := experimentalTool.GenerateImage(imageClient(t, service))
		require.NoError(t, err)
		_, err = tool.Call(context.Background(), nil, json.RawMessage(`{"prompt":"x"}`))
		var toolError *agents.ToolError
		require.True(t, errors.As(err, &toolError), "%d: %v", c.status, err)
		assert.Contains(t, toolError.Message, c.message)
	}
}

func TestImageToolsRefuseUnreachableService(t *testing.T) {
	// A server that closes every connection without an answer.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer server.Close()
	client, err := mistral.New(mistral.WithAPIKey("k"), mistral.WithServerURL(server.URL), mistral.WithMaxAttempts(1))
	require.NoError(t, err)
	tool, err := experimentalTool.GenerateImage(experimentalTool.ImageToolClient(client))
	require.NoError(t, err)
	_, err = tool.Call(context.Background(), nil, json.RawMessage(`{"prompt":"x"}`))
	var toolError *agents.ToolError
	require.True(t, errors.As(err, &toolError), "%v", err)
	// The client retries a dropped connection, then reports it as a timeout.
	assert.Contains(t, []string{"The image service cannot be reached. Try again later.",
		"The image service did not answer in time. Try again later."}, toolError.Message)
}
