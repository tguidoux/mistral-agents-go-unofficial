// Package retry holds the pieces every retry loop of the SDK shares: waiting out a delay without outliving the
// context, and reading a server's Retry-After. Each loop keeps its own backoff formula, because each mirrors a
// different Python function; the call sites name it.
package retry

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Sleep waits for d or until ctx is done, and returns ctx.Err() in that case. A d of zero or less does not wait
// and returns ctx.Err().
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ParseRetryAfter reads the delay a server asked for: `Retry-After-Ms`, then `Retry-After` in seconds (a
// fraction is allowed) or as an HTTP date measured from now. A date in the past is a zero delay. ok is false
// when the answer names no usable delay.
func ParseRetryAfter(header http.Header, now time.Time) (time.Duration, bool) {
	if raw := strings.TrimSpace(header.Get("Retry-After-Ms")); raw != "" {
		if ms, err := strconv.ParseFloat(raw, 64); err == nil && ms >= 0 {
			return time.Duration(ms * float64(time.Millisecond)), true
		}
	}
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(seconds * float64(time.Second)), true
	}
	if at, err := http.ParseTime(raw); err == nil {
		if delay := at.Sub(now); delay > 0 {
			return delay, true
		}
		return 0, true
	}
	return 0, false
}

// RetryAfterSeconds is the answer's `Retry-After` when it is a whole number of seconds, as Python's
// vibe_agents.sdk.authoring.errors.retry_after_seconds reads it; ok is false when it is missing or names a date.
func RetryAfterSeconds(header http.Header) (seconds float64, ok bool) {
	value := header.Get("Retry-After")
	if value == "" || strings.TrimLeft(value, "0123456789") != "" {
		return 0, false
	}
	seconds, err := strconv.ParseFloat(value, 64)
	return seconds, err == nil
}
