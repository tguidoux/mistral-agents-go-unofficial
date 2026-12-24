package mistral_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

func TestUploadFileMultipartIsResentOnRetry(t *testing.T) {
	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1/files", r.URL.Path)
		require.NoError(t, r.ParseMultipartForm(1<<20))
		assert.Equal(t, "ocr", r.FormValue("purpose"))
		assert.Equal(t, "user", r.FormValue("visibility"))
		file, header, err := r.FormFile("file")
		require.NoError(t, err)
		content, err := io.ReadAll(file)
		require.NoError(t, err)
		assert.Equal(t, "report.pdf", header.Filename)
		assert.Equal(t, "application/pdf", header.Header.Get("Content-Type"))
		assert.Equal(t, "%PDF-1.7", string(content))
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"id":"f1","object":"file","bytes":8,"created_at":1,"filename":"report.pdf","purpose":"ocr"}`)
	})
	upload := mistral.BytesUpload("report.pdf", []byte("%PDF-1.7"))
	upload.ContentType = "application/pdf"
	upload.Purpose = mistral.FilePurposeOCR
	upload.Visibility = mistral.FileVisibilityUser
	file, err := client.UploadFile(context.Background(), upload)
	require.NoError(t, err)
	assert.Equal(t, int32(2), calls.Load())
	assert.Equal(t, "f1", file.ID)
	assert.Equal(t, int64(8), *file.Bytes)
}

func TestFileEndpoints(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/v1/files/a%2Fb":
			fmt.Fprint(w, `{"id":"a/b","filename":"x.txt","purpose":"ocr"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files/f1/content":
			fmt.Fprint(w, "hello")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files/f1/url":
			assert.Equal(t, "2", r.URL.Query().Get("expiry"))
			fmt.Fprint(w, `{"url":"https://signed"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/files/f1":
			fmt.Fprint(w, `{"id":"f1","object":"file","deleted":true}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	file, err := client.RetrieveFile(ctx, "a/b")
	require.NoError(t, err)
	assert.Equal(t, "x.txt", file.Filename)

	content, err := client.DownloadFile(ctx, "f1")
	require.NoError(t, err)
	data, err := io.ReadAll(content)
	require.NoError(t, err)
	require.NoError(t, content.Close())
	assert.Equal(t, "hello", string(data))

	signed, err := client.GetSignedURL(ctx, "f1", 90*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, "https://signed", signed.URL)

	deleted, err := client.DeleteFile(ctx, "f1")
	require.NoError(t, err)
	assert.True(t, deleted.Deleted)
}

func TestOCRRequest(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/ocr", r.URL.Path)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, map[string]any{"type": "document_url", "document_url": "data:application/pdf;base64,AA"}, body["document"])
		assert.Equal(t, true, body["include_image_base64"])
		fmt.Fprint(w, `{"model":"mistral-ocr-latest","pages":[{"index":0,"markdown":"# Title","images":[],"dimensions":{"dpi":200,"height":10,"width":20}}],"usage_info":{"pages_processed":1}}`)
	})
	include := true
	resp, err := client.OCR(context.Background(), mistral.OCRRequest{
		Model:              "mistral-ocr-latest",
		Document:           &mistral.DocumentURLChunk{DocumentURL: "data:application/pdf;base64,AA"},
		IncludeImageBase64: &include,
	})
	require.NoError(t, err)
	assert.Equal(t, "# Title", resp.Pages[0].Markdown)
	assert.Equal(t, 1, resp.UsageInfo.PagesProcessed)
}

func TestConnectorsAndSkills(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/connectors/bootstrap":
			q := r.URL.Query()
			assert.Equal(t, "true", q.Get("supports_mcp"))
			assert.Equal(t, []string{"web_search"}, q["builtin_connectors"])
			fmt.Fprint(w, `{"connectors":[{"id":"c1","name":"gh","status":{"is_ready":true},"tools":[]}]}`)
		case "/v1/connectors/gh/tools/search/call":
			assert.Equal(t, "work", r.URL.Query().Get("credentials_name"))
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, map[string]any{"q": "go"}, body["arguments"])
			fmt.Fprint(w, `{"content":[{"type":"text","text":"found"}],"metadata":{"mcp_meta":{"is_error":false}}}`)
		case "/v2/skills/s1":
			assert.Equal(t, "3", r.URL.Query().Get("version"))
			fmt.Fprint(w, `{"id":"s1","name":"x","version":3,"definition":{"body":"b","assets":{"run.sh":{"textContent":"echo","isExecutable":true}}}}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	boot, err := client.BootstrapConnectors(ctx, []string{"web_search"})
	require.NoError(t, err)
	require.Len(t, boot.Connectors, 1)

	result, err := client.CallConnectorTool(ctx, "gh", "search", map[string]any{"q": "go"}, "work")
	require.NoError(t, err)
	assert.Equal(t, "found", result.Text())
	assert.False(t, result.IsError())

	version := 3
	skill, err := client.GetSkill(ctx, "s1", &version)
	require.NoError(t, err)
	assert.True(t, skill.Definition.Assets["run.sh"].IsExecutable)

	_, err = client.GetConnector(ctx, "missing", false)
	var notFound *mistral.NotFoundError
	assert.ErrorAs(t, err, &notFound)
}
