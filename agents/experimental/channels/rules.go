package channels

import (
	"regexp"

	jmespath "github.com/jmespath/go-jmespath"
)

// Session rules (Python rules.py): which session each event of an inbound reaches. The control plane applies the
// rule before any agent code runs. A rule compiles to the generic session entry of the registration.

// Key is a value of the event that names a session: a jmespath expression on the event (Python Key). The control
// plane evaluates it on the provider's body, with event_type at its top level. An event whose key is null reaches
// no session.
type Key struct {
	// Expression is the jmespath expression.
	Expression string
}

// KeyOf is the session key that expression, a jmespath expression on the event, evaluates to (Python key()).
// channels.Per(channels.KeyOf("repository.full_name")) gives one session per repository.
func KeyOf(expression string) Key { return Key{Expression: expression} }

// SessionRule is which session an inbound's events reach: Per, NewSession or ThisSession (Python SessionRule).
type SessionRule interface {
	sessionRule()
	// Rule is the wire "rule" tag: "per", "new_session" or "session".
	Rule() string
}

// PerSession is one session per value of Key (Python PerSession). Build it with Per().
type PerSession struct {
	// Key is the value that names the session.
	Key Key
	// Create is whether an event whose value no session holds starts one, or is dropped.
	Create bool
}

// NewSession is a new session for every event (Python NewSession). Build it with NewSessionRule().
type NewSession struct{}

// ThisSession is the session that added the inbound (Python ThisSession). Build it with ThisSessionRule().
type ThisSession struct{}

func (PerSession) sessionRule()  {}
func (NewSession) sessionRule()  {}
func (ThisSession) sessionRule() {}

// Rule is "per".
func (PerSession) Rule() string { return "per" }

// Rule is "new_session".
func (NewSession) Rule() string { return "new_session" }

// Rule is "session".
func (ThisSession) Rule() string { return "session" }

// Per returns one session per value of key (Python per()). The first event with a new value starts a session, and
// later events with the same value reach it. An event for a session that has ended starts a new one. With
// create=false, an event reaches the session that already holds its value, and is dropped when none does.
func Per(key Key, create bool) PerSession { return PerSession{Key: key, Create: create} }

// NewSessionRule returns a rule that gives a new session to every event (Python new_session()).
func NewSessionRule() NewSession { return NewSession{} }

// ThisSessionRule returns the rule of an inbound a session adds: the session that added the inbound (Python
// this_session()). Every event reaches it, and none starts a session. Agent(channels=...) refuses it.
func ThisSessionRule() ThisSession { return ThisSession{} }

// checkExpression returns an error with jmespath's message when expression does not parse, or when it holds a NUL
// character, which the controller cannot store (Python check_expression).
func checkExpression(expression string) error {
	if expression == "" {
		return &invalidExpressionError{expression: expression, problem: "String should have at least 1 character"}
	}
	if nulPattern.MatchString(expression) {
		return &invalidExpressionError{expression: expression, problem: "it holds a NUL character"}
	}
	if _, err := jmespath.Compile(expression); err != nil {
		return &invalidExpressionError{expression: expression, problem: err.Error()}
	}
	return nil
}

var nulPattern = regexp.MustCompile("\x00")

// invalidExpressionError is the ValueError Python raises for a jmespath expression that does not parse.
type invalidExpressionError struct {
	expression string
	problem    string
}

func (e *invalidExpressionError) Error() string {
	return "Invalid jmespath expression " + pyRepr(e.expression) + ": " + e.problem
}

// pyRepr is Python's repr of a string, for messages that quote one.
func pyRepr(value string) string {
	out := []byte{'\''}
	for _, r := range value {
		switch r {
		case '\'':
			out = append(out, '\'', '\\', '\'', '\'')
		case '\\':
			out = append(out, '\\', '\\')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			out = append(out, string(r)...)
		}
	}
	return string(append(out, '\''))
}
