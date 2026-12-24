package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
)

// A deployed agent's runtime logs, for `agents logs` (Python logs.py). The Workflows API serves a managed
// worker's stdout and stderr by its deployment's name; the agent's name is resolved to the agent, and the agent
// to its deployment, first.

// MaxLogLines is the most lines `agents logs` prints first; they are read a page at a time.
const MaxLogLines = 1000

// followInterval is the time between two polls of a followed deployment's logs.
const followInterval = 2 * time.Second

// LogsError is a failure to read an agent's logs.
type LogsError struct{ Message string }

func (e *LogsError) Error() string { return e.Message }

// LogRetentionError says the agent's logs start before the organization's log retention window.
type LogRetentionError struct{ Message string }

func (e *LogRetentionError) Error() string { return e.Message }

// Level is a log level, with Python's numeric values.
type Level int

// The log levels.
const (
	LevelDebug    Level = 10
	LevelInfo     Level = 20
	LevelWarning  Level = 30
	LevelError    Level = 40
	LevelCritical Level = 50
)

// String is the level's lower-case name.
func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "debug"
	case LevelInfo:
		return "info"
	case LevelWarning:
		return "warning"
	case LevelError:
		return "error"
	case LevelCritical:
		return "critical"
	}
	return ""
}

// LogLine is one log line, with what could be read from its own format. A worker logs in several formats at
// once: JSON records, a console renderer, Rust `tracing` lines, and plain warnings and tracebacks. A line whose
// format is not recognised keeps its whole text as Message and has no level.
type LogLine struct {
	CreatedAt *time.Time
	Stream    *string
	Text      string
	Level     *Level
	Logger    *string
	Message   string
	Fields    map[string]any
	Detail    *string
}

// IsPlatform reports a line the platform logged about the instance, not one the worker printed.
func (l LogLine) IsPlatform() bool { return l.Stream != nil && *l.Stream == "koyeb" }

// IsContinuation reports an indented line, such as a traceback frame: it belongs to the line before it.
func (l LogLine) IsContinuation() bool {
	return l.Level == nil && len(l.Text) > 0 && strings.TrimSpace(l.Text[:1]) != l.Text[:1]
}

// ToRecord is the line as `agents logs --json` prints it, without the raw text.
func (l LogLine) ToRecord() map[string]any {
	record := map[string]any{"stream": l.Stream, "message": l.Message, "fields": l.Fields}
	if l.CreatedAt != nil {
		record["time"] = l.CreatedAt.Format(time.RFC3339)
	}
	if l.Level != nil {
		record["level"] = l.Level.String()
	}
	if l.Logger != nil {
		record["logger"] = *l.Logger
	}
	if l.Detail != nil {
		record["detail"] = *l.Detail
	}
	return record
}

// ParseLevel reads a level name; ok is false for one that is not a level.
func ParseLevel(name string) (Level, bool) {
	switch strings.TrimSpace(strings.ToLower(name)) {
	case "trace", "debug":
		return LevelDebug, true
	case "info":
		return LevelInfo, true
	case "warn", "warning":
		return LevelWarning, true
	case "error", "exception":
		return LevelError, true
	case "critical", "fatal":
		return LevelCritical, true
	}
	return 0, false
}

// Rust `tracing`, as the Temporal core prints it: `2026-10-21T12:00:24.513600Z ERROR target::path: message`.
var tracingLine = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z?\s+(?P<level>TRACE|DEBUG|INFO|WARN|ERROR)\s+(?P<logger>[\w:.-]+):\s?(?P<message>.*)$`)

// A console renderer: `2026-10-19 12:51:57 [warning  ] message key=value`.
var consoleLine = regexp.MustCompile(`^\d{4}-\d\d-\d\d[ T][\d:.]+\s+\[(?P<level>[a-z]+)\s*\]\s+(?P<message>.*)$`)

// What Python prints itself: `path.py:5: SomeWarning: text`, `ValueError: text`, a traceback's first line.
var pythonProblem = regexp.MustCompile(`^(?:\S+:\d+: )?(?P<kind>[A-Z]\w*(?:Warning|Error|Exception)): `)

const tracebackStart = "Traceback (most recent call last)"

// detailKeys are a JSON record's multi-line detail, printed under its line rather than squeezed into it.
var detailKeys = []string{"exception", "exc_info", "stack", "stack_info", "traceback"}

// jsonMetaKeys are the keys a JSON record spends on where it came from, or that the line already shows.
var jsonMetaKeys = map[string]bool{
	"event": true, "message": true, "msg": true, "level": true, "levelname": true, "logger": true,
	"logger_name": true, "name": true, "timestamp": true, "time": true, "lineno": true, "pathname": true,
	"filename": true, "func_name": true, "funcName": true, "module": true, "process": true, "thread": true,
	"thread_name": true,
}

// LogSource is where an agent's logs are read from.
type LogSource struct {
	AgentName      string
	DeploymentName string
	APIKey         string
	DeploymentsURL string
}

// ResolveLogSource finds the managed deployment behind the named agent, with the environment's settings.
func ResolveLogSource(ctx context.Context, env Env, agentName string) (*LogSource, error) {
	settings, err := LoadDeploySettings(env)
	if err != nil {
		return nil, &LogsError{Message: err.Error()}
	}
	return ResolveLogSourceOn(ctx, agentName, settings.APIKey, settings.DeployControlPlaneURL,
		settings.DeployWorkflowDeploymentsURL, nil)
}

// ResolveLogSourceOn resolves the agent on the given control plane.
func ResolveLogSourceOn(ctx context.Context, agentName, apiKey, serverURL, deploymentsURL string,
	httpClient *http.Client) (*LogSource, error) {
	client, err := agentsclient.New(serverURL, apiKey, httpClient)
	if err != nil {
		return nil, &LogsError{Message: err.Error()}
	}
	defer client.Close()
	agent, err := client.GetAgentByName(ctx, agentName)
	if err != nil {
		var apiErr *agentsclient.APIError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode == http.StatusNotFound {
				return nil, &LogsError{Message: fmt.Sprintf("No agent named %s in this workspace.", agentName)}
			}
			return nil, &LogsError{Message: statusMessage("look up agent "+agentName, apiErr)}
		}
		return nil, &LogsError{Message: fmt.Sprintf("Failed to look up agent %s: %s", agentName, TerminalSafe(err.Error()))}
	}
	if agent.Source == "builtin" {
		return nil, &LogsError{Message: fmt.Sprintf("Agent %s is a built-in agent; its logs are not available.", agentName)}
	}
	if !agent.Managed {
		return nil, &LogsError{Message: fmt.Sprintf("Agent %s is served, not deployed: its logs are in the terminal that "+
			"runs `agents serve`.", agentName)}
	}
	return &LogSource{AgentName: agent.AgentName, DeploymentName: agent.DeploymentName, APIKey: apiKey,
		DeploymentsURL: deploymentsURL}, nil
}

// ReadLogs returns the last lines lines, oldest first.
func ReadLogs(ctx context.Context, source *LogSource, lines int, httpClient *http.Client) ([]LogLine, error) {
	client, err := NewLogsClient(source.DeploymentsURL, source.APIKey, httpClient, 30)
	if err != nil {
		return nil, &LogsError{Message: err.Error()}
	}
	defer client.Close()
	newest, err := latestLogEntries(ctx, client, source, lines)
	if err != nil {
		return nil, err
	}
	out := make([]LogLine, 0, len(newest))
	for i := len(newest) - 1; i >= 0; i-- {
		out = append(out, logLineOf(newest[i]))
	}
	return out, nil
}

// FollowLogs yields the last lines lines, then every new line as it is written, until ctx is done. Each poll
// reads forward from one microsecond past the newest line printed, and pages on with the API's own cursor.
func FollowLogs(ctx context.Context, source *LogSource, lines int, httpClient *http.Client,
	yield func(LogLine) bool) error {
	client, err := NewLogsClient(source.DeploymentsURL, source.APIKey, httpClient, 30)
	if err != nil {
		return &LogsError{Message: err.Error()}
	}
	defer client.Close()
	newest, err := latestLogEntries(ctx, client, source, lines)
	if err != nil {
		return err
	}
	var after *time.Time
	for i := len(newest) - 1; i >= 0; i-- {
		if !yield(logLineOf(newest[i])) {
			return nil
		}
	}
	after = afterLast(newest)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(followInterval):
		}
		cursor := ""
		for {
			page, err := readLogsPage(ctx, client, source, "asc", MaxLogPage, after, cursor, -1)
			if err != nil {
				return err
			}
			for _, entry := range page.Results {
				if !yield(logLineOf(entry)) {
					return nil
				}
			}
			if next := afterLast(page.Results); next != nil {
				after = next
			}
			// A page with more behind it is read at once; otherwise wait for new lines.
			if page.NextCursor == nil || len(page.Results) == 0 {
				break
			}
			cursor = *page.NextCursor
		}
	}
}

// latestLogEntries returns the newest lines entries, newest first, read a page at a time.
func latestLogEntries(ctx context.Context, client *LogsClient, source *LogSource, lines int) ([]LogEntry, error) {
	var entries []LogEntry
	cursor := ""
	for len(entries) < lines {
		limit := min(lines-len(entries), MaxLogPage)
		page, err := readLogsPage(ctx, client, source, "desc", limit, nil, cursor, -1)
		if err != nil {
			return nil, err
		}
		entries = append(entries, page.Results...)
		if page.NextCursor == nil || len(page.Results) == 0 {
			break
		}
		cursor = *page.NextCursor
	}
	if len(entries) > lines {
		entries = entries[:lines]
	}
	return entries, nil
}

// afterLast is where to read on after these lines: one microsecond past the newest one.
func afterLast(oldestFirst []LogEntry) *time.Time {
	var newest *time.Time
	for _, entry := range oldestFirst {
		if entry.Timestamp != nil && (newest == nil || entry.Timestamp.After(*newest)) {
			newest = entry.Timestamp
		}
	}
	if newest == nil {
		return nil
	}
	next := newest.Add(time.Microsecond)
	return &next
}

// readLogsPage reads one page and words its failures as the CLI shows them.
func readLogsPage(ctx context.Context, client *LogsClient, source *LogSource, order string, limit int,
	after *time.Time, cursor string, retries int) (*LogsPage, error) {
	page, err := client.ReadLogPage(ctx, source.DeploymentName, order, limit, after, cursor, retries)
	if err == nil {
		return page, nil
	}
	var apiErr *agentsclient.APIError
	if errors.As(err, &apiErr) {
		detail := strings.TrimSpace(TerminalSafe(string(apiErr.Body)))
		// Matched case-insensitively: the wording is Koyeb's, relayed through the Workflows API.
		if apiErr.StatusCode == http.StatusFailedDependency && strings.Contains(strings.ToLower(detail), "retention") {
			return nil, &LogRetentionError{Message: fmt.Sprintf("Cannot read the logs of %s: it was deployed before the "+
				"start of your organization's log retention window, and the platform refuses to read logs that start "+
				"outside it, even the recent ones. Deploy it again with `agents deploy` to start a new log stream "+
				"inside the window.", source.AgentName)}
		}
		message := fmt.Sprintf("Failed to read the logs of %s (HTTP %d)", source.AgentName, apiErr.StatusCode)
		if detail != "" {
			return nil, &LogsError{Message: message + ": " + detail}
		}
		return nil, &LogsError{Message: message}
	}
	return nil, &LogsError{Message: fmt.Sprintf("Failed to read the logs of %s: %s", source.AgentName, TerminalSafe(err.Error()))}
}

// LogsCommandOf is the equivalent request, for when the CLI could not make it.
func LogsCommandOf(source *LogSource) string {
	return LogsCommand(source.DeploymentsURL, source.DeploymentName)
}

func logLineOf(entry LogEntry) LogLine {
	return ParseLogLine(TerminalSafe(entry.Body), entry.Timestamp, entry.Stream())
}

// ParseLogLine reads the level, logger, message and fields out of one line, whichever format it is in.
func ParseLogLine(text string, createdAt *time.Time, stream string) LogLine {
	plain := LogLine{CreatedAt: createdAt, Text: text, Message: text, Fields: map[string]any{}}
	if stream != "" {
		plain.Stream = &stream
	}
	if strings.HasPrefix(text, "{") {
		var record map[string]any
		if json.Unmarshal([]byte(text), &record) != nil {
			return plain
		}
		cleaned := make(map[string]any, len(record))
		for key, value := range record {
			cleaned[TerminalSafe(key)] = terminalSafeJSON(value, key)
		}
		message, _ := firstString(cleaned, "event", "message", "msg")
		level, _ := firstString(cleaned, "level", "levelname")
		logger, _ := firstString(cleaned, "logger", "logger_name", "name")
		var details []string
		fields := map[string]any{}
		for key, value := range cleaned {
			if text, ok := value.(string); ok && isDetailKey(key) {
				if strings.TrimSpace(text) != "" {
					details = append(details, text)
				}
				continue
			}
			if !jsonMetaKeys[key] {
				fields[key] = value
			}
		}
		if message != "" {
			plain.Message = message
		}
		if parsed, ok := ParseLevel(level); ok {
			plain.Level = &parsed
		}
		if logger != "" {
			plain.Logger = &logger
		}
		plain.Fields = fields
		if len(details) > 0 {
			detail := strings.TrimRight(strings.Join(details, "\n"), "\n")
			plain.Detail = &detail
		}
		return plain
	}
	if match := tracingLine.FindStringSubmatch(text); match != nil {
		if parsed, ok := ParseLevel(match[1]); ok {
			plain.Level = &parsed
		}
		plain.Logger = &match[2]
		plain.Message = match[3]
		return plain
	}
	if match := consoleLine.FindStringSubmatch(text); match != nil {
		if parsed, ok := ParseLevel(match[1]); ok {
			plain.Level = &parsed
			plain.Message = match[2]
		}
		return plain
	}
	if strings.HasPrefix(text, tracebackStart) {
		level := LevelError
		plain.Level = &level
		return plain
	}
	if match := pythonProblem.FindStringSubmatch(text); match != nil {
		level := LevelError
		if strings.HasSuffix(match[1], "Warning") {
			level = LevelWarning
		}
		plain.Level = &level
	}
	return plain
}

// terminalSafeJSON cleans every string of a decoded JSON value; only a traceback keeps its newlines.
func terminalSafeJSON(value any, key string) any {
	switch v := value.(type) {
	case string:
		if isDetailKey(key) {
			return TerminalSafeKeepNewlines(v)
		}
		return TerminalSafe(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = terminalSafeJSON(item, "")
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[TerminalSafe(k)] = terminalSafeJSON(item, k)
		}
		return out
	}
	return value
}

func isDetailKey(key string) bool {
	for _, detail := range detailKeys {
		if key == detail {
			return true
		}
	}
	return false
}

func firstString(record map[string]any, names ...string) (string, bool) {
	for _, name := range names {
		if value, ok := record[name].(string); ok {
			return value, true
		}
	}
	return "", false
}
