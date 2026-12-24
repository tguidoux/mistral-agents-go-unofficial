package mistral

import (
	"math"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
)

// RetryPolicy says which failed attempts are sent again and how long to wait in between. It mirrors the
// Python provider's retries: up to 5 attempts on 429, 5xx and connection errors, honouring Retry-After, with an
// exponential backoff and jitter otherwise.
type RetryPolicy struct {
	// MaxAttempts is the number of times a request is sent at most; 1 disables retries.
	MaxAttempts int
	// InitialBackoff is the delay before the second attempt, doubled (times Multiplier) per attempt.
	InitialBackoff time.Duration
	// MaxBackoff caps the computed backoff.
	MaxBackoff time.Duration
	// Multiplier grows the backoff per attempt; 2 when zero.
	Multiplier float64
	// MaxRetryAfter caps the delay a server's Retry-After may impose; longer delays are not waited out and the
	// error is returned instead. Zero means no cap.
	MaxRetryAfter time.Duration
	// RetryStatus says whether an HTTP status is retried; [DefaultRetryStatus] when nil.
	RetryStatus func(status int) bool
	// RetryConnectionErrors retries attempts that got no answer (connection errors and attempt timeouts).
	RetryConnectionErrors bool
}

// DefaultRetryPolicy returns the policy a [Client] uses unless [WithRetryPolicy] replaces it.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts:           5,
		InitialBackoff:        500 * time.Millisecond,
		MaxBackoff:            8 * time.Second,
		Multiplier:            2,
		MaxRetryAfter:         60 * time.Second,
		RetryConnectionErrors: true,
	}
}

// DefaultRetryStatus retries 408, 429 and the transient 5xx answers (500, 502, 503, 504).
func DefaultRetryStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (p RetryPolicy) retriesStatus(status int) bool {
	if p.RetryStatus != nil {
		return p.RetryStatus(status)
	}
	return DefaultRetryStatus(status)
}

// Delay returns how long to wait before attempt number attempt+1 (attempt counts from 0), from the answer's
// Retry-After when it has one, else the jittered backoff; false when the server asked for a longer delay than
// the policy accepts, and the failure is returned instead. Other HTTP clients of the SDK share it.
func (p RetryPolicy) Delay(attempt int, header http.Header) (time.Duration, bool) {
	return p.delay(attempt, header)
}

// delay is the Python mistralai client's backoff: initial × multiplier^attempt capped, times a 0.5–1.5 jitter;
// a Retry-After is a floor that jitter only lengthens (as Python assembly.connectors' rate-limit wait).
func (p RetryPolicy) delay(attempt int, header http.Header) (time.Duration, bool) {
	spread := rand.Float64() //nolint:gosec // spreading retries, not a secret
	if header != nil {
		if serverDelay, ok := retry.ParseRetryAfter(header, time.Now()); ok {
			if p.MaxRetryAfter > 0 && serverDelay > p.MaxRetryAfter {
				return 0, false
			}
			// The server's delay is a floor: jitter only lengthens it.
			return time.Duration(float64(serverDelay) * (1 + 0.25*spread)), true
		}
	}
	multiplier := p.Multiplier
	if multiplier <= 0 {
		multiplier = 2
	}
	backoff := float64(p.InitialBackoff) * math.Pow(multiplier, float64(attempt))
	if p.MaxBackoff > 0 && backoff > float64(p.MaxBackoff) {
		backoff = float64(p.MaxBackoff)
	}
	return time.Duration(backoff * (0.5 + spread)), true
}
