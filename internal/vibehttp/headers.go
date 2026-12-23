// Package vibehttp mirrors the private HTTP helpers the Python SDK shares between its handwritten clients
// (mistralai.vibe_agents._http, user_agent and analytics): a client with bearer authentication, the SDK's
// headers, retries on transient statuses and transport errors, and the typed error an API answer carries.
package vibehttp

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// Version is the release of the Python mistralai-agents SDK this module mirrors.
const Version = "1.2.1"

// ProductPrefix is the start of a User-Agent token that names the Agents SDK.
const ProductPrefix = "mistralai-agents/"

// UserAgent is the product token that identifies Agents SDK callers to the control plane (Python
// mistralai.vibe_agents.user_agent.USER_AGENT).
const UserAgent = ProductPrefix + Version

// MaxVersionLength caps what a caller may write into the version part of a User-Agent.
const MaxVersionLength = 64

// ExcludeFromAnalyticsHeader is the request header that keeps an Agents SDK caller out of the control plane's
// product analytics (Python analytics.EXCLUDE_FROM_ANALYTICS_HEADER).
const ExcludeFromAnalyticsHeader = "X-Mistral-Exclude-From-Analytics"

// ApplicationNameHeader names the application that owns the Sessions a direct caller starts (Python
// _internal.caller_headers.APPLICATION_NAME_HEADER).
const ApplicationNameHeader = "x-internal-application-name"

const (
	defaultGetRetries       = 3
	defaultTransportRetries = 2
	retryBackoffSeconds     = 0.05
	maxRetryDelaySeconds    = 60.0
	defaultTimeoutSeconds   = 30.0
	maxErrorBodyBytes       = 1 << 20
)

var defaultGetRetryStatuses = []int{500, 502, 503, 504}

// A Mistral API key is visible ASCII. The header is refused before the request is written, and the error never
// quotes the key.
var apiKeyCharacters = regexp.MustCompile(`^[\x21-\x7e]+$`)

// HeaderAPIKey returns key without surrounding whitespace, or an error naming name, never the key.
func HeaderAPIKey(key, name string) (string, error) {
	key = strings.TrimSpace(key)
	if !apiKeyCharacters.MatchString(key) {
		return "", fmt.Errorf("%s contains a space, newline, control or non-ASCII character: copy the key again", name)
	}
	return key, nil
}

// ExcludedFromAnalytics reports whether a request asked to be left out of product analytics.
func ExcludedFromAnalytics(headerValue string) bool {
	return headerValue != "" && strings.EqualFold(strings.TrimSpace(headerValue), "true")
}

// SDKVersionFromUserAgent returns the Agents SDK version a request was sent with, or "" when another client
// sent it.
func SDKVersionFromUserAgent(userAgent string) string {
	for _, token := range strings.Fields(userAgent) {
		if !strings.HasPrefix(token, ProductPrefix) {
			continue
		}
		raw := strings.TrimPrefix(token, ProductPrefix)
		if len(raw) > MaxVersionLength || !releaseVersion(raw) {
			return ""
		}
		return raw
	}
	return ""
}

// releaseVersion reports whether s reads as a PEP 440 release segment.
func releaseVersion(s string) bool {
	if s == "" || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r == '.') {
			return false
		}
	}
	return true
}

// TelemetryEnabledEnv names the switch that turns the SDK's product analytics off.
const TelemetryEnabledEnv = "MISTRAL_TELEMETRY_ENABLED"

// TelemetryEnabled reports whether the SDK's product analytics are on. It is read per request, so a caller that
// sets the switch after the process starts is honoured.
func TelemetryEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(TelemetryEnabledEnv))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// ClientHeaders returns the headers every request of the SDK carries: its User-Agent, and the analytics opt-out
// when telemetry is off (Python _client_headers).
func ClientHeaders() http.Header {
	headers := http.Header{}
	headers.Set("User-Agent", UserAgent)
	if !TelemetryEnabled() {
		headers.Set(ExcludeFromAnalyticsHeader, "true")
	}
	return headers
}

// InternalCallerHeaders returns the caller headers for a client's extra headers on a direct call to a Mistral
// service (Python _internal.caller_headers.internal_caller_headers).
func InternalCallerHeaders(customerID, organizationID, workspaceID, userID, originService, applicationName string) http.Header {
	headers := http.Header{}
	headers.Set("x-consumer-custom-id", customerID)
	headers.Set("x-organization-id", organizationID)
	headers.Set("x-workspace-id", workspaceID)
	headers.Set("x-internal-service", originService)
	if userID != "" {
		headers.Set("x-user-id", userID)
	}
	if applicationName != "" {
		headers.Set(ApplicationNameHeader, applicationName)
	}
	return headers
}
