// Package pluginanswer is the host's side of one
// PlatformService.ExecuteStream call after its open frame, for whoever
// drives one (the gateway for a request, the account module for a test):
// reading the plugin's frames within the administrator's idle limit,
// feeding the plugin the upstream's answer, and the plugin's answer as a
// stream of bytes. It decides nothing: what a frame means for the attempt
// is its driver's.
package pluginanswer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

// MaxFrame is the most bytes of the upstream's answer one frame carries
// (platform.proto).
const MaxFrame = 32 << 10

// ErrIdle ends the call of a plugin that sent no frame for the
// administrator's plugin_answer_idle_timeout_ms.
var ErrIdle = errors.New("the plugin sent nothing for plugin_answer_idle_timeout_ms")

// Error is the failure of the plugin writing an answer: its stream broke,
// or it sent a frame the contract does not allow there. It is never the
// account's failure.
type Error struct{ Err error }

func (e *Error) Error() string { return "plugin answer: " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// OutOfOrder is the Error of frame f arriving where the contract has none
// of its kind.
func OutOfOrder(f *pluginv1.ExecPluginFrame, where string) error {
	kind := strings.TrimPrefix(fmt.Sprintf("%T", f.GetKind()), "*pluginv1.ExecPluginFrame_")
	return &Error{Err: fmt.Errorf("frame %s %s", strings.ToLower(kind), where)}
}

// Session is one ExecuteStream call. Recv and Read belong to one goroutine,
// Feed to another.
type Session struct {
	stream core.AnswerStream
	// ctx is the plugin's call; cancel ends it, with the cause.
	ctx    context.Context
	cancel context.CancelCauseFunc
	idle   time.Duration

	// The plugin's answer as Read gives it: the rest of the frame being
	// read, the frame that ended the answer, or why it broke.
	rest []byte
	done *pluginv1.ExecDone
	err  error
}

// New is the session of stream, whose call runs under ctx and is ended by
// cancel. idle is the longest the plugin may send no frame while the host
// waits for its next one; 0 is no limit.
func New(ctx context.Context, cancel context.CancelCauseFunc, stream core.AnswerStream, idle time.Duration) *Session {
	return &Session{stream: stream, ctx: ctx, cancel: cancel, idle: idle}
}

// Recv is the plugin's next frame, within the idle limit. The timer runs
// only while the host waits for the plugin, so a slow reader of the answer
// is not counted as a silent plugin. Every error is an *Error, of the cause
// that ended the call when there is one.
func (s *Session) Recv() (*pluginv1.ExecPluginFrame, error) {
	if s.idle > 0 {
		defer time.AfterFunc(s.idle, func() { s.cancel(ErrIdle) }).Stop()
	}
	f, err := s.stream.Recv()
	if err == nil {
		return f, nil
	}
	if cause := context.Cause(s.ctx); cause != nil {
		err = cause
	}
	return nil, &Error{Err: err}
}

// Cancel sends the plugin a cancel frame. It waits for the frames before
// it, so a caller that must not be held up runs it on a goroutine.
func (s *Session) Cancel(reason pluginv1.ExecCancel_Reason, keepReading bool) {
	_ = s.stream.Send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_Cancel{
		Cancel: &pluginv1.ExecCancel{Reason: reason, KeepReading: keepReading}}})
}

// Feed sends the plugin the upstream's side of the exchange: accepted, the
// head, the body as it is read, at most MaxFrame a frame, and its end. resp
// is nil for an exchange that failed in transport before an answer
// (transportErr); why names a read error of the body. No frame is taken
// from the upstream before the plugin took the one before: the stream's
// flow control is the only buffer. It returns when the answer ended or
// either side was cut, and does not close the body.
func (s *Session) Feed(resp *http.Response, transportErr string, why func(error) string) {
	send := func(f *pluginv1.ExecHostFrame) bool { return s.stream.Send(f) == nil }
	if !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_Accepted{Accepted: &pluginv1.UpstreamAccepted{}}}) {
		return
	}
	end := &pluginv1.UpstreamEnd{TransportError: transportErr}
	if resp != nil {
		if !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamHead{UpstreamHead: &pluginv1.UpstreamHead{
			Status: int32(resp.StatusCode), Headers: execfetch.FirstHeaderValues(resp.Header)}}}) {
			return
		}
		buf := make([]byte, MaxFrame)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				end.BytesRead += int64(n)
				if !send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamData{UpstreamData: buf[:n]}}) {
					return
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				end.TransportError = why(err)
				break
			}
		}
	}
	send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_UpstreamEnd{UpstreamEnd: end}})
}

// Read is the body of the plugin's answer, from after its head: the data
// frames up to done (io.EOF). Any other end is an *Error.
func (s *Session) Read(p []byte) (int, error) {
	for len(s.rest) == 0 {
		switch {
		case s.done != nil:
			return 0, io.EOF
		case s.err != nil:
			return 0, s.err
		}
		f, err := s.Recv()
		if err != nil {
			s.err = err
			continue
		}
		switch k := f.GetKind().(type) {
		case *pluginv1.ExecPluginFrame_Data:
			s.rest = k.Data
		case *pluginv1.ExecPluginFrame_Done:
			if s.done = k.Done; s.done == nil {
				s.done = &pluginv1.ExecDone{}
			}
		default:
			s.err = OutOfOrder(f, "after the head of its answer")
		}
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

// Close is the answer body's; the call ends with its driver.
func (s *Session) Close() error { return nil }

// Done is the frame that ended the answer, nil while Read has not met it.
func (s *Session) Done() *pluginv1.ExecDone { return s.done }

// Err is why the plugin's answer broke, nil while it has not.
func (s *Session) Err() error { return s.err }
