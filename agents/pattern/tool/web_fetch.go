// Package tool mirrors mistralai.agents.pattern.tool: web_fetch and web_search.
package tool

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// WebFetchEgressProxyEnv names the egress proxy every web_fetch request goes through.
const WebFetchEgressProxyEnv = "AGENTS_SDK_WEB_FETCH_EGRESS_PROXY_URL"

// The limits of web_fetch.
const (
	maxContentBytes  = 120_000
	maxHTMLBytes     = 1_000_000
	maxRedirects     = 3
	defaultTimeout   = 30
	maxTimeoutSecond = 120
	sniffBytes       = 1024
)

const truncatedSuffix = "\n\n[Content truncated due to size limit]"

var htmlMediaTypes = []string{"text/html", "application/xhtml+xml"}

// webFetchHeaders are the headers of the Vibe web_fetch builtin: many sites refuse a library's default user agent.
var webFetchHeaders = http.Header{
	"User-Agent": {"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) " +
		"Chrome/120.0.0.0 Safari/537.36"},
	"Accept":          {"text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8"},
	"Accept-Language": {"en-US,en;q=0.9"},
	"Accept-Encoding": {"gzip, deflate"},
}

var binaryMediaFamilies = []string{"image/", "audio/", "video/", "font/"}

var textImageTypes = []string{"image/svg+xml"}

var binaryMediaTypes = []string{
	"application/pdf", "application/zip", "application/gzip", "application/x-gzip", "application/x-tar",
	"application/x-bzip2", "application/x-xz", "application/zstd", "application/x-7z-compressed",
	"application/x-rar-compressed", "application/vnd.rar", "application/msword", "application/wasm",
}

var binaryMediaPrefixes = []string{
	"application/vnd.ms-", "application/vnd.openxmlformats-", "application/vnd.oasis.opendocument.",
}

var binarySignatures = [][]byte{
	[]byte("%PDF-"), []byte("\x89PNG"), []byte("GIF8"), []byte("\xff\xd8\xff"), []byte("PK\x03\x04"), []byte("\x1f\x8b"),
}

var goneStatuses = map[int]bool{404: true, 410: true}

var compressedEncodingSet = map[string]bool{"gzip": true, "x-gzip": true, "deflate": true}

// WebFetchArgs are the arguments the model gives web_fetch (Python WebFetchArgs).
type WebFetchArgs struct {
	URL string `json:"url" jsonschema:"description=URL to fetch (http/https)."`
	// Timeout is in seconds: 30 by default, at most 120. Nil, or absent, is the default.
	Timeout *int `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds (max 120).,default=30"`
}

// WebFetchResult is what web_fetch returns (Python WebFetchResult).
type WebFetchResult struct {
	URL          string `json:"url"`
	Content      string `json:"content"`
	ContentType  string `json:"content_type"`
	WasTruncated bool   `json:"was_truncated"`
}

// normalizeWebFetchURL is WebFetchArgs' url validator.
func normalizeWebFetchURL(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", errors.New("URL cannot be empty")
	}
	raw := trimmed
	if strings.HasPrefix(trimmed, "//") {
		raw = strings.TrimLeft(trimmed, "/")
	}
	scheme := ""
	if parsed, err := url.Parse(raw); err == nil {
		scheme = parsed.Scheme
	}
	if scheme != "" && scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("Invalid URL scheme: %s. Must be http or https.", scheme)
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw, nil
	}
	return "https://" + raw, nil
}

// checkedWebFetchTimeout is WebFetchArgs' timeout validator.
func checkedWebFetchTimeout(timeout int) error {
	if timeout <= 0 {
		return errors.New("Timeout must be a positive number")
	}
	if timeout > maxTimeoutSecond {
		return fmt.Errorf("Timeout cannot exceed %d seconds", maxTimeoutSecond)
	}
	return nil
}

// WebFetch is the web_fetch tool: it fetches a web page through an egress proxy and returns it as markdown.
//
// Give it to the agent in tools=:
//
//	webFetch, err := patternTool.WebFetch()
//	agent, err := agents.New(model, agents.WithTools(webFetch))
//
// The model chooses the URL, and a page can redirect anywhere, so every request, redirects included, goes through
// the proxy named by AGENTS_SDK_WEB_FETCH_EGRESS_PROXY_URL, which must refuse private, loopback and link-local
// addresses. Without the variable, the tool fetches nothing. It reads text only (HTML, JSON, XML, plain text): a
// PDF, an image or other binary content returns a ToolError. An HTML page is read up to 1,000,000 bytes and other
// content up to 120,000 bytes. Content over 120,000 bytes, counted after an HTML page becomes markdown, is cut
// there and ends with a truncation note, and WasTruncated is then true, as it is when a page was cut at its read
// limit.
func WebFetch() (*agents.FuncTool, error) {
	return agents.NewTool("web_fetch", runWebFetch, agents.ToolDescription(
		"Fetch content from a URL. Converts HTML to markdown for readability. "+
			"Reads text only (HTML, JSON, XML, plain text), not PDFs, images or other binary files."),
		agents.ToolHints(agents.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: true}))
}

func runWebFetch(ctx context.Context, in WebFetchArgs) (WebFetchResult, error) {
	target, err := normalizeWebFetchURL(in.URL)
	if err != nil {
		return WebFetchResult{}, agents.NewToolError("ValidationError: " + err.Error())
	}
	timeout := defaultTimeout
	if in.Timeout != nil {
		timeout = *in.Timeout
	}
	if err := checkedWebFetchTimeout(timeout); err != nil {
		return WebFetchResult{}, agents.NewToolError("ValidationError: " + err.Error())
	}
	proxy := os.Getenv(WebFetchEgressProxyEnv)
	if strings.TrimSpace(proxy) == "" {
		return WebFetchResult{}, agents.NewToolError(fmt.Sprintf(
			"Web fetch is not configured: %s is not set. Tell the user it is unavailable.", WebFetchEgressProxyEnv))
	}
	proxyURL, err := url.Parse(proxy)
	if err != nil || !strings.HasPrefix(proxyURL.Scheme, "http") {
		return WebFetchResult{}, agents.NewToolError(fmt.Sprintf("Web fetch is not configured: %s is not a valid proxy "+
			"URL (%v). Tell the user it is unavailable.", WebFetchEgressProxyEnv, err))
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   time.Duration(timeout) * time.Second,
	}
	fetched, err := fetchThroughProxy(ctx, client, target, timeout)
	if err != nil {
		return WebFetchResult{}, err
	}
	body, charset, isHTML, cutAtReadLimit := fetched.body, fetched.charset, fetched.isHTML, fetched.cut
	if looksBinary(body[:min(len(body), sniffBytes)], charset) {
		return WebFetchResult{}, agents.NewToolError(fmt.Sprintf("Could not fetch %s: its content is binary, not text, "+
			"and this tool reads only text, such as HTML, JSON or XML. Try another URL.", target))
	}
	content := decodeBody(body, charset)
	if isHTML {
		content = htmlToMarkdown(content)
	}
	encoded := []byte(content)
	wasTruncated := cutAtReadLimit || len(encoded) > maxContentBytes
	if wasTruncated {
		content = string(encoded[:maxContentBytes])
		// Cut at a rune boundary, as Python's decode(errors="ignore") drops the partial one.
		content = strings.ToValidUTF8(content, "") + truncatedSuffix
	}
	return WebFetchResult{URL: target, Content: content, ContentType: fetched.contentType,
		WasTruncated: wasTruncated}, nil
}

// fetchedPage is what fetchThroughProxy read.
type fetchedPage struct {
	body        []byte
	contentType string
	charset     string
	isHTML      bool
	// cut reports whether the body was cut at its read limit.
	cut bool
}

// fetchThroughProxy runs the request and reads at most the read limit of decompressed bytes.
func fetchThroughProxy(ctx context.Context, client *http.Client, target string, timeout int) (fetchedPage, error) {
	failure := func(format string, args ...any) error {
		return agents.NewToolError(fmt.Sprintf(format, args...))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fetchedPage{}, failure("Could not fetch %s: %v", target, err)
	}
	for key, values := range webFetchHeaders {
		for _, value := range values {
			request.Header.Add(key, value)
		}
	}
	client.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errTooManyRedirects
		}
		return nil
	}
	response, err := client.Do(request)
	if err != nil {
		return fetchedPage{}, fetchFailure(err, target, timeout)
	}
	defer response.Body.Close()
	switch {
	case goneStatuses[response.StatusCode]:
		return fetchedPage{}, failure("Could not fetch %s: the page does not exist (HTTP %d). Try another URL.", target,
			response.StatusCode)
	case response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
		return fetchedPage{}, failure("Could not fetch %s: the site is busy (HTTP %d). Try again later.", target,
			response.StatusCode)
	case response.StatusCode >= 400:
		return fetchedPage{}, failure("Could not fetch %s: the request was refused (HTTP %d).", target,
			response.StatusCode)
	}
	contentType := response.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "text/plain"
	}
	mediaType, params, _ := mime.ParseMediaType(contentType)
	mediaType = strings.ToLower(mediaType)
	if isBinaryMediaType(mediaType) {
		return fetchedPage{}, failure("Could not fetch %s: its content type %s is not supported. "+
			"This tool reads only text, such as HTML, JSON or XML. For a PDF or another document, "+
			"look for an HTML version of it, or use another tool that reads that format.", target, pyRepr(mediaType))
	}
	charset := "utf-8"
	if params != nil && params["charset"] != "" {
		charset = params["charset"]
	}
	isHTML := slices.Contains(htmlMediaTypes, mediaType)
	readLimit := maxContentBytes
	if isHTML {
		readLimit = maxHTMLBytes
	}
	encoding := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding")))
	if encoding != "" && encoding != "identity" && !compressedEncodingSet[encoding] {
		return fetchedPage{}, failure("Could not fetch %s: the site sent the content encoding %s, "+
			"which this tool does not read.", target, pyRepr(encoding))
	}
	body, cut, readErr := readBounded(response.Body, encoding, readLimit)
	if readErr != nil {
		if errors.Is(readErr, errCompressedTruncated) {
			return fetchedPage{}, failure("Could not fetch %s: its compressed content ends before its end. "+
				"Try again later.", target)
		}
		return fetchedPage{}, failure("Could not fetch %s: its compressed content is not valid (%v).", target, readErr)
	}
	return fetchedPage{body: body, contentType: contentType, charset: charset, isHTML: isHTML, cut: cut}, nil
}

var (
	errTooManyRedirects    = errors.New("too many redirects")
	errCompressedTruncated = errors.New("compressed content ends before its end")
)

// fetchFailure maps a transport error to the message the model reads.
func fetchFailure(err error, target string, timeout int) error {
	if errors.Is(err, errTooManyRedirects) {
		return agents.NewToolError(fmt.Sprintf("Could not fetch %s: more than %d redirects.", target, maxRedirects))
	}
	var timeoutErr interface{ Timeout() bool }
	if errors.As(err, &timeoutErr) && timeoutErr.Timeout() {
		return agents.NewToolError(fmt.Sprintf("Could not fetch %s: it timed out after %d seconds.", target, timeout))
	}
	return agents.NewToolError(fmt.Sprintf("Could not fetch %s: %v", target, unwrapURLError(err)))
}

func unwrapURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// readBounded reads at most limit+1 decompressed bytes, and reports whether the body was cut at the limit. A
// compressed stream that ends before its trailer fails with errCompressedTruncated.
func readBounded(body io.Reader, encoding string, limit int) ([]byte, bool, error) {
	if !compressedEncodingSet[encoding] {
		buffered, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
		return buffered, len(buffered) > limit, err
	}
	// Decompress here, with a bound: the transport would expand a small compressed page in full first.
	var reader io.ReadCloser
	var err error
	switch encoding {
	case "gzip", "x-gzip":
		reader, err = gzip.NewReader(body)
	default:
		reader, err = zlib.NewReader(body)
	}
	if err != nil {
		return nil, false, err
	}
	defer reader.Close()
	buffered, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return nil, false, errCompressedTruncated
		}
		return nil, false, err
	}
	if len(buffered) > limit {
		return buffered[:limit], true, nil
	}
	// A stream cut before its end leaves the decoder short of its trailer, with no error yet: drain the rest.
	if _, err := io.Copy(io.Discard, reader); err != nil && !errors.Is(err, io.EOF) {
		return nil, false, errCompressedTruncated
	}
	return buffered, false, nil
}

// isBinaryMediaType reports whether mediaType is a binary type web_fetch does not read.
func isBinaryMediaType(mediaType string) bool {
	if slices.Contains(textImageTypes, mediaType) {
		return false
	}
	return slices.Contains(binaryMediaTypes, mediaType) ||
		slices.ContainsFunc(binaryMediaFamilies, func(prefix string) bool { return strings.HasPrefix(mediaType, prefix) }) ||
		slices.ContainsFunc(binaryMediaPrefixes, func(prefix string) bool { return strings.HasPrefix(mediaType, prefix) })
}

// looksBinary reports whether the first bytes of a body are binary.
func looksBinary(head []byte, charset string) bool {
	for _, signature := range binarySignatures {
		if bytes.HasPrefix(head, signature) {
			return true
		}
	}
	if !bytes.ContainsRune(head, 0) {
		return false
	}
	normalized := strings.ReplaceAll(strings.ToLower(charset), "_", "-")
	return !strings.HasPrefix(normalized, "utf-16") && !strings.HasPrefix(normalized, "utf-32")
}

// decodeBody decodes body as charset, ignoring invalid bytes, and falls back to UTF-8 for an unknown charset.
func decodeBody(body []byte, charset string) string {
	switch strings.ToLower(strings.ReplaceAll(charset, "_", "-")) {
	case "utf-16", "utf-16le", "utf-16be":
		return decodeUTF16(body, charset)
	case "utf-32", "utf-32le", "utf-32be":
		return decodeUTF32(body, charset)
	}
	return strings.ToValidUTF8(string(body), "")
}

// decodeUTF16 decodes UTF-16 text, honouring its byte order mark.
func decodeUTF16(body []byte, charset string) string {
	bigEndian := strings.HasSuffix(strings.ToLower(charset), "be")
	if len(body) >= 2 {
		switch {
		case body[0] == 0xFE && body[1] == 0xFF:
			bigEndian, body = true, body[2:]
		case body[0] == 0xFF && body[1] == 0xFE:
			bigEndian, body = false, body[2:]
		}
	}
	units := make([]uint16, 0, len(body)/2)
	for i := 0; i+1 < len(body); i += 2 {
		if bigEndian {
			units = append(units, uint16(body[i])<<8|uint16(body[i+1]))
		} else {
			units = append(units, uint16(body[i+1])<<8|uint16(body[i]))
		}
	}
	return string(utf16.Decode(units))
}

// decodeUTF32 decodes UTF-32 text, honouring its byte order mark.
func decodeUTF32(body []byte, charset string) string {
	bigEndian := strings.HasSuffix(strings.ToLower(charset), "be")
	if len(body) >= 4 {
		switch {
		case body[0] == 0 && body[1] == 0 && body[2] == 0xFE && body[3] == 0xFF:
			bigEndian, body = true, body[4:]
		case body[0] == 0xFF && body[1] == 0xFE && body[2] == 0 && body[3] == 0:
			bigEndian, body = false, body[4:]
		}
	}
	var b strings.Builder
	for i := 0; i+3 < len(body); i += 4 {
		var value rune
		if bigEndian {
			value = rune(body[i])<<24 | rune(body[i+1])<<16 | rune(body[i+2])<<8 | rune(body[i+3])
		} else {
			value = rune(body[i+3])<<24 | rune(body[i+2])<<16 | rune(body[i+1])<<8 | rune(body[i])
		}
		if value >= 0xD800 && value <= 0xDFFF || value > 0x10FFFF {
			continue
		}
		b.WriteRune(value)
	}
	return b.String()
}

// pyRepr is the Python repr of a string, for messages that quote one.
func pyRepr(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
}
