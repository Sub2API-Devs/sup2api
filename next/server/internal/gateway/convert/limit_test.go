package convert

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The time a plugin's converter is given (limit.go), against a plugin that
// takes its time: converter_call_timeout_ms as RemoteConfig.CallTimeout.

// slow is a plugin's ConverterService that answers as script does, each
// call and each frame of a stream after pace; a pace below zero never
// answers. Like a call over gRPC, a wait ends with its context.
type slow struct {
	script
	pace time.Duration
}

func (s *slow) wait(ctx context.Context) error {
	var due <-chan time.Time
	if s.pace >= 0 {
		due = time.After(s.pace)
	}
	select {
	case <-due:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *slow) ParseRequest(ctx context.Context, in *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return s.script.ParseRequest(ctx, in)
}

func (s *slow) BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return s.script.BuildRequest(ctx, in)
}

func (s *slow) ReadResponse(ctx context.Context) (core.ConverterReadStream, error) {
	inner, err := s.script.ReadResponse(ctx)
	return slowStream[*pluginv1.ReadResponseIn, *pluginv1.ReadResponseOut]{inner, s, ctx}, err
}

func (s *slow) WriteResponse(ctx context.Context) (core.ConverterWriteStream, error) {
	inner, err := s.script.WriteResponse(ctx)
	return slowStream[*pluginv1.WriteResponseIn, *pluginv1.WriteResponseOut]{inner, s, ctx}, err
}

type slowStream[In, Out any] struct {
	stream[In, Out]
	s   *slow
	ctx context.Context
}

func (st slowStream[In, Out]) Recv() (Out, error) {
	if err := st.s.wait(st.ctx); err != nil {
		var none Out
		return none, err
	}
	return st.stream.Recv()
}

type stream[In, Out any] interface {
	Send(In) error
	CloseSend() error
	Recv() (Out, error)
}

// slowUnit is the unit of s, given limit for a call, with the health it
// counts in.
func slowUnit(s *slow, limit func(context.Context) time.Duration) (Unit, *Health) {
	health := &Health{}
	return Remote(RemoteConfig{Client: s, Plugin: "slow", Version: "0.1.0", IRVersion: "1.0", Health: health, CallTimeout: limit,
		Converter: manifest.Converter{Protocol: "slow.say", Inbound: true, Outbound: true}}), health
}

func within(d time.Duration) func(context.Context) time.Duration {
	return func(context.Context) time.Duration { return d }
}

var finished = []Delta{{Op: canon.DeltaFinish, Finish: &canon.Finish{}}}

// A converter that does not answer within the limit failed: each of the
// four calls ends when its time is up, as the converter's failure and
// counted as one.
func TestRemoteCallTimeout(t *testing.T) {
	const limit = 50 * time.Millisecond
	calls := map[string]func(Unit) (Side, error){
		"parse": func(u Unit) (Side, error) {
			_, _, err := u.Inbound.Parse(t.Context(), ParseInput{Body: []byte("x")})
			return SideInbound, err
		},
		"build": func(u Unit) (Side, error) {
			_, err := u.Outbound.Build(t.Context(), &Request{}, BuildOptions{})
			return SideOutbound, err
		},
		"read": func(u Unit) (Side, error) {
			r, err := u.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true})
			require.NoError(t, err)
			_, err = r.Feed([]byte("x"))
			return SideOutbound, err
		},
		"write": func(u Unit) (Side, error) {
			w, err := u.Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true})
			require.NoError(t, err)
			_, err = w.Write(finished)
			return SideInbound, err
		},
	}
	for step, call := range calls {
		t.Run(step, func(t *testing.T) {
			u, health := slowUnit(&slow{pace: -1}, within(limit))
			start := time.Now()
			side, err := call(u)
			require.Less(t, time.Since(start), 10*time.Second, "the call ended with its limit")
			var broken *ConverterError
			require.ErrorAs(t, err, &broken)
			require.Equal(t, step, broken.Step)
			require.ErrorIs(t, err, errCallTimeout)
			require.Equal(t, HealthStats{Calls: 1, Failures: 1}, health.Stats(Provider{Protocol: "slow.say", Side: side, Plugin: "slow"}))
		})
	}
}

// The limit of a stream is of each wait for the plugin, not of the reply:
// a reply whose frames each come in time is converted however long it
// takes, and one that stalls midway fails there.
func TestRemoteCallTimeoutIsPerFrame(t *testing.T) {
	const pace, limit = 40 * time.Millisecond, 2 * time.Second
	paced := &slow{pace: pace, script: script{
		read:  []*pluginv1.ReadResponseOut{readAck, readAck, readEvents(finishEvent(1)), readAck, readDone},
		write: []*pluginv1.WriteResponseOut{writeHead, writeData("a"), writeAck, writeData("b"), writeDone},
	}}
	// A wait is given half of what each of the two replies takes.
	u, health := slowUnit(paced, within(pace*5))
	start := time.Now()
	r, err := u.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true})
	require.NoError(t, err)
	for range 3 {
		_, err = r.Feed([]byte("x"))
		require.NoError(t, err)
	}
	_, err = r.Close()
	require.NoError(t, err)
	w, err := u.Inbound.NewWriter(WriteOpen{Ctx: t.Context(), Stream: true})
	require.NoError(t, err)
	out, err := w.Write(finished)
	require.NoError(t, err)
	end, err := w.Close()
	require.NoError(t, err)
	require.Equal(t, "ab", string(out)+string(end))
	require.Greater(t, time.Since(start), pace*5, "the replies took longer than one wait may")
	for _, side := range []Side{SideInbound, SideOutbound} {
		require.Zero(t, health.Stats(Provider{Protocol: "slow.say", Side: side, Plugin: "slow"}).Failures, side)
	}

	// The first frame is answered, the second never: the reply fails at
	// the second.
	var stalled atomic.Bool
	midway := &slow{script: script{read: []*pluginv1.ReadResponseOut{readAck}}}
	u, health = slowUnit(midway, func(context.Context) time.Duration {
		if stalled.Load() {
			return 50 * time.Millisecond
		}
		return limit
	})
	r, err = u.Outbound.NewReader(ReadOpen{Ctx: t.Context(), Stream: true})
	require.NoError(t, err)
	_, err = r.Feed([]byte("x"))
	require.NoError(t, err)
	midway.pace = -1
	// The limit is read at every wait: the stream opened under another.
	stalled.Store(true)
	_, err = r.Feed([]byte("x"))
	require.ErrorIs(t, err, errCallTimeout)
	_, err = r.Close()
	require.ErrorIs(t, err, errCallTimeout, "a reader that failed stays failed")
	require.Equal(t, 1, health.Stats(Provider{Protocol: "slow.say", Side: SideOutbound, Plugin: "slow"}).Failures)
}

// 0 is no limit, as is a converter nobody set one for: a call waits for
// the plugin as long as its request does, and one given up then is no
// failure of the converter.
func TestRemoteCallTimeoutOff(t *testing.T) {
	for name, limit := range map[string]func(context.Context) time.Duration{"zero": within(0), "unset": nil} {
		t.Run(name, func(t *testing.T) {
			u, health := slowUnit(&slow{pace: -1}, limit)
			ctx, giveUp := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer giveUp()
			_, err := u.Outbound.Build(ctx, &Request{}, BuildOptions{})
			require.ErrorIs(t, err, context.DeadlineExceeded, "nothing ended the call but its request")
			require.NotErrorIs(t, err, errCallTimeout)
			r, err := u.Outbound.NewReader(ReadOpen{Ctx: ctx, Stream: true})
			require.NoError(t, err)
			_, err = r.Feed([]byte("x"))
			require.NotErrorIs(t, err, errCallTimeout)
			require.Error(t, err)
			require.Zero(t, health.Stats(Provider{Protocol: "slow.say", Side: SideOutbound, Plugin: "slow"}).Failures)

			// A slow converter is waited for.
			u, _ = slowUnit(&slow{pace: 100 * time.Millisecond}, limit)
			_, err = u.Outbound.Build(t.Context(), &Request{}, BuildOptions{})
			require.NoError(t, err)
		})
	}
}
