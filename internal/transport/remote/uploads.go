package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
)

// Uploads for deployment-backed sessions (Python remote_file_upload.py). The API reserves an upload, then
// receives the bytes in a streamed content PUT and returns the confirmed upload://agents/<id> resource link.
// An upload belongs to the caller until a message attaches it to a Session; an unattached draft expires in
// 24 hours.

// maxUploadBytes is the largest file a remote upload takes (Python MAX_UPLOAD_BYTES).
const maxUploadBytes = 100 * 1024 * 1024

const (
	uploadContentAttempts  = 3
	uploadRetryInitial     = 250 * time.Millisecond
	uploadMethod           = "upload_file"
	uploadTooLargeMessage  = "File byte limit exceeded: a remote upload takes files of at most 100 MiB"
	uploadNameRequired     = "A filename is required for byte and stream uploads"
	uploadEncryptedRefusal = "Encrypted sessions take no file uploads: the file would be stored in clear. " +
		"Embed its content in the message, which is encrypted"
	uploadUnsupportedReason = "the control plane predates file uploads; upgrade it"
)

// textUploadMimeTypes are the text types an upload takes that do not start with "text/".
var textUploadMimeTypes = map[string]bool{
	"message/rfc822": true, "application/csv": true, "application/x-perl": true, "application/toml": true,
	"application/x-ruby": true, "application/xml": true, "image/svg+xml": true, "application/javascript": true,
	"application/x-httpd-php": true, "application/dart": true, "application/vnd.dart": true, "application/sql": true,
	"application/x-sql": true, "application/yaml": true, "application/json": true, "application/jsonlines": true,
	"application/x-tex": true, "application/typescript": true, "application/x-sh": true,
}

// binaryUploadMimeTypes are the binary types an upload takes.
var binaryUploadMimeTypes = map[string]bool{
	"image/png": true, "image/gif": true, "image/jpeg": true, "image/jpg": true, "image/webp": true,
	"image/heic": true, "image/heif": true, "application/pdf": true,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   true,
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": true,
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         true, "application/vnd.ms-outlook": true,
	"audio/mpeg": true, "audio/mp3": true, "audio/wav": true, "audio/wave": true, "audio/x-wav": true,
	"audio/mp4": true, "audio/x-m4a": true, "audio/mp4a-latm": true, "audio/ogg": true, "audio/flac": true,
	"audio/x-flac": true,
}

// codeExtensionMimeTypes are the code extensions whose type Python's mimetypes does not know.
var codeExtensionMimeTypes = map[string]string{".ts": "application/typescript", ".mts": "application/typescript",
	".cts": "application/typescript", ".rs": "text/x-rust", ".bat": "text/x-msdos-batch"}

// UploadFile uploads one file as the deployment's caller and returns its upload://agents/<id> link (Python
// upload_file). source is a path, a []byte or an io.Reader; bytes and readers need UploadOptions.Name. It
// refuses a file over 100 MiB, and a deployment with the key of encrypted Sessions.
func (t *Transport) UploadFile(ctx context.Context, source any, options agents.UploadOptions) (agents.ResourceLinkContentBlock, error) {
	if t.deployment.ContentKey != nil {
		return agents.ResourceLinkContentBlock{}, agents.NewSdkError(uploadEncryptedRefusal)
	}
	name := options.Name
	var data []byte
	switch src := source.(type) {
	case string:
		if name == "" {
			name = filepath.Base(src)
		}
		file, err := os.Open(src)
		if err != nil {
			return agents.ResourceLinkContentBlock{}, agents.NewSdkError("the file cannot be read: " + err.Error())
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
		if err != nil {
			return agents.ResourceLinkContentBlock{}, agents.NewSdkError("the file cannot be read: " + err.Error())
		}
	case []byte:
		data = src
	case io.Reader:
		var err error
		data, err = io.ReadAll(io.LimitReader(src, maxUploadBytes+1))
		if err != nil {
			return agents.ResourceLinkContentBlock{}, agents.NewSdkError("the file cannot be read: " + err.Error())
		}
	default:
		return agents.ResourceLinkContentBlock{}, agents.NewSdkError(fmt.Sprintf(
			"upload_file takes a path, bytes or a reader, not %T", source))
	}
	if name == "" {
		return agents.ResourceLinkContentBlock{}, agents.NewSdkError(uploadNameRequired)
	}
	if len(data) > maxUploadBytes {
		return agents.ResourceLinkContentBlock{}, agents.NewSdkError(uploadTooLargeMessage)
	}
	filename := sanitizeUploadFilename(name)
	mediaType := normalizeUploadMimeType(options.MediaType)
	if mediaType == "" {
		mediaType = inferUploadMimeType(filename, data)
	}
	reservation, err := t.reserveUpload(ctx, filename, mediaType, int64(len(data)))
	if err != nil {
		return agents.ResourceLinkContentBlock{}, err
	}
	confirmed, err := t.sendUploadContent(ctx, reservation.UploadID, data, mediaType)
	if err != nil {
		return agents.ResourceLinkContentBlock{}, err
	}
	switch confirmed.ScanStatus {
	case sessionsclient.ScanFlagged:
		return agents.ResourceLinkContentBlock{}, &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
			"Upload %s was refused by the content scan (flagged); a message cannot send it", confirmed.UploadID)},
			Code: "upload_blocked", UploadID: confirmed.UploadID}
	case sessionsclient.ScanError:
		return agents.ResourceLinkContentBlock{}, &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
			"Upload %s was refused by the content scan (error); a message cannot send it", confirmed.UploadID)},
			Code: "upload_scan_failed", UploadID: confirmed.UploadID}
	}
	var link agents.ResourceLinkContentBlock
	if err := json.Unmarshal(confirmed.ResourceLink, &link); err != nil {
		return agents.ResourceLinkContentBlock{}, agents.NewSdkError("the Agents API returned no resource link for the upload")
	}
	return link, nil
}

// reserveUpload reserves an upload under one idempotency key, which each retry of the reservation reuses.
func (t *Transport) reserveUpload(ctx context.Context, name, mediaType string, size int64) (*sessionsclient.RequestUploadResponse, error) {
	reservation, err := t.sessions.RequestUpload(ctx, sessionsclient.RequestUploadRequest{Name: name,
		MimeType: mediaType, SizeBytes: size, IDempotencyKey: newHexID()})
	if err != nil {
		if refusal := uploadRefusal(err, "", mediaType); refusal != nil {
			return nil, refusal
		}
		if uploadCode(err) == "idempotency_conflict" {
			return nil, &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
				"The Agents API refused the upload reservation (%s); upload the file again",
				uploadMessage(err, "idempotency_conflict"))}, Code: "idempotency_conflict"}
		}
		return nil, publicError(err)
	}
	return reservation, nil
}

// sendUploadContent streams the bytes to the Agents API, replaying them on a retryable failure.
func (t *Transport) sendUploadContent(ctx context.Context, uploadID string, data []byte, mediaType string) (*sessionsclient.UploadContentResponse, error) {
	for attempt := 0; attempt < uploadContentAttempts; attempt++ {
		confirmed, err := t.sessions.UploadContent(ctx, uploadID, bytes.NewReader(data), mediaType, int64(len(data)))
		if err == nil {
			return confirmed, nil
		}
		status, _ := statusAndDetail(err)
		if !uploadRetryableStatuses[status] {
			if refusal := uploadRefusal(err, uploadID, mediaType); refusal != nil {
				return nil, refusal
			}
			return nil, publicError(err)
		}
		if attempt == uploadContentAttempts-1 {
			return nil, &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
				"The Agents API did not confirm upload %s after %d attempts: HTTP %d; retry the upload later",
				uploadID, uploadContentAttempts, status)}, Code: uploadCode(err), UploadID: uploadID}
		}
		// A doubling delay without jitter, as Python remote_file_upload._retry_delay.
		if err := retry.Sleep(ctx, uploadRetryInitial<<uint(attempt)); err != nil {
			return nil, err
		}
	}
	return nil, agents.NewAgentsError("unreachable")
}

var uploadRetryableStatuses = map[int]bool{http.StatusRequestTimeout: true, http.StatusTooManyRequests: true,
	500: true, http.StatusBadGateway: true, http.StatusServiceUnavailable: true, http.StatusGatewayTimeout: true}

// uploadRefusal is the typed error for an upload the control plane refused, or nil to keep the HTTP error.
func uploadRefusal(err error, uploadID, mediaType string) error {
	status, _ := statusAndDetail(err)
	code := uploadCode(err)
	if status == http.StatusForbidden && code == "file_upload_disabled" {
		return agents.NewUnsupportedSessionProcedureError(uploadMethod, "vibe_agents",
			"file uploads are not enabled for this workspace")
	}
	if status == http.StatusForbidden && code == "upload_caller_unsupported" {
		return agents.NewUnsupportedSessionProcedureError(uploadMethod, "vibe_agents",
			uploadMessage(err, "file uploads require a user API key"))
	}
	if status == http.StatusConflict && code == "upload_not_received" {
		return &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
			"Upload %s has no complete content (%s); upload the file again", uploadID,
			uploadMessage(err, "upload_not_received"))}, Code: "upload_not_received", UploadID: uploadID}
	}
	if status == http.StatusNotFound && code == "upload_not_found" {
		return &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
			"The control plane no longer knows upload %s: an upload no message sent expires 24 hours after it "+
				"starts. Upload the file again", uploadID)}, Code: "upload_not_found", UploadID: uploadID}
	}
	if routeMissing(err) {
		return agents.NewUnsupportedSessionProcedureError(uploadMethod, "vibe_agents", uploadUnsupportedReason)
	}
	if status == http.StatusServiceUnavailable && code == "upload_storage_unavailable" {
		return &agents.FileUploadError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
			"Mistral file storage is unavailable (%s); upload the file again later",
			uploadMessage(err, "upload_storage_unavailable"))}, Code: "upload_storage_unavailable", UploadID: uploadID}
	}
	if status == http.StatusRequestEntityTooLarge {
		return agents.NewSdkError(fmt.Sprintf("%s (%s)", uploadTooLargeMessage, uploadMessage(err, "upload_too_large")))
	}
	if status == http.StatusUnprocessableEntity && code == "unsupported_media_type" {
		return agents.NewSdkError(fmt.Sprintf("Remote uploads do not take files of type %s; pass another media_type= "+
			"or convert the file (%s)", pyfmt.Repr(mediaType), uploadMessage(err, "unsupported_media_type")))
	}
	if status == http.StatusUnprocessableEntity && code == "upload_content_invalid" {
		return agents.NewSdkError(fmt.Sprintf("Upload %s content does not match its type %s; pass the right "+
			"media_type= or convert the file (%s)", uploadID, pyfmt.Repr(mediaType), uploadMessage(err, "upload_content_invalid")))
	}
	return nil
}

func uploadCode(err error) string {
	_, detail := statusAndDetail(err)
	if object, ok := detail.(map[string]any); ok {
		if code, ok := object["code"].(string); ok {
			return code
		}
	}
	return ""
}

func uploadMessage(err error, fallback string) string {
	_, detail := statusAndDetail(err)
	if object, ok := detail.(map[string]any); ok {
		if message, ok := object["message"].(string); ok && message != "" {
			return message
		}
	}
	return fallback
}

// normalizeUploadMimeType is the declared type as the Agents API takes it.
func normalizeUploadMimeType(mediaType string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(mediaType, ";")[0]))
}

// inferUploadMimeType guesses a file's type from its name, then from a sample of its bytes.
func inferUploadMimeType(filename string, sample []byte) string {
	if mediaType := guessUploadMimeType(filename); mediaType != "" {
		return mediaType
	}
	return sniffUploadMimeType(sample)
}

func guessUploadMimeType(filename string) string {
	extension := strings.ToLower(filepath.Ext(filename))
	if mediaType, ok := codeExtensionMimeTypes[extension]; ok {
		return mediaType
	}
	if mediaType := normalizeUploadMimeType(mimeTypeByExtension(extension)); mediaType != "" {
		return mediaType
	}
	return ""
}

// mimeTypeByExtension is Python's mimetypes for the extensions an upload commonly meets.
func mimeTypeByExtension(extension string) string {
	switch extension {
	case ".txt", ".text", ".log":
		return "text/plain"
	case ".md", ".markdown":
		return "text/markdown"
	case ".html", ".htm":
		return "text/html"
	case ".csv":
		return "application/csv"
	case ".json":
		return "application/json"
	case ".jsonl":
		return "application/jsonlines"
	case ".xml":
		return "application/xml"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".ts", ".mts", ".cts":
		return "application/typescript"
	case ".js", ".mjs":
		return "application/javascript"
	case ".py":
		return "text/x-python"
	case ".sh":
		return "application/x-sh"
	case ".sql":
		return "application/sql"
	case ".toml":
		return "application/toml"
	case ".rs":
		return "text/x-rust"
	}
	return ""
}

func sniffUploadMimeType(sample []byte) string {
	if bytes.IndexByte(sample, 0) >= 0 {
		return "application/octet-stream"
	}
	if !utf8.Valid(sample) {
		return "application/octet-stream"
	}
	return "text/plain"
}

// sanitizeUploadFilename keeps a file name's base name without the characters the Harness refuses.
func sanitizeUploadFilename(name string) string {
	base := name
	if index := strings.LastIndexAny(base, "\\/"); index >= 0 {
		base = base[index+1:]
	}
	var cleaned strings.Builder
	for _, r := range base {
		if r < 0x20 || r == 0x7f {
			continue
		}
		cleaned.WriteRune(r)
	}
	out := strings.TrimRight(strings.TrimLeft(cleaned.String(), " "), ". ")
	if out == "" {
		return "file"
	}
	return out
}
