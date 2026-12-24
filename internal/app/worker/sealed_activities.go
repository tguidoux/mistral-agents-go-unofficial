package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// This file mirrors Python mistralai.vibe.harness.runtime.hosts.workflows.content_encryption's sealable activities:
// in an encrypted Session, the Workflow calls each content-carrying activity under its sealed name
// ("<name>_sealed"), with every argument and the result wrapped as an EncryptedValue of its JSON (_seal, compact over
// 64 KiB), so the payload codec seals them; a failure travels sealed too, under a fixed readable message. A worker
// with the key refuses the plain form of those activities (refuse_plain_activity_payloads).

// EncryptedErrorText is the readable text of what an encrypted Session keeps sealed (Python ENCRYPTED_ERROR_TEXT).
const EncryptedErrorText = "The text is not shown, because the Session is encrypted."

// sealedActivityName is the name of an activity's sealed form (Python _sealed_activity_name).
func sealedActivityName(name string) string { return name + "_sealed" }

// sealedFailure is a failure's message and details, sealed (Python _SealedFailure).
type sealedFailure struct {
	Message string `json:"message"`
	Details []any  `json:"details"`
}

// sealedValue wraps value's JSON for the codec (Python _seal): compact once it reaches 64 KiB.
func sealedValue(value any) (map[string]any, error) {
	return SealCompactForCodec(value)
}

// openSealedValue reads a sealed argument or result into out (Python _open).
func openSealedValue(sealed map[string]any, out any) error {
	data, err := openCompactRaw(sealed)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// sealedActivity is the sealed form of fn, an activity func(ctx, args...) (result, error) or func(ctx, args...) error
// (Python sealable_activity's run_sealed): it opens each argument, runs fn and seals its result, or its failure.
func sealedActivity(fn any) any {
	value := reflect.ValueOf(fn)
	kind := value.Type()
	in := []reflect.Type{reflect.TypeOf((*context.Context)(nil)).Elem()}
	for i := 1; i < kind.NumIn(); i++ {
		in = append(in, reflect.TypeOf(map[string]any{}))
	}
	hasResult := kind.NumOut() == 2
	out := []reflect.Type{reflect.TypeOf(map[string]any{}), reflect.TypeOf((*error)(nil)).Elem()}
	wrapper := reflect.MakeFunc(reflect.FuncOf(in, out, false), func(args []reflect.Value) []reflect.Value {
		fail := func(err error) []reflect.Value {
			return []reflect.Value{reflect.Zero(out[0]), reflect.ValueOf(sealFailure(err))}
		}
		call := []reflect.Value{args[0]}
		for i := 1; i < kind.NumIn(); i++ {
			sealed, _ := args[i].Interface().(map[string]any)
			target := reflect.New(kind.In(i))
			if err := openSealedValue(sealed, target.Interface()); err != nil {
				return fail(err)
			}
			call = append(call, target.Elem())
		}
		results := value.Call(call)
		if errValue := results[len(results)-1]; !errValue.IsNil() {
			return fail(errValue.Interface().(error))
		}
		var result any
		if hasResult {
			result = results[0].Interface()
		}
		sealed, err := sealedValue(result)
		if err != nil {
			return fail(err)
		}
		return []reflect.Value{reflect.ValueOf(sealed), reflect.Zero(out[1])}
	})
	return wrapper.Interface()
}

// plainActivity is the plain form of fn, refused on a worker with the key, which runs only encrypted Sessions
// (Python run_plain after refuse_plain_activity_payloads).
func plainActivity(fn any, refused bool) any {
	if !refused {
		return fn
	}
	value := reflect.ValueOf(fn)
	kind := value.Type()
	return reflect.MakeFunc(kind, func(args []reflect.Value) []reflect.Value {
		refused := temporal.NewApplicationErrorWithOptions("This worker runs only encrypted Sessions", "",
			temporal.ApplicationErrorOptions{NonRetryable: true})
		results := make([]reflect.Value, kind.NumOut())
		for i := 0; i < kind.NumOut()-1; i++ {
			results[i] = reflect.Zero(kind.Out(i))
		}
		results[len(results)-1] = reflect.ValueOf(&refused).Elem()
		return results
	}).Interface()
}

// registerSealable registers fn under name and its sealed form under name_sealed (Python with_sealed_activities).
// refusePlain refuses the plain form (Python refuse_plain_activity_payloads).
func registerSealable(registry ActivityRegistrar, name string, fn any, refusePlain bool) {
	registry.RegisterActivityWithOptions(plainActivity(fn, refusePlain), activity.RegisterOptions{Name: name})
	registry.RegisterActivityWithOptions(sealedActivity(fn), activity.RegisterOptions{Name: sealedActivityName(name)})
}

// sealFailure is the failure the sealed form raises: the readable fixed text, with the message and details sealed as
// its one detail, and the type, retryability, next retry delay and category kept (Python _sealed_failure).
func sealFailure(err error) error {
	failure := sealedFailure{Message: err.Error(), Details: []any{}}
	errType := fmt.Sprintf("%T", err)
	options := temporal.ApplicationErrorOptions{}
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		failure.Message, errType = app.Message(), app.Type()
		options.NonRetryable, options.NextRetryDelay, options.Category = app.NonRetryable(), app.NextRetryDelay(), app.Category()
		failure.Details = errorDetails(app)
	} else {
		errType = goErrorTypeName(err)
	}
	sealed, sealErr := sealedValue(failure)
	if sealErr != nil {
		sealed, _ = sealedValue(sealedFailure{Message: EncryptedErrorText, Details: []any{}})
	}
	options.Details = []any{sealed}
	return temporal.NewApplicationErrorWithOptions(EncryptedErrorText, errType, options)
}

// goErrorTypeName is a Go error's type name as Temporal reports it (the name of its type without the pointer).
func goErrorTypeName(err error) string {
	kind := reflect.TypeOf(err)
	for kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	return kind.Name()
}

// openedFailure is the activity error with its sealed failure opened (Python _opened_failure): a failure that is
// not sealed comes back as it is.
func openedFailure(err error) error {
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Message() != EncryptedErrorText || !app.HasDetails() {
		return err
	}
	details := errorDetails(app)
	if len(details) == 0 {
		return err
	}
	encoded, encodeErr := json.Marshal(details[0])
	var sealed map[string]any
	if encodeErr != nil || json.Unmarshal(encoded, &sealed) != nil || sealed["field_type"] != encryptedFieldType {
		return err
	}
	var failure sealedFailure
	if openSealedValue(sealed, &failure) != nil {
		return err
	}
	return &openedActivityError{cause: temporal.NewApplicationErrorWithOptions(failure.Message, app.Type(),
		temporal.ApplicationErrorOptions{NonRetryable: app.NonRetryable(), NextRetryDelay: app.NextRetryDelay(),
			Category: app.Category(), Details: failure.Details, Cause: err})}
}

// openedActivityError is a failed activity of an encrypted Session, with its failure opened.
type openedActivityError struct{ cause error }

func (e *openedActivityError) Error() string { return e.cause.Error() }
func (e *openedActivityError) Unwrap() error { return e.cause }

// sealedFuture is a sealed activity's future, which reads its sealed result as the plain one.
type sealedFuture struct {
	workflow.Future
}

// addFuture adds future to selector: a sealed future through the activity's own future, which the selector can wait
// on (it accepts only the SDK's futures); its callback then reads the wrapper.
func addFuture(selector workflow.Selector, future workflow.Future, callback func(workflow.Future)) {
	if sealed, ok := future.(sealedFuture); ok {
		selector.AddFuture(sealed.Future, func(workflow.Future) { callback(sealed) })
		return
	}
	selector.AddFuture(future, callback)
}

// Get opens the sealed result into valuePtr, or returns the opened failure.
func (f sealedFuture) Get(ctx workflow.Context, valuePtr any) error {
	var sealed map[string]any
	if err := f.Future.Get(ctx, &sealed); err != nil {
		return openedFailure(err)
	}
	if valuePtr == nil || sealed == nil {
		return nil
	}
	if err := openSealedValue(sealed, valuePtr); err != nil {
		// A sealed result that does not open is a Workflow bug, not the activity's failure (Python
		// NondeterminismError).
		return temporal.NewApplicationErrorWithOptions(EncryptedErrorText, "NondeterminismError",
			temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	return nil
}

// executeSealable runs a sealable activity: plain in a plain Session, sealed in an encrypted one (Python
// sealable_activity's call). A sealed activity's arguments are each wrapped for the codec.
func executeSealable(ctx workflow.Context, sealed bool, name string, args ...any) workflow.Future {
	if !sealed {
		return workflow.ExecuteActivity(ctx, name, args...)
	}
	wrapped := make([]any, len(args))
	for i, arg := range args {
		value, err := sealedValue(arg)
		if err != nil {
			future, settable := workflow.NewFuture(ctx)
			settable.SetError(err)
			return future
		}
		wrapped[i] = value
	}
	return sealedFuture{Future: workflow.ExecuteActivity(ctx, sealedActivityName(name), wrapped...)}
}

// scheduledArgumentBytes is the size the arguments take once the codec sealed them (Python scheduled_argument_bytes):
// the JSON of each, plus the growth of each sealed value's base64 ciphertext when sealed.
func scheduledArgumentBytes(sealed bool, args ...any) int {
	total := 0
	for _, arg := range args {
		if !sealed {
			encoded, _ := json.Marshal(arg)
			total += len(encoded)
			continue
		}
		value, err := sealedValue(arg)
		if err != nil {
			continue
		}
		encoded, _ := json.Marshal(value)
		data, _ := value["data"].(string)
		total += len(encoded) + encryptedGrowth(data)
	}
	return total
}

// encryptedGrowth is how much an EncryptedValue's data grows once sealed: base64 of nonce, ciphertext and tag
// (Python _encrypted_growth).
func encryptedGrowth(text string) int {
	size := len(text)
	return 4*((size+12+16+2)/3) - size
}

// errorDetails are an application error's details, read one more at a time until there are none left: an error made
// here holds Go values, one received holds payloads, and both read into a pointer to any each.
func errorDetails(app *temporal.ApplicationError) []any {
	details := []any{}
	if !app.HasDetails() {
		return details
	}
	for count := 1; count <= 64; count++ {
		values := make([]any, count)
		pointers := make([]any, count)
		for i := range values {
			pointers[i] = &values[i]
		}
		if app.Details(pointers...) != nil {
			break
		}
		details = values
	}
	return details
}
