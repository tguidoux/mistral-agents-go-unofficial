package agents

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Uploads mirror the local session's file embedder (Python harness app_server.session.file_embedding): a local
// session takes a file in a message as an embedded resource, its text or its image bytes inline.

// maxEmbeddedFileBytes is the largest file a local session embeds (FileEmbeddingPolicy.max_file_bytes).
const maxEmbeddedFileBytes = 20 * 1024 * 1024

const embeddedResourceURIPrefix = "vibe-agents://embedded-resources/"

// UploadOptions name the file of an upload and its type.
type UploadOptions struct {
	// Name is the file name; it defaults to the path's base name and is required for bytes and readers.
	Name string
	// MediaType defaults to the name's extension, then the content.
	MediaType string
}

var textMediaType = regexp.MustCompile(`^text/[a-z0-9!#$&^_.+-]+$`)

var inlineMediaTypes = map[string]bool{
	"application/csv": true, "application/dart": true, "application/graphql": true, "application/javascript": true,
	"application/json": true, "application/jsonl": true, "application/jsonlines": true, "application/sql": true,
	"application/typescript": true, "application/vnd.dart": true, "application/x-httpd-php": true,
	"application/x-javascript": true, "application/x-perl": true, "application/x-sh": true, "application/x-sql": true,
	"application/x-yaml": true, "application/xml": true, "application/yaml": true, "image/png": true,
	"image/jpeg": true, "image/webp": true, "image/gif": true,
}

func supportsInlineFile(mediaType string) bool {
	return textMediaType.MatchString(mediaType) || inlineMediaTypes[mediaType]
}

// UploadFile stages a file for a message to this session: a local session embeds it, as an
// EmbeddedResourceContentBlock to put in the message. source is a path, a []byte or an io.Reader. It refuses a
// file over 20 MiB, and a type other than UTF-8 text, JSON, XML and the common images.
func (s *Session) UploadFile(ctx context.Context, source any, options UploadOptions) (EmbeddedResourceContentBlock, error) {
	if err := s.open(ctx); err != nil {
		return EmbeddedResourceContentBlock{}, err
	}
	if s.transport.Backend() != "local" {
		return EmbeddedResourceContentBlock{}, NewUnsupportedSessionProcedureError("upload_file", s.transport.Backend(),
			"only local sessions embed files in this version")
	}
	info, err := s.transport.SessionInfo(ctx, s.id)
	if err != nil {
		return EmbeddedResourceContentBlock{}, err
	}
	if info.Status == SessionTerminated {
		return EmbeddedResourceContentBlock{}, NewSessionTerminatedError("The local Session is closed or failed")
	}
	return EmbedFile(source, options)
}

// EmbedFile reads source (a path, a []byte or an io.Reader) and returns it as an embedded resource block: its text
// for a text type, its bytes in base64 for an image.
func EmbedFile(source any, options UploadOptions) (EmbeddedResourceContentBlock, error) {
	name := options.Name
	var data []byte
	var err error
	switch src := source.(type) {
	case string:
		if name == "" {
			name = filepath.Base(src)
		}
		data, err = readLimited(src)
	case []byte:
		data = src
	case io.Reader:
		data, err = io.ReadAll(io.LimitReader(src, maxEmbeddedFileBytes+1))
	default:
		return EmbeddedResourceContentBlock{}, sdkErrorf("upload_file takes a path, bytes or a reader, not %T", source)
	}
	if err != nil {
		return EmbeddedResourceContentBlock{}, NewSdkError("the file cannot be read: " + err.Error())
	}
	if name == "" {
		return EmbeddedResourceContentBlock{}, NewSdkError("name is required for bytes and readers")
	}
	if len(data) == 0 {
		return EmbeddedResourceContentBlock{}, NewSdkError("the file is empty")
	}
	if len(data) > maxEmbeddedFileBytes {
		return EmbeddedResourceContentBlock{}, NewSdkError("the file is over 20 MiB, the largest a local session embeds")
	}
	name = sanitizeFilename(name)
	declared := strings.ToLower(options.MediaType)
	if declared == "" {
		declared = strings.ToLower(strings.Split(mime.TypeByExtension(filepath.Ext(name)), ";")[0])
	}
	refused := NewSdkError("File embedding supports UTF-8 text, JSON, XML and common images only")
	if declared != "" && !supportsInlineFile(declared) {
		return EmbeddedResourceContentBlock{}, refused
	}
	mediaType := declared
	if mediaType == "" {
		mediaType = sniffMediaType(data)
	}
	if !supportsInlineFile(mediaType) {
		return EmbeddedResourceContentBlock{}, refused
	}
	uri := embeddedResourceURIPrefix + "ef_" + randomHex() + "/" + url.PathEscape(name)
	if strings.HasPrefix(mediaType, "image/") {
		if SniffImageMediaType(data) != mediaType {
			return EmbeddedResourceContentBlock{}, NewSdkError("Image signature does not match its media type")
		}
		blob := base64.StdEncoding.EncodeToString(data)
		return EmbeddedResourceContentBlock{URI: uri, MediaType: &mediaType, Blob: &blob}, nil
	}
	if !utf8.Valid(data) {
		return EmbeddedResourceContentBlock{}, NewSdkError("Embedded text must be UTF-8")
	}
	text := string(data)
	return EmbeddedResourceContentBlock{URI: uri, MediaType: &mediaType, Text: &text}, nil
}

func readLimited(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxEmbeddedFileBytes+1))
}

func sniffMediaType(data []byte) string {
	if image := SniffImageMediaType(data); image != "" {
		return image
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
		return "application/json"
	}
	detected := strings.Split(http.DetectContentType(data), ";")[0]
	if detected == "text/plain" || (utf8.Valid(data) && !bytes.ContainsRune(data, 0)) {
		return "text/plain"
	}
	return detected
}

var unsafeFilename = regexp.MustCompile(`[^A-Za-z0-9._ -]`)

func sanitizeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = unsafeFilename.ReplaceAllString(name, "_")
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

func randomHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
