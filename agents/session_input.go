package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Session inputs mirror vibe_agents.sdk.authoring.session_input: values a session's starter gives, such as the
// repository a turn works on, that tools read without the model passing them.

// SessionInput is a value a session's starter gives (Python agents.SessionInput). Its InputID names it on the wire.
type SessionInput interface {
	InputID() string
}

// SessionInputDeclaration is a session input a tool depends on (Python Annotated[T, agents.Depends()]).
type SessionInputDeclaration struct {
	InputID  string
	TypeName string
	Type     reflect.Type
}

// Depends declares that a tool reads the session input T.
func Depends[T SessionInput]() SessionInputDeclaration {
	var zero T
	t := reflect.TypeFor[T]()
	return SessionInputDeclaration{InputID: zero.InputID(), TypeName: t.String(), Type: t}
}

type sessionInputsKey struct{}

// ContextWithSessionInputs returns ctx carrying the session's inputs by ID, as raw JSON. The runtime gives it to
// each tool and hook call; a test of a tool's function can build one.
func ContextWithSessionInputs(ctx context.Context, inputs map[string]json.RawMessage) context.Context {
	return context.WithValue(ctx, sessionInputsKey{}, inputs)
}

// SessionInputValue reads the session input T that ctx carries.
func SessionInputValue[T SessionInput](ctx context.Context, consumer string) (T, error) {
	var value T
	id := value.InputID()
	if strings.TrimSpace(id) == "" {
		return value, sdkErrorf("Session input class %s must declare a non-empty input_id", reflect.TypeFor[T]())
	}
	inputs, _ := ctx.Value(sessionInputsKey{}).(map[string]json.RawMessage)
	raw, ok := inputs[id]
	if !ok {
		return value, NewSdkError(fmt.Sprintf("%s declares Session input %s that was not delivered", consumer, pyfmt.Repr(id)))
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, NewSdkError(fmt.Sprintf("%s cannot use Session input %s: %v", consumer, pyfmt.Repr(id), err))
	}
	return value, nil
}
