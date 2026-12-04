package irtest

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// The kit fails a converter that breaks a rule: each case wraps a built-in
// side so that it breaks one, and names what the kit must say.

// recorder is a testing.TB that keeps failures instead of reporting them.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, a ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, a...))
}
func (r *recorder) Fatalf(format string, a ...any) { r.Errorf(format, a...); runtime.Goexit() }
func (r *recorder) Skipf(string, ...any)           { runtime.Goexit() }

// failuresOf runs fn with a recorder, on a goroutine a Fatalf ends alone.
func failuresOf(t *testing.T, fn func(testing.TB)) string {
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(r)
	}()
	<-done
	return strings.Join(r.failures, "\n")
}

const protocol = "openai.chat"

func builtin(t *testing.T) kit {
	in, _ := irconv.BuiltinInbound(protocol)
	out, _ := irconv.BuiltinOutbound(protocol)
	return kit{protocol: protocol, in: in, out: out}
}

func replyNamed(t *testing.T, name string) Reply {
	for _, r := range Replies() {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no reply %s", name)
	return Reply{}
}

func requestNamed(t *testing.T, name string) Request {
	for _, r := range Requests() {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no request %s", name)
	return Request{}
}

// editedInbound is an inbound side whose writer sees edited events.
type editedInbound struct {
	irconv.Inbound
	events func([]*irv1.Event) []*irv1.Event
}

func (e editedInbound) NewWriter(ctx *irconv.Context, open irconv.WriteOpen) (irconv.Writer, error) {
	w, err := e.Inbound.NewWriter(ctx, open)
	return editedWriter{w, e.events}, err
}

type editedWriter struct {
	irconv.Writer
	events func([]*irv1.Event) []*irv1.Event
}

func (w editedWriter) Write(events []*irv1.Event) ([]byte, error) {
	if w.events != nil {
		events = w.events(events)
	}
	return w.Writer.Write(events)
}

// editedOutbound is an outbound side whose build and reader are edited.
type editedOutbound struct {
	irconv.Outbound
	build func(*irv1.Request)
	read  func(n int, events []*irv1.Event) []*irv1.Event
}

func (e editedOutbound) Build(ctx *irconv.Context, req *irv1.Request, opt irconv.BuildOptions) (*irconv.Built, error) {
	if e.build != nil {
		e.build(req)
	}
	return e.Outbound.Build(ctx, req, opt)
}

func (e editedOutbound) NewReader(ctx *irconv.Context, open irconv.ReadOpen) (irconv.Reader, error) {
	r, err := e.Outbound.NewReader(ctx, open)
	return &editedReader{Reader: r, read: e.read}, err
}

type editedReader struct {
	irconv.Reader
	read  func(n int, events []*irv1.Event) []*irv1.Event
	feeds int
}

func (r *editedReader) Feed(chunk []byte) ([]*irv1.Event, error) {
	events, err := r.Reader.Feed(chunk)
	r.feeds++
	if r.read != nil {
		events = r.read(r.feeds, events)
	}
	return events, err
}

// withoutText empties every piece of text of the events.
func withoutText(events []*irv1.Event) []*irv1.Event {
	for _, ev := range events {
		if d := ev.GetDelta(); d.GetText() != "" {
			d.Content = &irv1.Delta_Text{}
		}
	}
	return events
}

func TestKitFailsABrokenConverter(t *testing.T) {
	chatStream := []byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hello\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	cases := []struct {
		name string
		run  func(k kit, t *testing.T, tb testing.TB)
		want string
	}{
		{"a writer that drops the text without a loss", func(k kit, t *testing.T, tb testing.TB) {
			k.in = editedInbound{Inbound: k.in, events: withoutText}
			k.write(tb, replyNamed(t, "text"), true)
		}, "does not read back as it was written and no loss was reported"},
		{"a writer that swallows an upstream error", func(k kit, t *testing.T, tb testing.TB) {
			k.in = editedInbound{Inbound: k.in, events: func(events []*irv1.Event) []*irv1.Event {
				n := len(events)
				return append(events[:n-1:n-1], &irv1.Event{Seq: events[n-1].GetSeq(), Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}})
			}}
			k.write(tb, replyNamed(t, "error_after_text"), true)
		}, "does not read back from what was written"},
		{"a writer that answers an error with an empty body", func(k kit, t *testing.T, tb testing.TB) {
			k.in = editedInbound{Inbound: k.in, events: func([]*irv1.Event) []*irv1.Event { return nil }}
			k.write(tb, replyNamed(t, "error_first"), false)
		}, "must come back as *irconv.UpstreamError"},
		{"a reader that depends on where the bytes are cut", func(k kit, t *testing.T, tb testing.TB) {
			k.out = editedOutbound{Outbound: k.out, read: func(n int, events []*irv1.Event) []*irv1.Event {
				if n > 3 {
					return withoutText(events)
				}
				return events
			}}
			k.read(tb, Upstream{Name: "cut", Stream: true, Body: chatStream})
		}, "differs from the reply read whole"},
		{"a reader that breaks the event invariants", func(k kit, t *testing.T, tb testing.TB) {
			k.out = editedOutbound{Outbound: k.out, read: func(_ int, events []*irv1.Event) []*irv1.Event {
				for _, ev := range events {
					ev.Seq += 3
				}
				return events
			}}
			k.read(tb, Upstream{Name: "seq", Stream: true, Body: chatStream})
		}, "seq follows"},
		{"a build that changes its request", func(k kit, t *testing.T, tb testing.TB) {
			k.out = editedOutbound{Outbound: k.out, build: func(req *irv1.Request) { req.Messages = req.Messages[:1] }}
			k.build(tb, requestNamed(t, "system_and_turns"))
		}, "the build changed the request"},
		{"a build that drops the system prompt without a loss", func(k kit, t *testing.T, tb testing.TB) {
			k.out = droppingSystem{k.out}
			k.build(tb, requestNamed(t, "system_and_turns"))
		}, "does not come back as it went and no loss was reported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := failuresOf(t, func(tb testing.TB) { c.run(builtin(t), t, tb) })
			if !strings.Contains(got, c.want) {
				t.Errorf("the kit said %q, want it to say %q", got, c.want)
			}
		})
	}
}

// droppingSystem builds a copy of the request without its system prompt.
type droppingSystem struct{ irconv.Outbound }

func (d droppingSystem) Build(ctx *irconv.Context, req *irv1.Request, opt irconv.BuildOptions) (*irconv.Built, error) {
	c := &irv1.Request{IrVersion: req.GetIrVersion(), Model: req.GetModel(), ClientModel: req.GetClientModel(), Messages: req.GetMessages(), LastIsTurn: req.GetLastIsTurn()}
	return d.Outbound.Build(ctx, c, opt)
}

// CheckStream reads a reply of a built-in protocol and refuses what is not
// one.
func TestCheckStream(t *testing.T) {
	body := []byte(`{"id":"c1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
	events, err := CheckStream(protocol, false, body)
	if err != nil || Digest(events) != "text: Hello\nfinish stop" {
		t.Fatalf("%v %q", err, Digest(events))
	}
	if _, err := CheckStream(protocol, false, []byte(`{"id":`)); err == nil {
		t.Errorf("a cut body read as a reply")
	}
	if _, err := CheckStream(protocol, true, []byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hel\"}}]}\n\n")); err == nil {
		t.Errorf("a stream without an end read as a reply")
	}
	if _, err := CheckStream("acme.chat", true, nil); err == nil {
		t.Errorf("an unknown protocol read")
	}
}
