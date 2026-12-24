package tests

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

func uploadRoutes(f *fakeControlPlane, scan string) {
	f.on("POST /uploads", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"upload_id": "up-1", "expires_at": "2026-12-23T10:00:00Z"})
		return true
	})
	f.on("PUT /uploads/up-1/content", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"upload_id": "up-1", "scan_status": scan, "resource_link": map[string]any{
			"type": "resource_link", "uri": "upload://agents/up-1", "name": "notes.txt", "media_type": "text/plain",
			"size": float64(len(rec.rawBody))}})
		return true
	})
}

func TestUploadFileReservesThenSendsTheBytes(t *testing.T) {
	f := newControlPlane(t)
	uploadRoutes(f, "cleared")
	var reservation, content map[string]any
	var contentHeader http.Header
	f.on("POST /uploads", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		reservation = rec.body
		answer(w, 200, map[string]any{"upload_id": "up-1", "expires_at": "2026-12-23T10:00:00Z"})
		return true
	})
	f.on("PUT /uploads/up-1/content", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		content = rec.body
		contentHeader = rec.header
		answer(w, 200, map[string]any{"upload_id": "up-1", "scan_status": "cleared", "resource_link": map[string]any{
			"type": "resource_link", "uri": "upload://agents/up-1", "name": "notes.txt", "media_type": "text/plain",
			"size": float64(len(rec.rawBody))}})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	link, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	require.NoError(t, err)
	assert.Equal(t, "upload://agents/up-1", link.URI)
	// The reservation names the file, its type and its size, under one idempotency key.
	assert.Equal(t, "notes.txt", reservation["name"])
	assert.Equal(t, "text/plain", reservation["mime_type"])
	assert.Equal(t, float64(5), reservation["size_bytes"])
	assert.NotEmpty(t, reservation["idempotency_key"])
	// The content PUT streams the bytes with the declared type and size.
	assert.Equal(t, "text/plain", contentHeader.Get("Content-Type"))
	assert.Equal(t, "5", contentHeader.Get("Content-Length"))
	assert.Nil(t, content, "the body is the file's bytes, not JSON")
}

func TestUploadFileInfersTheTypeFromTheNameAndTheBytes(t *testing.T) {
	f := newControlPlane(t)
	uploadRoutes(f, "cleared")
	var reservation map[string]any
	f.on("POST /uploads", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		reservation = rec.body
		answer(w, 200, map[string]any{"upload_id": "up-1", "expires_at": "2026-12-23T10:00:00Z"})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	require.NoError(t, err)
	assert.Equal(t, "text/plain", reservation["mime_type"])
	_, err = transport.UploadFile(context.Background(), []byte{0x89, 0x50, 0x4e, 0x47}, agents.UploadOptions{Name: "image.png"})
	require.NoError(t, err)
	assert.Equal(t, "image/png", reservation["mime_type"])
	// An explicit media type overrides both.
	_, err = transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "a.txt", MediaType: "text/markdown"})
	require.NoError(t, err)
	assert.Equal(t, "text/markdown", reservation["mime_type"])
}

func TestUploadFileNeedsANameForBytes(t *testing.T) {
	f := newControlPlane(t)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
}

func TestUploadFileReadsAPath(t *testing.T) {
	f := newControlPlane(t)
	uploadRoutes(f, "cleared")
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	require.NoError(t, os.WriteFile(path, []byte("from disk"), 0o600))
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	link, err := transport.UploadFile(context.Background(), path, agents.UploadOptions{})
	require.NoError(t, err)
	assert.Equal(t, "upload://agents/up-1", link.URI)
}

func TestUploadFileRefusedByTheContentScan(t *testing.T) {
	f := newControlPlane(t)
	uploadRoutes(f, "flagged")
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	var upload *agents.FileUploadError
	require.ErrorAs(t, err, &upload)
	assert.Equal(t, "upload_blocked", upload.Code)
	assert.Equal(t, "up-1", upload.UploadID)
}

func TestUploadFileRetriesTheContentPutAndThenFails(t *testing.T) {
	f := newControlPlane(t)
	f.on("POST /uploads", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"upload_id": "up-1", "expires_at": "2026-12-23T10:00:00Z"})
		return true
	})
	puts := 0
	f.on("PUT /uploads/up-1/content", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		puts++
		answer(w, 503, map[string]any{"detail": "busy"})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	var upload *agents.FileUploadError
	require.ErrorAs(t, err, &upload)
	assert.Equal(t, 3, puts, "three attempts, each replaying the same bytes")
	assert.Equal(t, "up-1", upload.UploadID)
}

func TestUploadFileRefusedByTheWorkspace(t *testing.T) {
	f := newControlPlane(t)
	f.on("POST /uploads", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 403, map[string]any{"detail": map[string]any{"code": "file_upload_disabled", "message": "off"}})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, err, &unsupported)
	assert.Equal(t, "upload_file", unsupported.Method)
}

func TestUploadFileRefusesAnEncryptedDeployment(t *testing.T) {
	f := newControlPlane(t)
	key, _ := remote.NewContentKey(testKey, "")
	d := deployment(t, f)
	d.ContentKey = key
	transport, _ := remote.NewTransport(d)
	defer transport.Close()
	_, err := transport.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
	assert.Contains(t, sdk.Message, "Encrypted sessions take no file uploads")
}
