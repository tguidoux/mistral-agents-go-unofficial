package vibehttp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// APIResponseError is an answer of an error status (Python _http.APIResponseError). The message ends with the
// server's reason. Detail holds the reason as the server sent it: a string, a coded object, a list of field
// errors, or nil when the body has none. Each client names its API with APIName.
type APIResponseError struct {
	// APIName names the API that answered, such as "Sessions API".
	APIName string
	// Method and URLPath are the request's.
	Method  string
	URLPath string
	// StatusCode is the HTTP status and Status the reason phrase.
	StatusCode int
	Status     string
	// Detail is the body's "detail", or nil.
	Detail any
	// Body is the whole error body.
	Body []byte
	// Header is the response's headers.
	Header http.Header
}

func (e *APIResponseError) Error() string {
	message := fmt.Sprintf("%s answered %d %s to %s %s", e.APIName, e.StatusCode, e.Status, e.Method, e.URLPath)
	if reason := DetailMessage(e.Detail); reason != "" {
		message = fmt.Sprintf("%s: %s", message, reason)
	}
	return message
}

// Code is the "code" of a coded detail, or "".
func (e *APIResponseError) Code() string { return DetailCode(e.Detail) }

// RetryAfter is the response's Retry-After in seconds, or 0 when it has none or names a date.
func (e *APIResponseError) RetryAfter() float64 { return RetryAfterSeconds(e.Header) }

// RaiseForStatus returns the typed error of an answer with an error status, or nil for a success.
func RaiseForStatus(apiName string, resp *Response) error {
	if resp.StatusCode < 400 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	resp.Body.Close()
	return NewAPIResponseError(apiName, resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, resp.Header, body)
}

// NewAPIResponseError builds the error of an answer.
func NewAPIResponseError(apiName, method, path string, statusCode int, header http.Header, body []byte) *APIResponseError {
	return &APIResponseError{APIName: apiName, Method: method, URLPath: path, StatusCode: statusCode,
		Status: http.StatusText(statusCode), Detail: ResponseDetail(body), Body: body, Header: header}
}

// ResponseDetail is the "detail" of an error body, or nil when the body has none.
func ResponseDetail(body []byte) any {
	var decoded any
	if json.Unmarshal(body, &decoded) != nil {
		return nil
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		return nil
	}
	return object["detail"]
}

// DetailMessage is the human message of a detail: a string, a coded object, or a list of field errors.
func DetailMessage(detail any) string {
	switch d := detail.(type) {
	case string:
		return d
	case []any:
		var parts []string
		for _, item := range d {
			if object, ok := item.(map[string]any); ok {
				if text := fieldError(object); text != "" {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		if message, ok := d["message"].(string); ok && message != "" {
			return message
		}
		if code, ok := d["code"].(string); ok && code != "" {
			return code
		}
	}
	return ""
}

// DetailCode is the "code" of a coded detail, or "".
func DetailCode(detail any) string {
	if object, ok := detail.(map[string]any); ok {
		if code, ok := object["code"].(string); ok {
			return code
		}
	}
	return ""
}

// fieldError is one field error of a 422 detail, with the field it names, never the input it echoes.
func fieldError(item map[string]any) string {
	message, _ := item["msg"].(string)
	if message == "" {
		return ""
	}
	var path []string
	if loc, ok := item["loc"].([]any); ok {
		for _, part := range loc {
			text := fmt.Sprint(part)
			if text != "body" {
				path = append(path, text)
			}
		}
	}
	if len(path) > 0 {
		return strings.Join(path, ".") + ": " + message
	}
	return message
}

// RetryAfterSeconds is a response's Retry-After in seconds, or 0 when it has none or names a date.
func RetryAfterSeconds(header http.Header) float64 {
	value := header.Get("Retry-After")
	if value == "" || strings.TrimLeft(value, "0123456789") != "" {
		return 0
	}
	var seconds float64
	fmt.Sscanf(value, "%g", &seconds)
	return seconds
}

// SSEDataPrefix starts the data line of an SSE frame.
const SSEDataPrefix = "data: "

// SSELine reads one line of an SSE stream. ok is false at the end of the stream.
func SSELine(reader *bufio.Reader) (line string, ok bool, err error) {
	line, err = reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", false, err
	}
	if line == "" && err == io.EOF {
		return "", false, nil
	}
	return strings.TrimRight(line, "\r\n"), true, nil
}

// SSEData returns the payload of an SSE "data:" line, or ok false for any other line.
func SSEData(line string) (payload string, ok bool) {
	if !strings.HasPrefix(line, SSEDataPrefix) {
		return "", false
	}
	payload = strings.TrimSpace(strings.TrimPrefix(line, SSEDataPrefix))
	return payload, payload != ""
}
