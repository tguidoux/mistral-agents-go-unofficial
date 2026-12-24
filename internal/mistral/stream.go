package mistral

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
)

// CompletionChunk is one event of a streaming chat completion (Python `CompletionChunk`).
type CompletionChunk struct {
	ID      string                           `json:"id"`
	Object  string                           `json:"object"`
	Model   string                           `json:"model"`
	Created int64                            `json:"created"`
	Usage   *UsageInfo                       `json:"usage,omitempty"`
	Choices []CompletionResponseStreamChoice `json:"choices"`
}

// CompletionResponseStreamChoice is the delta of one choice.
type CompletionResponseStreamChoice struct {
	Index        int          `json:"index"`
	Delta        DeltaMessage `json:"delta"`
	FinishReason *string      `json:"finish_reason"`
}

// DeltaMessage is the part of a message one event adds.
type DeltaMessage struct {
	Role      string     `json:"role,omitempty"`
	Content   Content    `json:"content"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
}

// StreamError is an error the server reported inside an event stream after answering 200.
type StreamError struct {
	Message string
	Raw     json.RawMessage
}

func (e *StreamError) Error() string { return "mistral: stream error: " + e.Message }

// Stream sends a streaming chat completion and yields its events. Failures before the first event (error
// answers, connection errors, a first-output timeout) are retried like [Client.Send]; once an event was yielded
// an error ends the stream. Stopping the iteration closes the connection.
func (c *Client) Stream(ctx context.Context, req ChatCompletionRequest, opts ...RequestOption) iter.Seq2[*CompletionChunk, error] {
	req.Stream = true
	return func(yield func(*CompletionChunk, error) bool) {
		opts := append([]RequestOption{
			func(r *request) { r.jsonBody = req; r.hasJSONBody = true },
			WithAccept("text/event-stream"),
		}, opts...)
		r := c.newRequest(http.MethodPost, "/v1/chat/completions", opts)
		attempts := c.attempts(r)
		for attempt := 0; ; attempt++ {
			yielded, err := c.streamAttempt(ctx, r, yield)
			if err == nil {
				return
			}
			if errors.Is(err, errStopIteration) {
				return
			}
			if !yielded {
				if delay, retrying := c.retryDelay(ctx, err, attempt, attempts); retrying {
					if sleepErr := retry.Sleep(ctx, delay); sleepErr != nil {
						yield(nil, c.contextError(ctx, r, sleepErr))
						return
					}
					continue
				}
			}
			yield(nil, err)
			return
		}
	}
}

var errStopIteration = errors.New("stream iteration stopped")

// streamAttempt sends the request once and yields its events; yielded reports whether any event was yielded.
func (c *Client) streamAttempt(ctx context.Context, r *request, yield func(*CompletionChunk, error) bool) (yielded bool, err error) {
	streamCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := newWatchdog(cancel)
	defer watchdog.stop()
	watchdog.arm(c.firstOutputTimeout, errFirstOutputTimeout)

	resp, err := c.attempt(streamCtx, r, attemptTimeoutForStream(r))
	if err != nil {
		return false, c.streamError(ctx, streamCtx, r, err)
	}
	defer resp.Body.Close()
	rawURL := resp.Request.URL.String()

	events := newSSEReader(resp.Body)
	for {
		data, err := events.next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return yielded, nil
			}
			return yielded, c.streamError(ctx, streamCtx, r, err)
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			return yielded, nil
		}
		watchdog.arm(c.streamIdleTimeout, errStreamIdleTimeout)
		chunk, err := decodeStreamEvent(r.method, rawURL, data)
		if err != nil {
			return yielded, err
		}
		yielded = true
		if !yield(chunk, nil) {
			return yielded, errStopIteration
		}
	}
}

func attemptTimeoutForStream(r *request) time.Duration {
	// A stream is bounded by its first-output and idle timeouts, not by a whole-request timeout, unless the
	// caller set one for this request.
	if r.timeout != nil {
		return *r.timeout
	}
	return 0
}

// streamError maps an error of a stream attempt, turning watchdog cancellations into timeouts.
func (c *Client) streamError(parent, streamCtx context.Context, r *request, err error) error {
	if parent.Err() == nil && streamCtx.Err() != nil {
		cause := context.Cause(streamCtx)
		if errors.Is(cause, errFirstOutputTimeout) || errors.Is(cause, errStreamIdleTimeout) {
			target, _ := c.resolveURL(r)
			rawURL := r.path
			if target != nil {
				rawURL = target.String()
			}
			return newTimeoutError(r.method, rawURL, cause)
		}
	}
	return err
}

func decodeStreamEvent(method, rawURL string, data []byte) (*CompletionChunk, error) {
	var probe struct {
		Object  string          `json:"object"`
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
		Choices json.RawMessage `json:"choices"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, &ResponseValidationError{Method: method, URL: rawURL, Body: data, Err: err}
	}
	if probe.Choices == nil && (probe.Object == "error" || probe.Error != nil) {
		return nil, &StreamError{Message: errorMessage(0, data), Raw: append(json.RawMessage(nil), data...)}
	}
	var chunk CompletionChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return nil, &ResponseValidationError{Method: method, URL: rawURL, Body: data, Err: err}
	}
	return &chunk, nil
}

// watchdog cancels a stream when no event arrives in time.
type watchdog struct {
	mu     sync.Mutex
	cancel context.CancelCauseFunc
	timer  *time.Timer
}

func newWatchdog(cancel context.CancelCauseFunc) *watchdog { return &watchdog{cancel: cancel} }

// arm (re)starts the countdown; a zero timeout disarms it.
func (w *watchdog) arm(timeout time.Duration, cause error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if timeout > 0 {
		w.timer = time.AfterFunc(timeout, func() { w.cancel(cause) })
	}
}

func (w *watchdog) stop() { w.arm(0, nil) }

// sseReader reads the data of server-sent events.
type sseReader struct {
	reader *bufio.Reader
}

func newSSEReader(r io.Reader) *sseReader { return &sseReader{reader: bufio.NewReaderSize(r, 64*1024)} }

// next returns the data of the next event that carries data, or io.EOF at the end of the stream.
func (s *sseReader) next() ([]byte, error) {
	var data [][]byte
	for {
		line, err := s.reader.ReadBytes('\n')
		if len(line) > 0 || err == nil {
			line = bytes.TrimRight(line, "\r\n")
			if len(line) == 0 {
				if len(data) > 0 {
					return bytes.Join(data, []byte("\n")), nil
				}
			} else if field, value, ok := parseSSELine(line); ok && field == "data" {
				data = append(data, value)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(data) > 0 {
				return bytes.Join(data, []byte("\n")), nil
			}
			return nil, err
		}
	}
}

func parseSSELine(line []byte) (field string, value []byte, ok bool) {
	if line[0] == ':' {
		return "", nil, false
	}
	name, rest, found := bytes.Cut(line, []byte(":"))
	if !found {
		return string(name), nil, true
	}
	rest = bytes.TrimPrefix(rest, []byte(" "))
	return string(name), append([]byte(nil), rest...), true
}

// ChatCompletionAccumulator rebuilds the final completion from streamed events, including tool calls whose
// arguments arrive in fragments.
type ChatCompletionAccumulator struct {
	id      string
	model   string
	created int64
	usage   *UsageInfo
	choices map[int]*accumulatedChoice
	order   []int
}

type accumulatedChoice struct {
	role         string
	content      Content
	toolCalls    []ToolCall
	finishReason string
}

// Add folds one event into the accumulated completion.
func (a *ChatCompletionAccumulator) Add(chunk *CompletionChunk) {
	if chunk == nil {
		return
	}
	if a.choices == nil {
		a.choices = map[int]*accumulatedChoice{}
	}
	if chunk.ID != "" {
		a.id = chunk.ID
	}
	if chunk.Model != "" {
		a.model = chunk.Model
	}
	if chunk.Created != 0 {
		a.created = chunk.Created
	}
	if chunk.Usage != nil {
		usage := *chunk.Usage
		a.usage = &usage
	}
	for _, delta := range chunk.Choices {
		choice, ok := a.choices[delta.Index]
		if !ok {
			choice = &accumulatedChoice{role: RoleAssistant}
			a.choices[delta.Index] = choice
			a.order = append(a.order, delta.Index)
		}
		if delta.Delta.Role != "" {
			choice.role = delta.Delta.Role
		}
		choice.content = appendContent(choice.content, delta.Delta.Content)
		for _, call := range delta.Delta.ToolCalls {
			choice.addToolCall(call)
		}
		if delta.FinishReason != nil && *delta.FinishReason != "" {
			choice.finishReason = *delta.FinishReason
		}
	}
}

func (c *accumulatedChoice) addToolCall(delta ToolCall) {
	target := -1
	if delta.Index != nil {
		for i := range c.toolCalls {
			if c.toolCalls[i].Index != nil && *c.toolCalls[i].Index == *delta.Index {
				target = i
				break
			}
		}
	} else if n := len(c.toolCalls); n > 0 && (delta.ID == "" || delta.ID == c.toolCalls[n-1].ID) {
		target = n - 1
	}
	if target < 0 {
		call := delta
		if call.Type == "" {
			call.Type = "function"
		}
		c.toolCalls = append(c.toolCalls, call)
		return
	}
	call := &c.toolCalls[target]
	if delta.ID != "" {
		call.ID = delta.ID
	}
	if delta.Type != "" {
		call.Type = delta.Type
	}
	if delta.Function.Name != "" && call.Function.Name != delta.Function.Name {
		call.Function.Name += delta.Function.Name
	}
	call.Function.Arguments += delta.Function.Arguments
}

// appendContent concatenates streamed content, merging adjacent text and adjacent thinking chunks.
func appendContent(acc, delta Content) Content {
	if !delta.IsChunks() {
		if delta.Text == "" {
			return acc
		}
		if !acc.IsChunks() {
			acc.Text += delta.Text
			return acc
		}
		return Content{Chunks: appendChunk(acc.Chunks, &TextChunk{Text: delta.Text})}
	}
	if !acc.IsChunks() {
		var chunks []ContentChunk
		if acc.Text != "" {
			chunks = append(chunks, &TextChunk{Text: acc.Text})
		}
		acc = Content{Chunks: append(make([]ContentChunk, 0, len(chunks)+len(delta.Chunks)), chunks...)}
	}
	for _, chunk := range delta.Chunks {
		acc.Chunks = appendChunk(acc.Chunks, chunk)
	}
	return acc
}

func appendChunk(chunks []ContentChunk, chunk ContentChunk) []ContentChunk {
	if len(chunks) == 0 {
		return append(chunks, cloneChunk(chunk))
	}
	switch next := chunk.(type) {
	case *TextChunk:
		if last, ok := chunks[len(chunks)-1].(*TextChunk); ok {
			last.Text += next.Text
			return chunks
		}
	case *ThinkChunk:
		if last, ok := chunks[len(chunks)-1].(*ThinkChunk); ok {
			for _, inner := range next.Thinking {
				last.Thinking = appendChunk(last.Thinking, inner)
			}
			if next.Signature != "" {
				last.Signature += next.Signature
			}
			if next.Closed != nil {
				last.Closed = next.Closed
			}
			return chunks
		}
	}
	return append(chunks, cloneChunk(chunk))
}

func cloneChunk(chunk ContentChunk) ContentChunk {
	switch c := chunk.(type) {
	case *TextChunk:
		clone := *c
		return &clone
	case *ThinkChunk:
		clone := *c
		clone.Thinking = nil
		for _, inner := range c.Thinking {
			clone.Thinking = append(clone.Thinking, cloneChunk(inner))
		}
		return &clone
	}
	return chunk
}

// Response returns the completion accumulated so far.
func (a *ChatCompletionAccumulator) Response() *ChatCompletionResponse {
	resp := &ChatCompletionResponse{ID: a.id, Object: "chat.completion", Model: a.model, Created: a.created}
	if a.usage != nil {
		resp.Usage = *a.usage
	}
	for _, index := range a.order {
		choice := a.choices[index]
		calls := make([]ToolCall, len(choice.toolCalls))
		copy(calls, choice.toolCalls)
		resp.Choices = append(resp.Choices, ChatCompletionChoice{
			Index:        index,
			Message:      Message{Role: choice.role, Content: choice.content, ToolCalls: calls},
			FinishReason: choice.finishReason,
		})
	}
	if len(resp.Choices) == 0 {
		resp.Choices = []ChatCompletionChoice{}
	}
	return resp
}

// Message returns the accumulated message of the first choice.
func (a *ChatCompletionAccumulator) Message() Message {
	resp := a.Response()
	if len(resp.Choices) == 0 {
		return Message{Role: RoleAssistant}
	}
	return resp.Choices[0].Message
}

// CollectStream drains a stream into its final completion.
func CollectStream(stream iter.Seq2[*CompletionChunk, error]) (*ChatCompletionResponse, error) {
	var acc ChatCompletionAccumulator
	for chunk, err := range stream {
		if err != nil {
			return nil, err
		}
		acc.Add(chunk)
	}
	return acc.Response(), nil
}

// String describes the chunk for debugging.
func (c *CompletionChunk) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "CompletionChunk{id=%s", c.ID)
	for _, choice := range c.Choices {
		fmt.Fprintf(&b, " [%d]%q", choice.Index, choice.Delta.Content.String())
	}
	b.WriteString("}")
	return b.String()
}
