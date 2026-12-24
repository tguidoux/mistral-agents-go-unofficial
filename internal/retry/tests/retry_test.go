package tests

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
)

func TestSleepStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, retry.Sleep(ctx, time.Hour), context.Canceled)
	assert.ErrorIs(t, retry.Sleep(ctx, 0), context.Canceled)
	assert.NoError(t, retry.Sleep(context.Background(), time.Millisecond))
	assert.NoError(t, retry.Sleep(context.Background(), -time.Second))
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		name   string
		header http.Header
		want   time.Duration
		ok     bool
	}{
		{"none", http.Header{}, 0, false},
		{"milliseconds first", http.Header{"Retry-After-Ms": {"250"}, "Retry-After": {"9"}}, 250 * time.Millisecond, true},
		{"seconds", http.Header{"Retry-After": {"1.5"}}, 1500 * time.Millisecond, true},
		{"negative", http.Header{"Retry-After": {"-1"}}, 0, false},
		{"date", http.Header{"Retry-After": {now.Add(3 * time.Second).Format(http.TimeFormat)}}, 3 * time.Second, true},
		{"past date", http.Header{"Retry-After": {now.Add(-time.Hour).Format(http.TimeFormat)}}, 0, true},
		{"garbage", http.Header{"Retry-After": {"soon"}}, 0, false},
	}
	for _, c := range cases {
		got, ok := retry.ParseRetryAfter(c.header, now)
		assert.Equal(t, c.ok, ok, c.name)
		assert.Equal(t, c.want, got, c.name)
	}
}

func TestRetryAfterSecondsReadsOnlyWholeSeconds(t *testing.T) {
	seconds, ok := retry.RetryAfterSeconds(http.Header{"Retry-After": {"12"}})
	assert.True(t, ok)
	assert.Equal(t, 12.0, seconds)
	for _, value := range []string{"", "1.5", "-1", "Wed, 21 Oct 2015 07:28:00 GMT", "١٢"} {
		_, ok := retry.RetryAfterSeconds(http.Header{"Retry-After": {value}})
		assert.False(t, ok, value)
	}
}
