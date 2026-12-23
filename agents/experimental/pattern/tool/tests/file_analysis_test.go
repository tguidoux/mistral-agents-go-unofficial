package tests

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	experimentalTool "github.com/tguidoux/mistralai-agents-go/agents/experimental/pattern/tool"
	"github.com/tguidoux/mistralai-agents-go/internal/mistral"
)

// pngBytes is a small PNG: enough of a signature for the media type sniff.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), []byte("0123456789abcdef")...)

// pdfBytes is a PDF whose signature is within the first 1024 bytes.
var pdfBytes = append([]byte("%PDF-1.4\n"), []byte("1 0 obj\n<<>>\nendobj\n")...)

// fakeSandbox is the Session's sandbox the file analysis tools read from and write to.
type fakeSandbox struct {
	workspace string
	mu        sync.Mutex
	files     map[string][]byte
	reads     []string
	writes    []string
	readErr   error
}

func (s *fakeSandbox) Workspace() string  { return s.workspace }
func (s *fakeSandbox) IsExecutable() bool { return true }
func (s *fakeSandbox) Execute(context.Context, string, agents.ExecuteOptions) (agents.SandboxExecutionResult, error) {
	return agents.SandboxExecutionResult{}, nil
}
func (s *fakeSandbox) ReadFile(_ context.Context, path string, _ int) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, path)
	if s.readErr != nil {
		return nil, s.readErr
	}
	content, ok := s.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return content, nil
}
func (s *fakeSandbox) WriteFile(_ context.Context, name string, content []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, name)
	s.files[name] = content
	return name, nil
}

func analysisContext(sandbox agents.HookSandbox) *agents.ToolCallbackContext {
	return agents.NewToolCallbackContext(agents.CallbackSession{ID: "s", TurnID: "t"}, sandbox, "c", nil)
}

// mistralService fakes the chat completion and OCR APIs.
type mistralService struct {
	server   *httptest.Server
	status   int
	response string
	requests []map[string]any
	paths    []string
}

func newMistralService(t *testing.T) *mistralService {
	t.Helper()
	service := &mistralService{status: http.StatusOK}
	service.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.paths = append(service.paths, r.URL.Path)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		service.requests = append(service.requests, body)
		w.WriteHeader(service.status)
		_, _ = io.WriteString(w, service.response)
	}))
	t.Cleanup(service.server.Close)
	return service
}

func (s *mistralService) client(t *testing.T) *mistral.Client {
	t.Helper()
	client, err := mistral.New(mistral.WithAPIKey("k"), mistral.WithServerURL(s.server.URL), mistral.WithMaxAttempts(1))
	require.NoError(t, err)
	return client
}

func TestAnalyzeImageAnswersQuestion(t *testing.T) {
	service := newMistralService(t)
	service.response = `{"id":"x","object":"chat.completion","model":"mistral-large-4","created":1,"choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"A red cat."},"finish_reason":"stop"}]}`
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{"/work/cat.png": pngBytes}}
	tool, err := experimentalTool.AnalyzeImage(experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	assert.Equal(t, agents.ToolAccessDirect, tool.ModelAccess())
	assert.Contains(t, tool.Definition().Description, "call ocr_document first")
	value, err := tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"cat.png","question":"What is it?"}`))
	require.NoError(t, err)
	assert.Equal(t, "Image analysis for /work/cat.png:\n\nA red cat.", value)
	require.Len(t, service.requests, 1)
	assert.Equal(t, "/v1/chat/completions", service.paths[0])
	assert.Equal(t, "mistral-large-4", service.requests[0]["model"])
	assert.Equal(t, "low", service.requests[0]["reasoning_effort"])
	assert.Equal(t, float64(4000), service.requests[0]["max_tokens"])
	messages := service.requests[0]["messages"].([]any)
	chunks := messages[1].(map[string]any)["content"].([]any)
	assert.Equal(t, "image_url", chunks[0].(map[string]any)["type"])
	assert.True(t, strings.HasPrefix(chunks[0].(map[string]any)["image_url"].(string),
		"data:image/png;base64,"), "the image goes as a data URL")
	assert.Equal(t, "What is it?", chunks[1].(map[string]any)["text"])
	assert.Equal(t, "image_analysis", service.requests[0]["metadata"].(map[string]any)["call_type"])
}

func TestAnalyzeImageRefusesPDFAndUnsupportedFiles(t *testing.T) {
	service := newMistralService(t)
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{
		"/work/doc.pdf": pdfBytes, "/work/notes.txt": []byte("hello"), "/work/cat.png": pngBytes}}
	tool, err := experimentalTool.AnalyzeImage(experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	cases := map[string]string{
		"doc.pdf":     "analyze_image cannot inspect PDFs directly. Call ocr_document first, then analyze an extracted image path.",
		"notes.txt":   "analyze_image supports only PNG, JPEG, GIF, and WebP images.",
		"missing.png": "No file at /work/missing.png in the sandbox.",
	}
	for path, message := range cases {
		_, err := tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"`+path+`","question":"q"}`))
		var toolError *agents.ToolError
		require.True(t, errors.As(err, &toolError), "%s: %v", path, err)
		assert.Contains(t, toolError.Message, message)
	}
	assert.Empty(t, service.requests, "no request is made for a refused file")

	// Without ocr_document, a PDF's error does not send the model to it.
	withoutOCR, err := experimentalTool.AnalyzeImageTool("mistral-large-4", false,
		experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	assert.Contains(t, withoutOCR.Definition().Description, "It cannot read PDFs")
	_, err = withoutOCR.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"doc.pdf","question":"q"}`))
	var toolError *agents.ToolError
	require.True(t, errors.As(err, &toolError))
	assert.Contains(t, toolError.Message, "Extract the PDF's text with a command in the sandbox instead.")

	// Another model, and a model that may stop reasoning, gets the answer-only budget.
	service.response = `{"id":"x","object":"chat.completion","created":1,"choices":[{"index":0,"message":{"role":"assistant",` +
		`"content":"ok"},"finish_reason":"stop"}]}`
	medium, err := experimentalTool.AnalyzeImageTool("mistral-medium-3-5", true,
		experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	_, err = medium.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"cat.png","question":"q"}`))
	require.NoError(t, err)
	assert.Equal(t, "mistral-medium-3-5", service.requests[0]["model"])
	assert.Equal(t, "none", service.requests[0]["reasoning_effort"])
	assert.Equal(t, float64(400), service.requests[0]["max_tokens"])
	_, err = experimentalTool.AnalyzeImageTool("", true)
	assert.Error(t, err, "a variant needs a model")
}

func TestAnalyzeImageNeedsSandboxAndQuestion(t *testing.T) {
	service := newMistralService(t)
	tool, err := experimentalTool.AnalyzeImage(experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	_, err = tool.Call(context.Background(), analysisContext(nil), json.RawMessage(`{"path":"a.png","question":"q"}`))
	var toolError *agents.ToolError
	require.True(t, errors.As(err, &toolError))
	assert.Contains(t, toolError.Message, "analyze_image needs the Session's sandbox")
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{"/work/a.png": pngBytes}}
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"a.png","question":"  "}`))
	require.True(t, errors.As(err, &toolError))
	assert.Equal(t, "analyze_image requires a non-empty question.", toolError.Message)
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"upload://x","question":"q"}`))
	require.True(t, errors.As(err, &toolError))
	assert.Contains(t, toolError.Message, "Call materialize_resource")
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"https://x/y","question":"q"}`))
	require.True(t, errors.As(err, &toolError))
	assert.Equal(t, "analyze_image accepts only sandbox paths or local file:/// URIs.", toolError.Message)
	service.response = `{"id":"x","object":"chat.completion","created":1,"choices":[{"index":0,"message":{"role":"assistant",` +
		`"content":"ok"},"finish_reason":"stop"}]}`
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"file:///work/a.png","question":"q"}`))
	require.NoError(t, err, "a file:/// URI is a sandbox path")
	assert.Equal(t, "/work/a.png", sandbox.reads[len(sandbox.reads)-1])
}

func TestAnalyzeImageMapsRequestFailures(t *testing.T) {
	service := newMistralService(t)
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{"/work/a.png": pngBytes}}
	tool, err := experimentalTool.AnalyzeImage(experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	service.status, service.response = http.StatusBadGateway, `{"message":"boom"}`
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"a.png","question":"q"}`))
	var toolError *agents.ToolError
	require.True(t, errors.As(err, &toolError))
	assert.Equal(t, "Image analysis request failed (HTTP 502).", toolError.Message)
	service.status, service.response = http.StatusOK, `{"id":"x","object":"chat.completion","created":1,"choices":[{"index":0,`+
		`"message":{"role":"assistant","content":"   "},"finish_reason":"stop"}]}`
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"a.png","question":"q"}`))
	require.True(t, errors.As(err, &toolError))
	assert.Equal(t, "Image analysis returned no text.", toolError.Message)
}

func TestOCRDocumentWritesArtifactsAndReusesThem(t *testing.T) {
	service := newMistralService(t)
	image := base64.StdEncoding.EncodeToString(pngBytes)
	service.response = `{"model":"mistral-ocr-4-1","pages":[{"index":0,"markdown":"# Title\n\n![img-0](img-0)","images":` +
		`[{"id":"img-0","image_base64":"` + image + `"}]},{"index":1,"markdown":"Second page","images":[]}],"usage_info":{"pages_processed":2}}`
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{"/work/doc.pdf": pdfBytes}}
	tool, err := experimentalTool.OCRDocument(experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	assert.Equal(t, agents.ToolAccessDirect, tool.ModelAccess())
	value, err := tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"doc.pdf"}`))
	require.NoError(t, err)
	require.Len(t, service.requests, 1)
	assert.Equal(t, "/v1/ocr", service.paths[0])
	assert.Equal(t, "mistral-ocr-4-1", service.requests[0]["model"])
	assert.Equal(t, true, service.requests[0]["include_image_base64"], "a PDF asks for its images")
	document := service.requests[0]["document"].(map[string]any)
	assert.Equal(t, "document_url", document["type"])
	assert.True(t, strings.HasPrefix(document["document_url"].(string), "data:application/pdf;base64,"))

	root := "/tool-results/ocr/" + sha256Hex(pdfBytes)
	assert.Contains(t, value, "OCR completed for /work/doc.pdf.\n- Pages: 2 ("+root+"/pages)\n- Extracted images: 1\n"+
		"- Images: "+root+"/images\n- Transcript: "+root+"/transcript.md\n- Manifest: "+root+"/manifest.json")
	assert.Contains(t, value, "--- Page 1 ---\n\n# Title\n\n[Extracted image: "+root+"/images/page-0001-image-0001.png]")
	assert.Contains(t, value, "--- Page 2 ---\n\nSecond page")
	assert.Len(t, sandbox.writes, 5, "two pages, one image, the transcript and the manifest")
	transcript := string(sandbox.files[root+"/transcript.md"])
	assert.Contains(t, transcript, "--- Page 2 ---")
	var manifest struct {
		SchemaVersion    int    `json:"schema_version"`
		SourceSHA256     string `json:"source_sha256"`
		TranscriptSHA256 string `json:"transcript_sha256"`
		TranscriptBytes  int    `json:"transcript_bytes"`
		Pages            []struct {
			Path   string `json:"path"`
			Images []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Path   string `json:"path"`
			} `json:"images"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(sandbox.files[root+"/manifest.json"], &manifest))
	assert.Equal(t, 1, manifest.SchemaVersion)
	assert.Equal(t, sha256Hex(pdfBytes), manifest.SourceSHA256)
	assert.Equal(t, sha256Hex([]byte(transcript)), manifest.TranscriptSHA256)
	assert.Equal(t, len(transcript), manifest.TranscriptBytes)
	assert.Equal(t, "available", manifest.Pages[0].Images[0].Status)
	assert.Equal(t, root+"/images/page-0001-image-0001.png", manifest.Pages[0].Images[0].Path)
	assert.Equal(t, pngBytes, sandbox.files[root+"/images/page-0001-image-0001.png"])

	// The same document again reuses the artifacts without a second OCR call.
	again, err := tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"doc.pdf"}`))
	require.NoError(t, err)
	assert.Equal(t, value, again)
	assert.Len(t, service.requests, 1, "no second OCR call")
	assert.Len(t, sandbox.writes, 5, "nothing is written again")

	// A changed transcript is a cache miss.
	sandbox.files[root+"/transcript.md"] = []byte("tampered")
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"doc.pdf"}`))
	require.NoError(t, err)
	assert.Len(t, service.requests, 2)
}

func sha256Hex(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

func TestOCRDocumentImageAndRefusals(t *testing.T) {
	service := newMistralService(t)
	service.response = `{"model":"mistral-ocr-4-1","pages":[{"index":0,"markdown":"![img-9](img-9)","images":[{"id":"img-9"}]}],` +
		`"usage_info":{"pages_processed":1}}`
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{
		"/work/a.png": pngBytes, "/work/notes.txt": []byte("hello")}}
	tool, err := experimentalTool.OCRDocument(experimentalTool.FileAnalysisClient(service.client(t)))
	require.NoError(t, err)
	value, err := tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"a.png"}`))
	require.NoError(t, err)
	assert.Equal(t, false, service.requests[0]["include_image_base64"], "an image does not ask for extracted images")
	assert.Equal(t, "image_url", service.requests[0]["document"].(map[string]any)["type"])
	assert.Contains(t, value, "- Extracted images: 0")
	assert.NotContains(t, value, "- Images:", "no image, no images directory")
	root := "/tool-results/ocr/" + sha256Hex(pngBytes)
	assert.Contains(t, string(sandbox.files[root+"/pages/page-0001.md"]), "[Extracted image unavailable: img-9]")

	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"notes.txt"}`))
	var toolError *agents.ToolError
	require.True(t, errors.As(err, &toolError))
	assert.Equal(t, "ocr_document supports only PDF, PNG, JPEG, GIF, and WebP files.", toolError.Message)
	_, err = tool.Call(context.Background(), analysisContext(nil), json.RawMessage(`{"path":"a.png"}`))
	require.True(t, errors.As(err, &toolError))
	assert.Contains(t, toolError.Message, "ocr_document needs the Session's sandbox")
	// A status the client does not retry, on a document whose artifacts are not cached.
	sandbox.files["/work/b.png"] = append([]byte("\x89PNG\r\n\x1a\n"), []byte("other")...)
	service.status, service.response = http.StatusUnauthorized, `{"message":"no"}`
	_, err = tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"b.png"}`))
	require.True(t, errors.As(err, &toolError), "%v", err)
	assert.Equal(t, "OCR request failed (HTTP 401).", toolError.Message)
	_, err = experimentalTool.OCRDocumentTool("")
	assert.Error(t, err)
}

func TestOCRDocumentLargeTranscriptIsPreviewed(t *testing.T) {
	service := newMistralService(t)
	service.response = `{"model":"mistral-ocr-4-1","pages":[{"index":0,"markdown":"` + strings.Repeat("word ", 5000) +
		`","images":[]}],"usage_info":{"pages_processed":1}}`
	sandbox := &fakeSandbox{workspace: "/work", files: map[string][]byte{"/work/a.png": pngBytes}}
	tool, err := experimentalTool.OCRDocument(experimentalTool.FileAnalysisClient(service.client(t)),
		experimentalTool.FileAnalysisOCRSettings(experimentalTool.DocumentOCRSettings{MaxOutputBytes: 2_000, PreviewBytes: 500}))
	require.NoError(t, err)
	value, err := tool.Call(context.Background(), analysisContext(sandbox), json.RawMessage(`{"path":"a.png"}`))
	require.NoError(t, err)
	assert.Contains(t, value, "The OCR transcript is large. Search the pages directory with grep")
	assert.Contains(t, value, "<truncated-output>\n--- Page 1 ---")
	assert.Contains(t, value, "\n</truncated-output>")
	assert.LessOrEqual(t, len(value.(string)), 2_000)
}
