package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Helpers the sandbox drivers share.

// DoJSON sends one JSON API call: body, when not nil, is sent as JSON, and bearer, when not empty, as a Bearer
// token. It returns the answer's raw body and status, whatever the status; err is only a failed exchange.
func DoJSON(ctx context.Context, client *http.Client, method, url, bearer string, body any) (raw []byte, status int,
	err error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, 0, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	return raw, resp.StatusCode, nil
}

// DecodeJSON decodes raw into out; a nil out or an empty body decodes nothing.
func DecodeJSON(raw []byte, out any) error {
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// StableSlug is a file- and container-name-safe form of raw that stays the same for the same raw: its safe
// characters (at most 48) and the start of its SHA-256.
func StableSlug(raw string) string {
	safe := make([]byte, 0, len(raw))
	for _, r := range []byte(raw) {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			safe = append(safe, r)
		} else {
			safe = append(safe, '-')
		}
	}
	name := strings.Trim(string(safe), "-_.")
	if len(name) > 48 {
		name = name[:48]
	}
	if name == "" {
		name = "sandbox"
	}
	digest := sha256.Sum256([]byte(raw))
	return name + "-" + hex.EncodeToString(digest[:])[:8]
}

// FirstNonEmpty returns the first value that is not empty, or "".
func FirstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// InstrumentExecute runs one command and records it on metrics under kind: "error" for a failure (a canceled
// one is not recorded), "nonzero_exit" or "success".
func InstrumentExecute(metrics Metrics, kind string, now func() time.Time,
	run func() (ExecuteResult, error)) (ExecuteResult, error) {
	started := now()
	result, err := run()
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			metrics.RecordSandboxExec(kind, "error", now().Sub(started).Seconds())
		}
		return ExecuteResult{}, err
	}
	outcome := "success"
	if result.ExitCode != 0 {
		outcome = "nonzero_exit"
	}
	metrics.RecordSandboxExec(kind, outcome, now().Sub(started).Seconds())
	return result, nil
}
