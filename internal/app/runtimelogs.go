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

	"github.com/tguidoux/mistralai-agents-go/internal/vibehttp"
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
var terminalEscape = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|[\\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\\\)?|[ -/]*[0-~])?" +
	"|" + "\\x{009b}" + "[0-?]*[ -/]*[@-~]|[" + "\\x{009d}\\x{0090}\\x{0098}\\x{009e}\\x{009f}" + "][^\x07\x1b" + "\\x{009c}" + "]*(?:\x07|\x1b\\\\|" + "\\x{009c}" + ")?")

// The remaining C0/C1 controls (carriage return, backspace, ...) could overwrite what was already printed.
var controlCharacters = regexp.MustCompile("[\x00-\x08\x0a-\x1f\x7f-" + "\\x{009f}" + "]")

// The same, keeping line feeds: multi-line text such as an agent's reply.
var controlCharactersButNewline = regexp.MustCompile("[\x00-\x08\x0b-\x1f\x7f-" + "\\x{009f}" + "]")

// TerminalSafe drops every escape sequence and control character from text read off the network.
func TerminalSafe(text string) string {
	return controlCharacters.ReplaceAllString(terminalEscape.ReplaceAllString(text, ""), "")
}

// TerminalSafeKeepNewlines is TerminalSafe keeping line feeds.
func TerminalSafeKeepNewlines(text string) string {
	return controlCharactersButNewline.ReplaceAllString(terminalEscape.ReplaceAllString(text, ""), "")
}

// readBody is the text of an answer, made terminal-safe.
func readBody(resp *vibehttp.Response) string {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return TerminalSafe(string(body))
}
