// Package remote is the transport for deployment-backed sessions (Python vibe_agents.sdk.transport.remote): it
// adapts the Agents control plane to the agents.Transport seam, so Session and Turn work the same on a deployed
// agent as in-process.
//
// It keeps a projection of the Session v1 event stream (projection_v1), names each relayed event with an id of
// its own (event_ids), retries idempotent commands within an outcome budget, reconnects a dropped event stream
// for a bounded time, and seals the content of an encrypted session.
package remote

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// Event ids of the transport (Python event_ids). An id names its session, "vibe-agents:<session id>:<position>",
// so another session's reader refuses it.
const (
	cursorPrefix         = "vibe-agents:"
	emptyPosition        = "none"
	localPrefix          = "local:"
	reconciledTurnMarker = "~turn"
)

// EmptyCursor is the position before a session's first event, as an id without a session id gave it.
const EmptyCursor = cursorPrefix + "none"

func encodeBase64URL(value string) string {
	return strings.TrimRight(base64.RawURLEncoding.EncodeToString([]byte(value)), "=")
}

func decodeBase64URL(value string) (string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

// EncodeEventID names the event at productCursor of sessionID, or one of the sub-events a frame yields.
func EncodeEventID(sessionID, productCursor string, subeventIndex int) string {
	suffix := ""
	if subeventIndex >= 0 {
		suffix = fmt.Sprintf(".%d", subeventIndex)
	}
	return fmt.Sprintf("%s%s:%s%s", cursorPrefix, sessionID, encodeBase64URL(productCursor), suffix)
}

// EncodeReconciledEventID names the index-th Turn termination a terminal product row adds after productCursor.
func EncodeReconciledEventID(sessionID, productCursor string, index int) string {
	return EncodeEventID(sessionID, productCursor, -1) + fmt.Sprintf("%s%d", reconciledTurnMarker, index)
}

// EmptyCursorOf is the position before sessionID's first event.
func EmptyCursorOf(sessionID string) string { return cursorPrefix + sessionID + ":" + emptyPosition }

// splitSession is the session an id names ("" for an id without one) and its position.
func splitSession(eventID, prefix string) (string, string) {
	rest := strings.TrimPrefix(eventID, prefix)
	owner, position, found := strings.Cut(rest, ":")
	if !found {
		return "", rest
	}
	return owner, position
}

// decodeEventID is the product cursor and the sub-index eventID names, and ok false for the session's start.
// An id without a session id, as the transport gave before, is taken as sessionID's.
// DecodeEventID is the product cursor and the sub-index eventID names; start is true for the session's start.
func DecodeEventID(eventID, sessionID string) (productCursor string, subeventIndex int, start bool, err error) {
	if eventID == "" || eventID == EmptyCursor {
		return "", -1, true, nil
	}
	invalid := func() error {
		return agents.NewInvalidCursorError(fmt.Sprintf("after=%s is not an event cursor of session %s: pass a "+
			"cursor this session gave, or after=None", pyRepr(eventID), sessionID), &eventID)
	}
	if !strings.HasPrefix(eventID, cursorPrefix) {
		return "", -1, false, invalid()
	}
	owner, position := splitSession(eventID, cursorPrefix)
	if owner != "" && owner != sessionID {
		return "", -1, false, agents.NewInvalidCursorError(fmt.Sprintf("after=%s is a cursor of session %s, not "+
			"of %s: pass a cursor this session gave, or after=None", pyRepr(eventID), owner, sessionID), &eventID)
	}
	if position == emptyPosition {
		return "", -1, true, nil
	}
	encoded, sub, hasSub := strings.Cut(position, ".")
	if hasSub && !allDigits(sub) {
		return "", -1, false, invalid()
	}
	productCursor, err = decodeBase64URL(encoded)
	if err != nil || productCursor == "" {
		return "", -1, false, invalid()
	}
	if hasSub {
		index := 0
		for _, r := range sub {
			index = index*10 + int(r-'0')
		}
		return productCursor, index, false, nil
	}
	return productCursor, -1, false, nil
}

// splitReconciledEventID separates a reconciled Turn termination's position from the cursor it follows.
// SplitReconciledEventID separates a reconciled Turn termination's position from the cursor it follows.
func SplitReconciledEventID(eventID, sessionID string) (string, int, error) {
	if !strings.Contains(eventID, reconciledTurnMarker) {
		return eventID, -1, nil
	}
	cursor, index, found := strings.Cut(eventID, reconciledTurnMarker)
	if !found || !allDigits(index) {
		return "", -1, agents.NewInvalidCursorError(fmt.Sprintf("after=%s is not an event cursor of session %s: "+
			"pass a cursor this session gave, or after=None", pyRepr(eventID), sessionID), &eventID)
	}
	n := 0
	for _, r := range index {
		n = n*10 + int(r-'0')
	}
	return cursor, n, nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// pyRepr formats s as Python's repr() of a str.
func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
