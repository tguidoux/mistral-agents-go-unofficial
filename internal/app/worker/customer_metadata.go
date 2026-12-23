package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/temporal"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.customer_metadata: a customer's current completion
// headers, read from Albe (the identity service) before each model completion of a Workflow worker that acts as its
// Sessions' callers.

// OrgTiers are the gateway bands, lowest first (Python OrgTier).
var OrgTiers = []string{"pending", "free", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "godmode"}

// DefaultOrgTier is the band every request is built with (Python DEFAULT_ORG_TIER).
const DefaultOrgTier = "free"

// OrgTierHeader is the gateway band's header (Python ORG_TIER_HEADER).
const OrgTierHeader = "x-internal-org-tier"

// The Albe settings (Python AppSettings.albe_api_url and albe_internal_service_name).
const (
	AlbeAPIURLEnv              = "AGENTS_SDK_ALBE_API_URL"
	AlbeAPIURLFallbackEnv      = "ALBE_API_URL"
	AlbeInternalServiceNameEnv = "AGENTS_SDK_ALBE_INTERNAL_SERVICE_NAME"
	defaultAlbeAPIURL          = "http://albe"
	// AlbeInternalServiceNameMissing is the error of a worker with no service name (Python
	// ALBE_INTERNAL_SERVICE_NAME_MISSING).
	AlbeInternalServiceNameMissing = "AGENTS_SDK_ALBE_INTERNAL_SERVICE_NAME must be set when the worker acts as its " +
		"sessions' callers: set it to the service name of the worker's service account."
	userReadDeadline = 5 * time.Second
	// PrefetchedHeadersMaxAge is how long a Turn start's read may serve the Turn's first model call (Python
	// PREFETCHED_HEADERS_MAX_AGE_SECONDS).
	PrefetchedHeadersMaxAge = 2 * time.Second
	// LocalReadTimeout ends a local read's one attempt (Python LOCAL_READ_TIMEOUT).
	LocalReadTimeout = 850 * time.Millisecond
	// customerHeadersAttempts is the fetch activity's attempts (Python retry_policy_max_attempts=3).
	customerHeadersAttempts = 3
)

// CustomerMetadata is what Albe records about a customer that the completion gateway needs on every model call
// (Python CustomerMetadata). A nil field is unknown.
type CustomerMetadata struct {
	CaptureTrainingDataOptIn  *bool `json:"capture_training_data_opt_in,omitempty"`
	CaptureTrainingDataOptOut *bool `json:"capture_training_data_opt_out,omitempty"`
	CaptureTrainingDataVibe   *bool `json:"capture_training_data_vibe,omitempty"`
	Internal                  *bool `json:"internal,omitempty"`
	IsLabsEnabled             *bool `json:"is_labs_enabled,omitempty"`
	IsObservabilityDisabled   *bool `json:"is_observability_disabled,omitempty"`
	NoLog                     *bool `json:"no_log,omitempty"`
}

func boolPtr(value bool) *bool { return &value }

// UnknownCustomer is what a model call goes out as when Albe cannot say: no-log and opted out of training data
// (Python UNKNOWN_CUSTOMER).
var UnknownCustomer = CustomerMetadata{CaptureTrainingDataOptOut: boolPtr(true), CaptureTrainingDataVibe: boolPtr(false),
	NoLog: boolPtr(true)}

// CustomerHeaders are the compliance headers of the customer alone: every one but the Vibe training flag (Python
// customer_headers).
func (m CustomerMetadata) CustomerHeaders() map[string]string {
	flags := []struct {
		name  string
		value *bool
	}{
		{"x-internal-capture-training-data-opt-in", m.CaptureTrainingDataOptIn},
		{"x-internal-capture-training-data-opt-out", m.CaptureTrainingDataOptOut},
		{"x-internal-org-is-internal", m.Internal},
		{"x-internal-org-is-labs-enabled", m.IsLabsEnabled},
		{"x-internal-org-is-observability-disabled", m.IsObservabilityDisabled},
		{"x-internal-org-is-no-log", m.NoLog},
	}
	headers := map[string]string{}
	for _, flag := range flags {
		if flag.value != nil {
			headers[flag.name] = fmt.Sprint(*flag.value)
		}
	}
	return headers
}

// VibeTrainingHeader is the Vibe training flag for this customer and user: off when either turned it off (Python
// vibe_training_header).
func (m CustomerMetadata) VibeTrainingHeader(userOptedOutOfVibe bool) map[string]string {
	vibe := (m.CaptureTrainingDataVibe == nil || *m.CaptureTrainingDataVibe) && !userOptedOutOfVibe
	return map[string]string{"x-internal-capture-training-data-vibe": fmt.Sprint(vibe)}
}

// WithHigherBand is headers with band as the gateway band when it is higher than theirs (Python with_higher_band).
// A blocked customer's "pending" is never lifted, nor is a call lifted to "godmode".
func WithHigherBand(headers map[string]string, band string) map[string]string {
	out := make(map[string]string, len(headers)+1)
	for key, value := range headers {
		out[key] = value
	}
	current, ok := headers[OrgTierHeader]
	if !ok {
		current = DefaultOrgTier
	}
	if band == "" || band == "godmode" || current == "pending" || slices.Index(OrgTiers, current) >= slices.Index(OrgTiers, band) {
		return out
	}
	out[OrgTierHeader] = band
	return out
}

// AlbeSettings is how the worker reaches Albe (Python AppSettings.albe_*).
type AlbeSettings struct {
	// APIURL is Albe's root; "" for http://albe.
	APIURL string
	// InternalServiceName names this worker to Albe; required.
	InternalServiceName string
	// HTTPClient sends the reads; nil for a client with a 5-second timeout.
	HTTPClient *http.Client
	// RecordOrgTier records each resolution outcome (Python runtime_metrics.record_completion_org_tier); nil for
	// none.
	RecordOrgTier func(outcome, band string)
	// Logger receives the warnings; nil for the default slog logger.
	Logger *slog.Logger
}

// AlbeSettingsFromEnv reads the Albe settings from the environment getenv reads, or the process's when nil.
func AlbeSettingsFromEnv(getenv func(string) string) AlbeSettings {
	if getenv == nil {
		getenv = os.Getenv
	}
	url := getenv(AlbeAPIURLEnv)
	if url == "" {
		url = getenv(AlbeAPIURLFallbackEnv)
	}
	return AlbeSettings{APIURL: url, InternalServiceName: getenv(AlbeInternalServiceNameEnv)}
}

func (s AlbeSettings) root() string {
	url := s.APIURL
	if url == "" {
		url = defaultAlbeAPIURL
	}
	return strings.TrimRight(url, "/")
}

func (s AlbeSettings) client() *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (s AlbeSettings) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s AlbeSettings) record(outcome, band string) {
	if s.RecordOrgTier != nil {
		s.RecordOrgTier(outcome, band)
	}
}

// callerHeaders is the header that tells Albe which service calls it (Python albe_caller_headers).
func (s AlbeSettings) callerHeaders() (http.Header, error) {
	if s.InternalServiceName == "" {
		return nil, errors.New(AlbeInternalServiceNameMissing)
	}
	return http.Header{"X-Internal-Service": []string{s.InternalServiceName}}, nil
}

// albeStatusError is an Albe answer with an error status (Python httpx.HTTPStatusError).
type albeStatusError struct{ status int }

func (e *albeStatusError) Error() string {
	return fmt.Sprintf("the identity service answered %d", e.status)
}

// albeRecordError is an Albe record this worker cannot read (Python pydantic.ValidationError).
type albeRecordError struct{ err error }

func (e *albeRecordError) Error() string {
	return "the identity service's record is not readable: " + e.err.Error()
}

// FetchCustomerCompletionHeaders is one attempt of the customer's completion headers: compliance flags, the Vibe
// training flag, and the gateway band (Python fetch_customer_completion_headers). An answer no retry changes comes
// back as a non-retryable *temporal.ApplicationError.
func FetchCustomerCompletionHeaders(ctx context.Context, settings AlbeSettings, customerID, userID string) (map[string]string, error) {
	status, body, userOptedOut, err := readCustomerAndUser(ctx, settings, customerID, userID)
	if err == nil && status == http.StatusNotFound {
		settings.record("missing", "")
		if userOptedOut == nil {
			return map[string]string{}, nil
		}
		return CustomerMetadata{}.VibeTrainingHeader(*userOptedOut), nil
	}
	var metadata albeCustomerMetadata
	if err == nil && (status < 200 || status >= 300) {
		err = &albeStatusError{status: status}
	}
	if err == nil {
		err = metadata.read(body)
	}
	if err != nil {
		settings.record("error", "")
		if answeredForGood(err) {
			return nil, temporal.NewApplicationErrorWithOptions(
				"The identity service refused the customer's completion headers: "+err.Error(), "",
				temporal.ApplicationErrorOptions{NonRetryable: true})
		}
		return nil, err
	}
	headers := metadata.CustomerHeaders()
	if userOptedOut != nil {
		for key, value := range metadata.VibeTrainingHeader(*userOptedOut) {
			headers[key] = value
		}
	}
	if metadata.Tier == nil {
		settings.record("missing", "")
		return headers, nil
	}
	if slices.Contains(OrgTiers, *metadata.Tier) {
		headers[OrgTierHeader] = *metadata.Tier
		settings.record("resolved", *metadata.Tier)
		return headers, nil
	}
	settings.record("unknown", "")
	settings.logger().Warn("customer_org_tier_unknown", "customer_id", customerID, "tier", *metadata.Tier)
	return headers, nil
}

// ReadCustomerCompletionHeaders reads the headers with the fetch activity's retries: up to three attempts, none
// after an answer no retry changes.
func ReadCustomerCompletionHeaders(ctx context.Context, settings AlbeSettings, customerID, userID string) (map[string]string, error) {
	var err error
	for range customerHeadersAttempts {
		var headers map[string]string
		headers, err = FetchCustomerCompletionHeaders(ctx, settings, customerID, userID)
		if err == nil {
			return headers, nil
		}
		var app *temporal.ApplicationError
		if errors.As(err, &app) && app.NonRetryable() || ctx.Err() != nil {
			return nil, err
		}
	}
	return nil, err
}

// answeredForGood reports whether Albe's answer cannot change on a retry (Python _answered_for_good).
func answeredForGood(err error) bool {
	var record *albeRecordError
	if errors.As(err, &record) {
		return true
	}
	var status *albeStatusError
	if !errors.As(err, &status) {
		return false
	}
	return status.status >= 400 && status.status < 500 && status.status != http.StatusRequestTimeout &&
		status.status != http.StatusTooManyRequests
}

func readCustomerAndUser(ctx context.Context, settings AlbeSettings, customerID, userID string) (int, []byte, *bool, error) {
	headers, err := settings.callerHeaders()
	if err != nil {
		return 0, nil, nil, err
	}
	var wait sync.WaitGroup
	var optedOut *bool
	if userID != "" {
		wait.Add(1)
		go func() {
			defer wait.Done()
			value := ReadUserVibeOptOut(ctx, settings, customerID, userID)
			optedOut = &value
		}()
	}
	status, body, err := albeGet(ctx, settings, settings.root()+"/internal/customer-metadata/"+customerID, headers)
	wait.Wait()
	return status, body, optedOut, err
}

func albeGet(ctx context.Context, settings AlbeSettings, url string, headers http.Header) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header = headers.Clone()
	response, err := settings.client().Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

// ReadUserVibeOptOut reports whether the user turned Vibe training off (Python read_user_vibe_opt_out). When Albe
// fails, the user counts as opted out.
func ReadUserVibeOptOut(ctx context.Context, settings AlbeSettings, customerID, userID string) bool {
	headers, err := settings.callerHeaders()
	if err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, userReadDeadline)
	defer cancel()
	status, body, err := albeGet(ctx, settings, settings.root()+"/internal/customer-user-metadata/"+customerID+"/"+userID, headers)
	if err == nil && status == http.StatusNotFound {
		// Most users have no record: they keep the customer's choice.
		return false
	}
	if err == nil && (status < 200 || status >= 300) {
		err = &albeStatusError{status: status}
	}
	var user struct {
		CaptureTrainingDataVibe *bool `json:"capture_training_data_vibe"`
	}
	if err == nil {
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(body, &fields); err == nil {
			user.CaptureTrainingDataVibe, err = laxBool(fields["capture_training_data_vibe"])
		}
	}
	if err != nil {
		settings.logger().Warn("The identity service did not return the user's metadata: training-data use stays off",
			"customer_id", customerID, "error", err.Error())
		return true
	}
	return user.CaptureTrainingDataVibe != nil && !*user.CaptureTrainingDataVibe
}

// albeCustomerMetadata is Albe's record as the worker reads it (Python _CustomerMetadata): no_log is a strict bool,
// the other flags take Pydantic's lax booleans, and tier is any string.
type albeCustomerMetadata struct {
	CustomerMetadata
	Tier *string
}

func (m *albeCustomerMetadata) read(body []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return &albeRecordError{err: err}
	}
	lax := []struct {
		name   string
		target **bool
	}{
		{"capture_training_data_opt_in", &m.CaptureTrainingDataOptIn},
		{"capture_training_data_opt_out", &m.CaptureTrainingDataOptOut},
		{"capture_training_data_vibe", &m.CaptureTrainingDataVibe},
		{"internal", &m.Internal},
		{"is_labs_enabled", &m.IsLabsEnabled},
		{"is_observability_disabled", &m.IsObservabilityDisabled},
	}
	for _, field := range lax {
		value, err := laxBool(fields[field.name])
		if err != nil {
			return &albeRecordError{err: fmt.Errorf("%s: %w", field.name, err)}
		}
		*field.target = value
	}
	if raw, ok := fields["no_log"]; ok && string(raw) != "null" {
		var strict bool
		if err := json.Unmarshal(raw, &strict); err != nil {
			return &albeRecordError{err: fmt.Errorf("no_log: %w", err)}
		}
		m.NoLog = &strict
	}
	if raw, ok := fields["tier"]; ok && string(raw) != "null" {
		var tier string
		if err := json.Unmarshal(raw, &tier); err != nil {
			return &albeRecordError{err: fmt.Errorf("tier: %w", err)}
		}
		m.Tier = &tier
	}
	return nil
}

// laxBool reads a boolean as Pydantic's lax mode does: true/false, 0/1, and the strings it accepts.
func laxBool(raw json.RawMessage) (*bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	switch v := value.(type) {
	case bool:
		return &v, nil
	case float64:
		if v == 0 || v == 1 {
			return boolPtr(v == 1), nil
		}
	case string:
		switch strings.ToLower(v) {
		case "1", "on", "t", "true", "y", "yes":
			return boolPtr(true), nil
		case "0", "off", "f", "false", "n", "no":
			return boolPtr(false), nil
		}
	}
	return nil, fmt.Errorf("not a valid boolean: %s", string(raw))
}

// CompletionHeadersReader reads the caller's completion headers for each model call of a Session run (Python
// CompletionHeadersReader). A Turn start can Prefetch: the Turn's first model call then takes that read when it
// comes within PrefetchedHeadersMaxAge, for the same customer and user. Any other call reads again.
type CompletionHeadersReader struct {
	mu         sync.Mutex
	prefetched *prefetchedRead
	// Read reads the headers; nil for ReadCustomerCompletionHeaders with the environment's Albe settings.
	Read func(ctx context.Context, customerID, userID string) (map[string]string, error)
	// Now is the clock; nil for time.Now.
	Now func() time.Time
}

type prefetchedRead struct {
	customerID, userID string
	startedAt          time.Time
	done               chan struct{}
	headers            map[string]string
	err                error
	cancel             context.CancelFunc
}

func (r *CompletionHeadersReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *CompletionHeadersReader) read(ctx context.Context, customerID, userID string) (map[string]string, error) {
	if r.Read != nil {
		return r.Read(ctx, customerID, userID)
	}
	return ReadCustomerCompletionHeaders(ctx, AlbeSettingsFromEnv(nil), customerID, userID)
}

// Headers are the customer's current completion headers for userID, for one model call.
func (r *CompletionHeadersReader) Headers(ctx context.Context, customerID, userID string) (map[string]string, error) {
	r.mu.Lock()
	prefetched := r.prefetched
	r.prefetched = nil
	r.mu.Unlock()
	if prefetched != nil && prefetched.customerID == customerID && prefetched.userID == userID &&
		r.now().Sub(prefetched.startedAt) < PrefetchedHeadersMaxAge {
		select {
		case <-prefetched.done:
		case <-ctx.Done():
			prefetched.cancel()
			return nil, ctx.Err()
		}
		if prefetched.err != nil {
			return nil, prefetched.err
		}
		out := make(map[string]string, len(prefetched.headers))
		for key, value := range prefetched.headers {
			out[key] = value
		}
		return out, nil
	}
	if prefetched != nil {
		prefetched.cancel()
	}
	return r.read(ctx, customerID, userID)
}

// Prefetch starts the read for the model call a Turn start is about to make, in place of any earlier prefetch.
func (r *CompletionHeadersReader) Prefetch(customerID, userID string) {
	ctx, cancel := context.WithCancel(context.Background())
	read := &prefetchedRead{customerID: customerID, userID: userID, startedAt: r.now(), done: make(chan struct{}),
		cancel: cancel}
	r.mu.Lock()
	if r.prefetched != nil {
		r.prefetched.cancel()
	}
	r.prefetched = read
	r.mu.Unlock()
	go func() {
		defer close(read.done)
		read.headers, read.err = r.read(ctx, customerID, userID)
	}()
}
