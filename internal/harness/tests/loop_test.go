package harness_test

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// funcProvider answers each model call with fn.
type funcProvider struct {
	mu       sync.Mutex
	calls    int
	requests []*harness.CompletionRequest
	fn       func(ctx context.Context, call int, request *harness.CompletionRequest, yield func(harness.StreamItem, error) bool)
}

func (p *funcProvider) Complete(ctx context.Context, request *harness.CompletionRequest) iter.Seq2[harness.StreamItem, error] {
	return func(yield func(harness.StreamItem, error) bool) {
		p.mu.Lock()
		p.calls++
		call := p.calls
		p.requests = append(p.requests, request)
		p.mu.Unlock()
		p.fn(ctx, call, request, yield)
	}
}

func reply(yield func(harness.StreamItem, error) bool, text string, inputTokens int64) {
	if yield(harness.ContentDelta{Content: harness.TextContent(text)}, nil) {
		yield(harness.Finished{FinishReason: harness.FinishStop, Usage: &harness.Usage{InputTokens: inputTokens}}, nil)
	}
}

// waitTurn waits until the turn ended and returns it.
func waitTurn(t *testing.T, rt *harness.Runtime, sessionID, turnID string) harness.TurnRead {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		changed := rt.Changed()
		read, err := rt.ReadTurn(sessionID, turnID, nil)
		require.NoError(t, err)
		if read.Status == harness.TurnTerminated {
			return read
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("turn %s did not end", turnID)
		}
	}
}

func config(provider harness.CompletionProvider) *harness.AgentConfig {
	return &harness.AgentConfig{Name: "a", Model: "m", Provider: provider}
}

func TestFirstOutputTimeoutRetriesOnce(t *testing.T) {
	provider := &funcProvider{fn: func(ctx context.Context, call int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			<-ctx.Done()
			yield(nil, ctx.Err())
			return
		}
		reply(yield, "Late but here.", 0)
	}}
	cfg := config(provider)
	cfg.FirstOutputTimeout = 20 * time.Millisecond
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Equal(t, 2, provider.calls)

	// A second silent call fails the turn with a timeout.
	provider = &funcProvider{fn: func(ctx context.Context, _ int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		<-ctx.Done()
		yield(nil, ctx.Err())
	}}
	cfg = config(provider)
	cfg.FirstOutputTimeout = 10 * time.Millisecond
	sessionID, turnID, err = rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	read = waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeFailed, read.Termination.Outcome)
	assert.Equal(t, harness.CodeCompletionFailed, read.Termination.Error.Code)
	assert.Equal(t, 2, provider.calls)
}

func TestStalledStreamIsNotRetriedOnceShown(t *testing.T) {
	provider := &funcProvider{fn: func(ctx context.Context, _ int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if !yield(harness.ContentDelta{Content: harness.TextContent("Part")}, nil) {
			return
		}
		<-ctx.Done()
		yield(nil, ctx.Err())
	}}
	cfg := config(provider)
	cfg.StreamIdleTimeout = 20 * time.Millisecond
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeFailed, read.Termination.Outcome)
	assert.Equal(t, 1, provider.calls)
}

func TestAutoCompaction(t *testing.T) {
	provider := &funcProvider{fn: func(ctx context.Context, call int, request *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if request.Purpose == harness.PurposeCompaction {
			reply(yield, "<summary>The user said hi.</summary>", 0)
			return
		}
		reply(yield, "ok", 500)
	}}
	cfg := config(provider)
	cfg.AutoCompactThreshold = 100
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	turnID, err = rt.StartTurn(sessionID, nil, harness.TextContent("Hi again"), "", nil)
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, "ok", read.Termination.Output.Text(), "the summary is not the turn's answer")

	require.Len(t, provider.requests, 3)
	compaction := provider.requests[1]
	assert.Equal(t, harness.PurposeCompaction, compaction.Purpose)
	assert.Equal(t, []string{"user: Hi", "assistant: ok"}, roles(compaction.Messages[1:3]),
		"the summary covers the history before the new user message")
	assert.Contains(t, compaction.Messages[len(compaction.Messages)-1].Content.Text(), "CONTEXT CHECKPOINT COMPACTION")
	// Python's view after a compaction: the preface, the previous user messages one by one, the summary, the
	// last reply, then the new message.
	after := provider.requests[2]
	assert.Equal(t, []string{
		"user: You are continuing a trajectory after a context compaction.\n\nHere are some of the most recent " +
			"previous user messages, preserved verbatim where possible. Treat them as prior context, not as new " +
			"requests.\n\n<previous_user_messages>",
		"user: Hi",
		"user: </previous_user_messages>\n\nHere is a summary of what has happened so far:\n\n<compaction_summary>\n" +
			"The user said hi.\n</compaction_summary>",
		"assistant: ok",
		"user: Hi again",
	}, roles(after.Messages[1:]))
}

// roles renders messages as "role: text" lines.
func roles(messages []harness.Message) []string {
	lines := make([]string, len(messages))
	for i, message := range messages {
		lines[i] = message.Role + ": " + message.Content.Text()
	}
	return lines
}

func TestPolicyDecide(t *testing.T) {
	policy := &harness.Policy{Default: harness.DecisionDeny, Rules: []harness.PolicyRule{
		{Tools: []string{"client.*"}, Allowlist: []string{`{"path":"/tmp/*"}`}},
		{Tools: []string{"file_system.bash"}, Decision: harness.DecisionAllow, Denylist: []string{`*rm -rf*`}},
	}}
	assert.Equal(t, harness.DecisionAllow, policy.Decide("client.read", json.RawMessage(`{"path": "/tmp/x"}`)))
	assert.Equal(t, harness.DecisionAsk, policy.Decide("client.read", json.RawMessage(`{"path":"/etc"}`)))
	assert.Equal(t, harness.DecisionDeny, policy.Decide("file_system.bash", json.RawMessage(`{"command":"rm -rf /"}`)))
	assert.Equal(t, harness.DecisionAllow, policy.Decide("file_system.bash", json.RawMessage(`{"command":"ls"}`)))
	assert.Equal(t, harness.DecisionDeny, policy.Decide("mcp.x", nil))
	var none *harness.Policy
	assert.Equal(t, harness.DecisionAllow, none.Decide("any", nil))
}

func TestValidateJSON(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","minimum":1},` +
		`"tags":{"type":"array","items":{"type":"string"}}},"required":["n"],"additionalProperties":false}`)
	assert.NoError(t, harness.ValidateJSON(schema, json.RawMessage(`{"n":2,"tags":["a"]}`)))
	err := harness.ValidateJSON(schema, json.RawMessage(`{"tags":[1],"x":true}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Field required")
	assert.Error(t, harness.ValidateJSON(schema, json.RawMessage(`{"n":0}`)))
	assert.Error(t, harness.ValidateJSON(schema, json.RawMessage(`not json`)))
}

func TestJournalsAndEventLog(t *testing.T) {
	journals := harness.NewMemoryJournals()
	provider := &funcProvider{fn: func(ctx context.Context, _ int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		reply(yield, "saved", 0)
	}}
	logDir := t.TempDir()
	rt := harness.NewRuntime(harness.RuntimeOptions{Journals: journals.Factory(), EventLogDir: logDir})
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: config(provider), Message: harness.TextContent("Hi"),
		IdempotencyKey: "k1"})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	rt.Close()
	assert.Equal(t, []string{sessionID}, journals.IDs())

	log, err := os.ReadFile(filepath.Join(logDir, sessionID, "events.jsonl"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	assert.Contains(t, lines[0], `"type":"session_start"`)
	// Python's order: the user message's entry comes before the turn's start.
	assert.Contains(t, lines[1], `"type":"entry_added"`)
	assert.Contains(t, lines[1], `"id":"local:`+sessionID+`:1"`)
	assert.Contains(t, lines[3], `"type":"turn_started"`)

	reopened := harness.NewRuntime(harness.RuntimeOptions{Journals: journals.Factory()})
	defer reopened.Close()
	read, err := reopened.ReadTurn(sessionID, turnID, config(provider))
	require.NoError(t, err)
	text, ok := harness.TurnText(read.Termination, read.Entries)
	assert.True(t, ok)
	assert.Equal(t, "saved", text)
	again, first, err := reopened.StartSession(harness.StartParams{Config: config(provider), IdempotencyKey: "k1"})
	require.NoError(t, err)
	assert.Equal(t, sessionID, again, "the start key is saved with the session")
	assert.Equal(t, turnID, first)

	_, err = harness.FileJournalsIn(t.TempDir())("../escape")
	assert.EqualError(t, err, `Session id "../escape" cannot name a journal directory`)
	dir := t.TempDir()
	journal, err := harness.FileJournalsIn(dir)("s1")
	require.NoError(t, err)
	require.NoError(t, journal.Save([]byte(`{"a":1}`)))
	data, err := journal.Load()
	require.NoError(t, err)
	assert.JSONEq(t, `{"a":1}`, string(data))
	assert.FileExists(t, filepath.Join(dir, "s1", "session.json"))
}

// countingJournal is a file journal that counts the bytes its snapshots write.
type countingJournal struct {
	harness.FileJournal
	written *atomic.Int64
}

func (j countingJournal) Save(state []byte) error {
	j.written.Add(int64(len(state)))
	return j.FileJournal.Save(state)
}

// TestFileJournalWritesEachTurnOnce checks that a turn's save does not rewrite the events of earlier turns: the
// file journal appends the turn's events to its event log instead.
func TestFileJournalWritesEachTurnOnce(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, _ int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		for range 200 {
			if !yield(harness.ContentDelta{Content: harness.TextContent("x")}, nil) {
				return
			}
		}
		yield(harness.Finished{FinishReason: harness.FinishStop, Usage: &harness.Usage{}}, nil)
	}}
	dir := t.TempDir()
	var written atomic.Int64
	files := harness.FileJournalsIn(dir)
	journals := func(sessionID string) (harness.Journal, error) {
		journal, err := files(sessionID)
		if err != nil {
			return nil, err
		}
		return countingJournal{FileJournal: journal.(harness.FileJournal), written: &written}, nil
	}
	rt := harness.NewRuntime(harness.RuntimeOptions{Journals: journals})
	cfg := config(provider)
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	diskSize := func() int64 {
		var size int64
		entries, _ := os.ReadDir(filepath.Join(dir, sessionID))
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil && entry.Name() != "session.json" {
				size += info.Size()
			}
		}
		return size
	}
	perTurn := map[int]int64{}
	for i := 2; i <= 30; i++ {
		before, beforeDisk := written.Load(), diskSize()
		turnID, err = rt.StartTurn(sessionID, cfg, harness.TextContent("again"), "", nil)
		require.NoError(t, err)
		waitTurn(t, rt, sessionID, turnID)
		perTurn[i] = written.Load() - before + diskSize() - beforeDisk
	}
	rt.Close()
	t.Logf("bytes written by turn 2: %d, turn 30: %d", perTurn[2], perTurn[30])
	// The saved state (entries, turns) grows with the conversation; the events, most of each save, do not.
	assert.Less(t, perTurn[30], 3*perTurn[2], "a turn's save does not rewrite the session's earlier events")

	reopened := harness.NewRuntime(harness.RuntimeOptions{Journals: files})
	defer reopened.Close()
	events, _, _, err := reopened.Events(sessionID, 0, cfg)
	require.NoError(t, err)
	assert.Greater(t, len(events), 30*200, "the reopened session holds every event")
	for i, event := range events {
		assert.Equal(t, int64(i+1), event.Seq)
	}
	read, err := reopened.ReadTurn(sessionID, turnID, cfg)
	require.NoError(t, err)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
}

// TestEventLogKeepsItsFileOpen checks that the event log opens each session's file once: once the file is
// read-only, a writer that reopened it for each event could not log the second turn.
func TestEventLogKeepsItsFileOpen(t *testing.T) {
	provider := &funcProvider{fn: func(ctx context.Context, _ int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		reply(yield, "logged", 0)
	}}
	logDir := t.TempDir()
	rt := harness.NewRuntime(harness.RuntimeOptions{EventLogDir: logDir})
	cfg := config(provider)
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	path := filepath.Join(logDir, sessionID, "events.jsonl")
	require.NoError(t, os.Chmod(path, 0o400))
	second, err := rt.StartTurn(sessionID, cfg, harness.TextContent("Again"), "", nil)
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, second)
	rt.Close()

	log, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(log), `"type":"session_start"`))
	assert.Contains(t, string(log), `"turn_id":"`+second+`"`, "the second turn's events are logged")
}

func TestParallelToolCalls(t *testing.T) {
	// A barrier: each call waits until all three started, so calls that ran one after the other never finish.
	var started atomic.Int32
	allStarted := make(chan struct{})
	slow := func(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
		if started.Add(1) == 3 {
			close(allStarted)
		}
		select {
		case <-allStarted:
		case <-time.After(5 * time.Second):
			return harness.ErrorOutcome(harness.CodeToolFailed, "the other calls did not start")
		}
		return harness.ToolOutcome{Content: harness.TextContent("ok " + string(call.Arguments))}
	}
	provider := &funcProvider{fn: func(ctx context.Context, call int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			for _, id := range []string{"a", "b", "c"} {
				if !yield(harness.ToolCallStarted{CallID: id, Name: "slow"}, nil) ||
					!yield(harness.ToolCallArguments{CallID: id, JSON: `{"id":"` + id + `"}`}, nil) {
					return
				}
			}
			yield(harness.Finished{FinishReason: harness.FinishToolCall}, nil)
			return
		}
		reply(yield, "all done", 0)
	}}
	cfg := config(provider)
	cfg.Tools = []*harness.ToolSpec{{ID: "client.slow", ModelName: "slow", InputSchema: json.RawMessage(`{"type":"object"}`), Run: slow}}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, int32(3), started.Load())
	var results []string
	for _, entry := range read.Entries {
		if entry.Type == harness.EntryToolResult {
			results = append(results, entry.Content.Text())
		}
	}
	assert.Equal(t, []string{`ok {"id":"a"}`, `ok {"id":"b"}`, `ok {"id":"c"}`}, results, "results keep the calls' order")
}

// cutOff yields a reply the output token limit cut.
func cutOff(yield func(harness.StreamItem, error) bool, text string) {
	if yield(harness.ContentDelta{Content: harness.TextContent(text)}, nil) {
		yield(harness.Finished{FinishReason: harness.FinishLength, Usage: &harness.Usage{}}, nil)
	}
}

// requestText is the text of every message of a model call.
func requestText(request *harness.CompletionRequest) string {
	var b strings.Builder
	for _, message := range request.Messages {
		b.WriteString(message.Content.Text())
		b.WriteString("\n")
	}
	return b.String()
}

func TestOutputLimitAsksForAShorterReplySixTimes(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		cutOff(yield, fmt.Sprintf("cut %d", call))
	}}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: config(provider), Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	require.NotNil(t, read.Termination.StopReason)
	assert.Equal(t, harness.StopOutputLimit, *read.Termination.StopReason)
	assert.Equal(t, "cut 7", read.Termination.Output.Text(), "the last cut-off reply is the output")
	assert.Equal(t, 7, provider.calls, "the first reply and 6 asks for a shorter one")
	second := requestText(provider.requests[1])
	assert.Contains(t, second, "reached the output token limit")
	assert.NotContains(t, second, "cut 1", "the cut-off reply is discarded")
}

func TestOutputLimitRetryEndsWithTheShorterReply(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			cutOff(yield, "far too long")
			return
		}
		reply(yield, "short", 0)
	}}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: config(provider), Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Nil(t, read.Termination.StopReason)
	assert.Equal(t, "short", read.Termination.Output.Text())
	assert.Equal(t, 2, provider.calls)
	// Python keeps the cut-off reply in the history but out of the model's next call.
	assert.NotContains(t, requestText(provider.requests[1]), "far too long")
}

func TestRequestMetadataNamesTheSessionAndCallType(t *testing.T) {
	provider := &funcProvider{fn: func(ctx context.Context, call int, request *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			yield(harness.ToolCallStarted{CallID: "c1", Name: "nope"}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall}, nil)
			return
		}
		reply(yield, "ok", 0)
	}}
	cfg := config(provider)
	cfg.CompletionMetadata = true
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	require.Len(t, provider.requests, 2)
	assert.Equal(t, map[string]string{"session_id": sessionID, "call_type": "main_call"}, provider.requests[0].Metadata)
	assert.Equal(t, map[string]string{"session_id": sessionID, "call_type": "secondary_call"}, provider.requests[1].Metadata)

	cfg.CompletionMetadata = false
	sessionID, turnID, err = rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	assert.Nil(t, provider.requests[len(provider.requests)-1].Metadata, "telemetry off sends no metadata")
}

// A tool call's id in the history is the harness's (Python model_tool_call_id of the model call's action id and the
// call's index), while the requests carry the id the model gave it.
func TestToolCallIDsAreTheHarnessOwn(t *testing.T) {
	var actionID string
	provider := &funcProvider{fn: func(ctx context.Context, call int, request *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			actionID = request.ActionID
			yield(harness.ToolCallStarted{CallID: "model-call-1", Name: "nope"}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall}, nil)
			return
		}
		reply(yield, "ok", 0)
	}}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: config(provider), Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	history, err := rt.History(sessionID)
	require.NoError(t, err)
	var callIDs []string
	for _, entry := range history {
		if entry.Type == harness.EntryToolCall || entry.Type == harness.EntryToolResult {
			callIDs = append(callIDs, entry.ToolCallID)
		}
	}
	require.Len(t, callIDs, 2)
	assert.Equal(t, []string{harness.ModelToolCallID(actionID, 0, nil), harness.ModelToolCallID(actionID, 0, nil)}, callIDs)
	second := provider.requests[1].Messages
	assert.Equal(t, "model-call-1", second[len(second)-2].ToolCalls[0].ID)
	assert.Equal(t, "model-call-1", second[len(second)-1].ToolCallID)
}

// The ids match Python's model_tool_call_id("a1b2", index, taken).
func TestModelToolCallIDMatchesPython(t *testing.T) {
	assert.Equal(t, "OsASVN3Ax", harness.ModelToolCallID("a1b2", 0, nil))
	assert.Equal(t, "NCHdgfDtU", harness.ModelToolCallID("a1b2", 1, nil))
	assert.Equal(t, "ftCiqlNey", harness.ModelToolCallID("a1b2", 0, map[string]bool{"OsASVN3Ax": true}))
}

// A call's arguments delta reaches a reader that follows the turn, then leaves the log once the call's entry
// completes (Python drops the transient events of a completed entry): a later read of the turn has none.
func TestArgumentDeltasLeaveTheLogOnceTheCallCompletes(t *testing.T) {
	provider := &funcProvider{fn: func(ctx context.Context, call int, request *harness.CompletionRequest, yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			yield(harness.ToolCallStarted{CallID: "c1", Name: "nope"}, nil)
			yield(harness.ToolCallArguments{CallID: "c1", JSON: `{"a": 1}`}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall}, nil)
			return
		}
		reply(yield, "ok", 0)
	}}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: config(provider), Message: harness.TextContent("Hi")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	events, _, _, err := rt.Events(sessionID, 0, nil)
	require.NoError(t, err)
	for _, event := range events {
		assert.NotEqual(t, harness.EventToolCallArgumentsDelta, event.Type, "a later read has no arguments delta")
	}
}
