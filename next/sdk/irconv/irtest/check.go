package irtest

import (
	"context"
	"errors"
	"fmt"
	"math/rand"

	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// CheckStream reads body, a whole reply in a built-in protocol (an event
// stream, or with stream false one JSON body), with the protocol's own
// reader and returns its events. It fails when the reader cannot read the
// bytes, when the events break an invariant of a reply or when the bytes
// read differently cut in other places: what a client of the protocol, or
// the core billing the reply, would trip over.
func CheckStream(protocol string, stream bool, body []byte) ([]*irv1.Event, error) {
	out, ok := irconv.BuiltinOutbound(protocol)
	if !ok {
		return nil, fmt.Errorf("irtest: %q is not a built-in protocol", protocol)
	}
	ctx := &irconv.Context{Context: context.Background(), Protocol: protocol}
	return ReadCuts(func() (irconv.Reader, error) { return out.NewReader(ctx, irconv.ReadOpen{Stream: stream, Status: 200}) }, body)
}

// ReadCuts reads body with a new reader for each way of cutting it (Cuts)
// and returns the events, which must be the same each time and keep the
// invariants of a reply.
func ReadCuts(open func() (irconv.Reader, error), body []byte) ([]*irv1.Event, error) {
	var first []*irv1.Event
	for i, cut := range Cuts(body) {
		r, err := open()
		if err != nil {
			return nil, err
		}
		events, err := Read(r, cut.Chunks)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", cut.Name, err)
		}
		if i == 0 {
			first = events
			continue
		}
		if at := firstDifference(first, events); at >= 0 {
			return nil, fmt.Errorf("read %s, event %d differs from the reply read whole:\n  whole: %v\n  %s: %v",
				cut.Name, at+1, eventAt(first, at), cut.Name, eventAt(events, at))
		}
	}
	return first, nil
}

// Read feeds chunks to r, closes it and returns the events, checked
// against the invariants of a reply. An upstream error the reader returns
// instead of an error event (*irconv.UpstreamError) is returned as it is,
// with the events read before it.
func Read(r irconv.Reader, chunks [][]byte) ([]*irv1.Event, error) {
	var events []*irv1.Event
	var check irconv.EventChecker
	take := func(batch []*irv1.Event, err error) error {
		events = append(events, batch...)
		if cerr := check.Check(batch); cerr != nil {
			return cerr
		}
		return err
	}
	for _, chunk := range chunks {
		if err := take(r.Feed(chunk)); err != nil {
			return events, err
		}
	}
	if err := take(r.Close()); err != nil {
		return events, err
	}
	return events, check.End()
}

// Cut is one way a reply's bytes arrive.
type Cut struct {
	Name   string
	Chunks [][]byte
}

// Cuts are the three ways the kit feeds a reply: whole, byte by byte and
// cut at random places (the same places for the same body).
func Cuts(body []byte) []Cut {
	bytewise := make([][]byte, len(body))
	for i := range body {
		bytewise[i] = body[i : i+1]
	}
	rnd := rand.New(rand.NewSource(int64(len(body))))
	var random [][]byte
	for rest := body; len(rest) > 0; {
		n := 1 + rnd.Intn(min(len(rest), 97))
		random, rest = append(random, rest[:n]), rest[n:]
	}
	return []Cut{{"whole", [][]byte{body}}, {"byte by byte", bytewise}, {"cut at random", random}}
}

// firstDifference is the index of the first event a and b differ at, -1
// when they are the same.
func firstDifference(a, b []*irv1.Event) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		if i >= len(a) || i >= len(b) || !proto.Equal(a[i], b[i]) {
			return i
		}
	}
	return -1
}

func eventAt(events []*irv1.Event, i int) any {
	if i >= len(events) {
		return "(none)"
	}
	return events[i]
}

// upstreamError is the upstream error of a read that ended with one, as an
// error event or as the reader's error.
func upstreamError(events []*irv1.Event, err error) (message string, ok bool) {
	var ue *irconv.UpstreamError
	if errors.As(err, &ue) {
		return ue.Message, true
	}
	if n := len(events); n > 0 && events[n-1].GetError() != nil {
		return events[n-1].GetError().GetMessage(), true
	}
	return "", false
}
