package tool

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// What analyze_image and ocr_document share: reading a file from the Session's sandbox and bounding text (Python
// mistralai.vibe_agents.sdk.resources._sandbox_files). Each failure the model can act on raises a ToolError naming
// the tool, so the model reads it as written.

// The media types the file analysis tools read (Python MediaType).
const (
	MediaTypePDF  = "application/pdf"
	MediaTypeGIF  = "image/gif"
	MediaTypeJPEG = "image/jpeg"
	MediaTypePNG  = "image/png"
	MediaTypeWEBP = "image/webp"
)

// requireWorkspace is the workspace of the sandbox the call reaches; a ToolError when it reaches none.
func requireWorkspace(tc *agents.ToolCallbackContext, tool string) (string, error) {
	sandbox := tc.Sandbox()
	if sandbox == nil || !sandbox.IsExecutable() || sandbox.Workspace() == "" {
		return "", agents.NewToolError(fmt.Sprintf("%s needs the Session's sandbox, which this call cannot reach.", tool))
	}
	return sandbox.Workspace(), nil
}

// normalizeSandboxPath is an absolute sandbox path from a sandbox path or a file:/// URI; a relative path resolves
// from workspace.
func normalizeSandboxPath(rawPath, workspace, tool string) (string, error) {
	parsed, err := urlSplit(rawPath)
	if err != nil {
		// A malformed URI, such as an unclosed IPv6 bracket.
		return "", agents.NewToolError(fmt.Sprintf("%s cannot read the path %s.", tool, pyQuote(rawPath)))
	}
	candidate := rawPath
	switch {
	case parsed == nil:
	case parsed.Scheme == "upload":
		return "", agents.NewToolError(fmt.Sprintf(
			"%s is an uploaded file, not a sandbox path. Call materialize_resource with this URI first, then call %s "+
				"with the path it returns.", pyQuote(rawPath), tool))
	case parsed.Scheme != "":
		if parsed.Scheme != "file" || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", agents.NewToolError(fmt.Sprintf("%s accepts only sandbox paths or local file:/// URIs.", tool))
		}
		candidate = parsed.Path
	}
	if candidate == "" || strings.ContainsRune(candidate, 0) {
		return "", agents.NewToolError(fmt.Sprintf("%s cannot read the path %s.", tool, pyQuote(rawPath)))
	}
	if !path.IsAbs(candidate) {
		candidate = path.Join(workspace, candidate)
	}
	return path.Clean(candidate), nil
}

// urlSplit parses a URI, or returns nil for a plain path and an error for a malformed one.
func urlSplit(value string) (*url.URL, error) {
	if !strings.Contains(value, ":") || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") {
		return nil, nil
	}
	return url.Parse(value)
}

// readBounded is the file at path, of at most maxBytes; tooLarge tells the model what a larger file cannot be.
func readBounded(ctx context.Context, tc *agents.ToolCallbackContext, path string, maxBytes int, tool,
	tooLarge string) ([]byte, error) {
	content, err := tc.Sandbox().ReadFile(ctx, path, maxBytes)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, agents.NewToolError(fmt.Sprintf("No file at %s in the sandbox.", path))
		}
		// Sandboxes refuse a file over maxBytes with a driver-specific error; none says it in a typed way.
		return nil, agents.NewToolError(fmt.Sprintf("Could not read %s from the sandbox (%T). %s", path, err, tooLarge))
	}
	if len(content) > maxBytes {
		return nil, agents.NewToolError(fmt.Sprintf("%s is larger than %d bytes, the most %s reads.", path, maxBytes, tool))
	}
	return content, nil
}

// SniffMediaType is the file's type from its first bytes, as a file's name or extension is not trusted; "" for
// another type.
func SniffMediaType(content []byte) string {
	switch {
	case bytesHasPrefix(content, []byte("\x89PNG\r\n\x1a\n")):
		return MediaTypePNG
	case bytesHasPrefix(content, []byte("\xff\xd8\xff")):
		return MediaTypeJPEG
	case bytesHasPrefix(content, []byte("GIF87a")), bytesHasPrefix(content, []byte("GIF89a")):
		return MediaTypeGIF
	case len(content) >= 12 && bytesHasPrefix(content, []byte("RIFF")) && string(content[8:12]) == "WEBP":
		return MediaTypeWEBP
	case bytesContains(content[:min(len(content), 1024)], "%PDF-"):
		return MediaTypePDF
	}
	return ""
}

func bytesHasPrefix(content, prefix []byte) bool {
	return len(content) >= len(prefix) && string(content[:len(prefix)]) == string(prefix)
}

func bytesContains(content []byte, needle string) bool {
	return strings.Contains(string(content), needle)
}

// truncateUTF8 cuts value to at most maxBytes, dropping the partial rune at the cut.
func truncateUTF8(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	return strings.ToValidUTF8(value[:maxBytes], "")
}

// pyQuote is the Python repr of a string, for messages that quote one.
func pyQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "\\'") + "'" }

// newUUID is a random v4 UUID, as Python uuid4().hex.
func newUUID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

// secondsDuration is a duration of the given seconds, at least a millisecond.
func secondsDuration(seconds float64) time.Duration {
	return time.Duration(max(1, int(seconds*1000))) * time.Millisecond
}
