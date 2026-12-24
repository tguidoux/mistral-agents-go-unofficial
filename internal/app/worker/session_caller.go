package worker

import (
	"context"
	"net/http"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.shared_worker_caller's SessionCaller: Albe's records
// of a shared worker Session's caller, and the headers its Session starts with.

// SessionCaller is a Session's caller and Albe's records of its customer and user (Python SessionCaller).
type SessionCaller struct {
	Caller   sessionworkflow.Principal
	Customer CustomerMetadata
	// CustomerRecordFound says Albe has the customer's record; nil infers it from Customer.
	CustomerRecordFound *bool
	UserOptedOutOfVibe  bool
}

// SessionStartHeaders are the Vibe training flag, and the cautious customer flags when Albe could not give the
// customer's record (Python session_start_headers).
func (c SessionCaller) SessionStartHeaders() map[string]string {
	headers := c.Customer.VibeTrainingHeader(c.UserOptedOutOfVibe)
	found := c.CustomerRecordFound
	if found == nil {
		known := !c.Customer.Equal(UnknownCustomer)
		found = &known
	}
	if *found {
		return headers
	}
	out := UnknownCustomer.CustomerHeaders()
	for key, value := range headers {
		out[key] = value
	}
	return out
}

// ReadSessionCaller reads Albe's records of principal's customer and user (Python read_session_caller, after the
// caller was read): a customer Albe has no record of, or cannot give, is the cautious UnknownCustomer.
func ReadSessionCaller(ctx context.Context, settings AlbeSettings, principal sessionworkflow.Principal) SessionCaller {
	customer, found := ReadCustomerMetadata(ctx, settings, principal.CustomerID)
	optedOut := false
	if principal.UserID != "" {
		optedOut = ReadUserVibeOptOut(ctx, settings, principal.CustomerID, principal.UserID)
	}
	return SessionCaller{Caller: principal, Customer: customer, CustomerRecordFound: &found, UserOptedOutOfVibe: optedOut}
}

// ReadCustomerMetadata reads the customer's metadata from Albe (Python read_customer_metadata): when Albe fails or
// has no record, it is UnknownCustomer, and found is false.
func ReadCustomerMetadata(ctx context.Context, settings AlbeSettings, customerID string) (CustomerMetadata, bool) {
	headers, err := settings.callerHeaders()
	if err != nil {
		return UnknownCustomer, false
	}
	status, body, err := albeGet(ctx, settings, settings.root()+"/internal/customer-metadata/"+customerID, headers)
	if err == nil && status == http.StatusNotFound {
		settings.logger().Warn("The identity service has no record of the customer: training-data use stays off "+
			"for the Session", "customer_id", customerID)
		return UnknownCustomer, false
	}
	var metadata albeCustomerMetadata
	if err == nil && (status < 200 || status >= 300) {
		err = &albeStatusError{status: status}
	}
	if err == nil {
		err = metadata.read(body)
	}
	if err != nil {
		settings.logger().Warn("The identity service did not return the customer metadata: training-data use stays "+
			"off for the Session", "customer_id", customerID)
		return UnknownCustomer, false
	}
	return metadata.CustomerMetadata, true
}

// Equal reports whether m and other hold the same flags (Python model equality).
func (m CustomerMetadata) Equal(other CustomerMetadata) bool {
	same := func(a, b *bool) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	return same(m.CaptureTrainingDataOptIn, other.CaptureTrainingDataOptIn) &&
		same(m.CaptureTrainingDataOptOut, other.CaptureTrainingDataOptOut) &&
		same(m.CaptureTrainingDataVibe, other.CaptureTrainingDataVibe) && same(m.Internal, other.Internal) &&
		same(m.IsLabsEnabled, other.IsLabsEnabled) && same(m.IsObservabilityDisabled, other.IsObservabilityDisabled) &&
		same(m.NoLog, other.NoLog)
}
