package convert

import (
	"context"
	"errors"
	"time"
)

// The time a plugin's converter is given (RemoteConfig.CallTimeout, the
// administrators' converter_call_timeout_ms; 0 is no limit). A unary call
// has it as a whole (limited). A reply's stream has it each time the core
// waits for the plugin: to take a frame, and to give the next one, be it
// output or the ack of what it was sent (streamLimit). The limit is read at
// every wait, so a change of the setting holds for the calls under way.
//
// A converter that takes longer failed (errCallTimeout): the call or the
// stream is cancelled, and the failure is the converter's as any other.

// errCallTimeout is the failure of a converter that took longer than it is
// given.
var errCallTimeout = errors.New("the converter did not answer within converter_call_timeout_ms")

// callTimeout is the time a call under ctx is given, 0 for no limit.
func (r *remote) callTimeout(ctx context.Context) time.Duration {
	if r.CallTimeout == nil {
		return 0
	}
	return r.CallTimeout(ctx)
}

// limited is ctx for one unary call: it ends when the call's time is up.
func (r *remote) limited(ctx context.Context) (context.Context, context.CancelFunc) {
	if d := r.callTimeout(ctx); d > 0 {
		return context.WithTimeoutCause(ctx, d, errCallTimeout)
	}
	return ctx, func() {}
}

// overdue is err of a call under ctx, as errCallTimeout when the call's
// time ran out.
func overdue(ctx context.Context, err error) error {
	if context.Cause(ctx) == errCallTimeout {
		return errCallTimeout
	}
	return err
}

// streamLimit is the context of one reply stream of a converter, and the
// limit of its waits.
type streamLimit struct {
	r      *remote
	ctx    context.Context
	cancel context.CancelCauseFunc
}

// open returns the context of r's stream of a reply converted under ctx.
func (l *streamLimit) open(r *remote, ctx context.Context) context.Context {
	l.r = r
	l.ctx, l.cancel = context.WithCancelCause(ctx)
	return l.ctx
}

// wait starts one wait for the plugin and returns what ends it: a wait
// that outlasts the limit cancels the stream.
func (l *streamLimit) wait() (done func()) {
	d := l.r.callTimeout(l.ctx)
	if d <= 0 {
		return func() {}
	}
	t := time.AfterFunc(d, func() { l.cancel(errCallTimeout) })
	return func() { t.Stop() }
}

// end releases the stream.
func (l *streamLimit) end() {
	if l.cancel != nil {
		l.cancel(nil)
	}
}

// fail ends the stream that failed with err, and returns why it did.
func (l *streamLimit) fail(err error) error {
	if l.cancel == nil {
		return err
	}
	l.cancel(nil)
	return overdue(l.ctx, err)
}

// sent gives the plugin one frame within the limit.
func sent[T any](l *streamLimit, send func(T) error, frame T) error {
	defer l.wait()()
	return send(frame)
}

// awaited takes the plugin's next frame within the limit.
func awaited[T any](l *streamLimit, recv func() (T, error)) (T, error) {
	defer l.wait()()
	return recv()
}
