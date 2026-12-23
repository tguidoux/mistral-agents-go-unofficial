package agents

import "context"

// passWatch gives each pass of an event reader its own watch context, cancelled when the next pass starts or the
// reader returns, so the watch of a pass the reader left does not outlive it.
type passWatch struct{ cancel context.CancelFunc }

// next cancels the previous pass's watch and returns the context of this pass's.
func (w *passWatch) next(ctx context.Context) context.Context {
	w.stop()
	var watchCtx context.Context
	watchCtx, w.cancel = context.WithCancel(ctx)
	return watchCtx
}

func (w *passWatch) stop() {
	if w.cancel != nil {
		w.cancel()
	}
}
