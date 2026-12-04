package awseventstream_test

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/Sub2API-Devs/sup2api/next/sdk/awseventstream"
)

// These tests use the package as a plugin does: the exported names alone
// must be enough to read an event stream that is not a chunk stream (the
// shape of Bedrock's ConverseStream: one JSON document per event, its kind
// in ":event-type").

func frame(t *testing.T, payload string, headers ...awseventstream.Header) []byte {
	t.Helper()
	b, err := awseventstream.AppendMessage(nil, headers, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func event(t *testing.T, kind, payload string) []byte {
	return frame(t, payload,
		awseventstream.Header{Name: awseventstream.HeaderEventType, Value: kind},
		awseventstream.Header{Name: awseventstream.HeaderContentType, Value: "application/json"},
		awseventstream.Header{Name: awseventstream.HeaderMessageType, Value: awseventstream.MessageTypeEvent})
}

func TestDecoderReadsAnyEventStream(t *testing.T) {
	stream := slicesConcat(
		event(t, "messageStart", `{"role":"assistant"}`),
		event(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hi"}}`),
		frame(t, `{"message":"slow down"}`,
			awseventstream.Header{Name: awseventstream.HeaderExceptionType, Value: "throttlingException"},
			awseventstream.Header{Name: awseventstream.HeaderMessageType, Value: awseventstream.MessageTypeException}),
		frame(t, "",
			awseventstream.Header{Name: awseventstream.HeaderErrorCode, Value: "InternalError"},
			awseventstream.Header{Name: awseventstream.HeaderErrorMessage, Value: "boom"},
			awseventstream.Header{Name: awseventstream.HeaderMessageType, Value: awseventstream.MessageTypeError}),
	)
	type got struct{ typ, kind, payload string }
	want := []got{
		{awseventstream.MessageTypeEvent, "messageStart", `{"role":"assistant"}`},
		{awseventstream.MessageTypeEvent, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hi"}}`},
		{awseventstream.MessageTypeException, "throttlingException", `{"message":"slow down"}`},
		{awseventstream.MessageTypeError, "InternalError", "boom"},
	}
	// One byte at a time: a message comes out whole however the stream is cut.
	for name, r := range map[string]io.Reader{"whole": bytes.NewReader(stream), "bytewise": iotest.OneByteReader(bytes.NewReader(stream))} {
		t.Run(name, func(t *testing.T) {
			dec := awseventstream.NewDecoder(r)
			for i, w := range want {
				msg, err := dec.Decode()
				if err != nil {
					t.Fatalf("message %d: %v", i, err)
				}
				g := got{typ: msg.Header(awseventstream.HeaderMessageType)}
				switch g.typ {
				case awseventstream.MessageTypeEvent:
					g.kind, g.payload = msg.Header(awseventstream.HeaderEventType), string(msg.Payload)
				case awseventstream.MessageTypeException:
					g.kind, g.payload = msg.Header(awseventstream.HeaderExceptionType), string(msg.Payload)
				case awseventstream.MessageTypeError:
					g.kind, g.payload = msg.Header(awseventstream.HeaderErrorCode), msg.Header(awseventstream.HeaderErrorMessage)
				}
				if g != w {
					t.Errorf("message %d: got %+v, want %+v", i, g, w)
				}
			}
			if _, err := dec.Decode(); err != io.EOF {
				t.Errorf("after the last message: %v, want io.EOF", err)
			}
		})
	}
}

func TestDecoderErrors(t *testing.T) {
	good := event(t, "messageStop", `{"stopReason":"end_turn"}`)
	flipped := bytes.Clone(good)
	flipped[len(flipped)-5] ^= 0xff // a payload byte: the message checksum no longer matches
	failure := errors.New("connection reset")
	tests := []struct {
		name string
		r    io.Reader
		is   error
	}{
		{"empty stream", bytes.NewReader(nil), io.EOF},
		{"cut inside the prelude", bytes.NewReader(good[:5]), io.ErrUnexpectedEOF},
		{"cut inside the message", bytes.NewReader(good[:len(good)-1]), io.ErrUnexpectedEOF},
		{"corrupt", bytes.NewReader(flipped), awseventstream.ErrCorrupt},
		{"reader failure", io.MultiReader(bytes.NewReader(good[:20]), iotest.ErrReader(failure)), failure},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := awseventstream.NewDecoder(tc.r).Decode(); !errors.Is(err, tc.is) {
				t.Errorf("got %v, want %v", err, tc.is)
			}
		})
	}
}

// A payload is only valid until the next Decode; a copy stays.
func TestDecoderPayloadLifetime(t *testing.T) {
	dec := awseventstream.NewDecoder(bytes.NewReader(slicesConcat(event(t, "a", "first"), event(t, "b", "other"))))
	first, err := dec.Decode()
	if err != nil {
		t.Fatal(err)
	}
	kept := bytes.Clone(first.Payload)
	if _, err := dec.Decode(); err != nil {
		t.Fatal(err)
	}
	if string(kept) != "first" {
		t.Errorf("the copy changed: %q", kept)
	}
}

func slicesConcat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
