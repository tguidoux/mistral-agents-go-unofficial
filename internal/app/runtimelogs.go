package app

// Runtime logs of a deployment: the wire models, one page read, and making their text safe to print (Python
// runtime_logs.py). `agents logs` and a failed `agents deploy` both read a managed worker's output through it.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// MaxLogPage is the largest page the logs route serves.
const MaxLogPage = 100

// LogEntry is one line of a deployment's runtime logs.
type LogEntry struct {
	Body          string            `json:"body"`
	Timestamp     *time.Time        `json:"timestamp,omitempty"`
	LogAttributes map[string]string `json:"log_attributes,omitempty"`
}

// Stream is the platform's label of the stream the line was printed on, or "".
func (e LogEntry) Stream() string { return e.LogAttributes["stream"] }

// LogsPage is one page of a deployment's runtime logs.
type LogsPage struct {
	Results []LogEntry `json:"results"`
	// NextCursor is the cursor for the next page, in the order the first page was read; nil at the end.
	NextCursor *string `json:"next_cursor"`
}

// LogsClient reads a deployment's runtime logs on the Workflows API.
type LogsClient struct {
	http *vibehttp.Client
}

// NewLogsClient returns a client of the deployments API at deploymentsURL.
func NewLogsClient(deploymentsURL, apiKey string, httpClient *http.Client, timeoutSeconds float64) (*LogsClient, error) {
	client, err := vibehttp.New(vibehttp.Options{BaseURL: deploymentsURL, APIKey: apiKey, HTTPClient: httpClient,
		TimeoutSeconds: timeoutSeconds})
	if err != nil {
		return nil, err
	}
	return &LogsClient{http: client}, nil
}

// Close releases the client's connections.
func (c *LogsClient) Close() { c.http.Close() }

// ReadLogPage reads one page of a deployment's runtime logs. after starts a read at that time; cursor goes on
// with a read, so after is not sent with it. retries at 0 sends the request once.
func (c *LogsClient) ReadLogPage(ctx context.Context, deploymentName string, order string, limit int, after *time.Time,
	cursor string, retries int) (*LogsPage, error) {
	params := url.Values{"log_type": {"runtime"}, "order": {order}, "limit": {fmt.Sprint(limit)}}
	if cursor != "" {
		params.Set("cursor", cursor)
	} else if after != nil {
		params.Set("after", after.Format(time.RFC3339Nano))
	}
	resp, err := c.http.MakeRequest(ctx, http.MethodGet, "/"+url.PathEscape(deploymentName)+"/logs?"+params.Encode(),
		vibehttp.WithRetries(retries))
	if err != nil {
		return nil, err
	}
	if err := vibehttp.RaiseForStatus("Workflows API", resp); err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var page LogsPage
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return nil, fmt.Errorf("Workflows API: invalid answer: %w", err)
	}
	return &page, nil
}

// LogsCommand is the equivalent request, for a user to run when the CLI could not.
func LogsCommand(deploymentsURL, deploymentName string) string {
	target := strings.TrimRight(deploymentsURL, "/") + "/" + url.PathEscape(deploymentName) +
		"/logs?log_type=runtime&order=asc&limit=" + fmt.Sprint(MaxLogPage)
	return fmt.Sprintf("curl -s %s -H \"Authorization: Bearer $MISTRAL_API_KEY\"", shlexQuote(TerminalSafe(target)))
}

// shlexQuote quotes s for a POSIX shell, as Python's shlex.quote does.
func shlexQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./-_~", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// The escape sequences no terminal should receive: colors, OSC (OSC 52 writes the clipboard), DCS/PM/APC strings
// and cursor movement. Strings run to BEL or ST.
var terminalEscape = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|[\\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\\\)?|[ -/]*[0-~])?")

// The remaining C0 controls (carriage return, backspace, ...) could overwrite what was already printed.
var controlCharacters = regexp.MustCompile("[\x00-\x08\x0a-\x1f\x7f]")

// The same, keeping line feeds: multi-line text such as an agent's reply.
var controlCharactersButNewline = regexp.MustCompile("[\x00-\x08\x0b-\x1f\x7f]")

// TerminalSafe drops every escape sequence and control character from text read off the network.
func TerminalSafe(text string) string {
	return dropC1(controlCharacters.ReplaceAllString(terminalEscape.ReplaceAllString(text, ""), ""))
}

// TerminalSafeKeepNewlines is TerminalSafe keeping line feeds.
func TerminalSafeKeepNewlines(text string) string {
	return dropC1(controlCharactersButNewline.ReplaceAllString(terminalEscape.ReplaceAllString(text, ""), ""))
}

// dropC1 removes the 8-bit control sequences and the C1 control characters (0x80-0x9F), which reach a terminal
// as raw bytes of an invalid UTF-8 string: a CSI (0x9B) with its parameters, an OSC (0x9D), a DCS (0x90), an
// SOS (0x98), a PM (0x9E) or an APC (0x9F) with its string. A byte of that range is only kept as the
// continuation byte of a valid multibyte sequence.
func dropC1(text string) string {
	var out []byte
	for i := 0; i < len(text); {
		b := text[i]
		if b < 0x80 {
			out = append(out, b)
			i++
			continue
		}
		width := utf8ByteWidth(b)
		if width > 1 && i+width <= len(text) && validSequence(text[i:i+width]) {
			out = append(out, text[i:i+width]...)
			i += width
			continue
		}
		switch b {
		case 0x9b:
			// An 8-bit CSI: parameters, then a final byte.
			i++
			for i < len(text) && text[i] >= 0x20 && text[i] <= 0x3f {
				i++
			}
			if i < len(text) && text[i] >= 0x40 && text[i] <= 0x7e {
				i++
			}
		case 0x90, 0x9d, 0x98, 0x9e, 0x9f:
			// An 8-bit string: it runs to BEL, ST (0x9C) or ESC.
			i++
			for i < len(text) && text[i] != 0x07 && text[i] != 0x1b && text[i] != 0x9c {
				i++
			}
			if i < len(text) {
				i++
			}
		default:
			i++
		}
	}
	return string(out)
}

// utf8ByteWidth is the length of the UTF-8 sequence a byte starts, or 1 for an invalid one.
func utf8ByteWidth(b byte) int {
	switch {
	case b&0xE0 == 0xC0:
		return 2
	case b&0xF0 == 0xE0:
		return 3
	case b&0xF8 == 0xF0:
		return 4
	}
	return 1
}

// validSequence reports whether the bytes are a well-formed UTF-8 sequence.
func validSequence(bytes string) bool {
	for i := 1; i < len(bytes); i++ {
		if bytes[i]&0xC0 != 0x80 {
			return false
		}
	}
	return true
}

// readBody is the text of an answer, made terminal-safe.
func readBody(resp *vibehttp.Response) string {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return TerminalSafe(string(body))
}
