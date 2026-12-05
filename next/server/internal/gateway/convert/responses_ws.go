package convert

import (
	"context"

	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// ProtocolResponsesWS is the protocol of the Responses WebSocket endpoint
// (CONTRACTS §35). A turn of a session whose account type has no WebSocket
// upstream is served over HTTP (gateway/websocket_bridge.go): the turn's
// response.create, its frame members stripped and the connection's history
// spelled out, is one streaming Responses request.
//
// The protocol keeps its own API: marked as openai.responses it would make
// no conversion to that protocol, and the account types declaring only the
// HTTP Responses endpoint (codex, grok-build, azure-openai) would have no
// target.
const ProtocolResponsesWS = "openai.responses_ws"

// WSFrameMembers are the members of a response.create frame that belong to
// the transport, not to the request: the bridge drops them before any
// conversion, and so does the inbound side, so that a frame a strict loss
// policy sees never loses them (CONVERT-MATRIX §3.5).
var WSFrameMembers = []string{"type", "generate"}

// StripWSFrame removes the frame members of a response.create message.
func StripWSFrame(body []byte) []byte {
	for _, m := range WSFrameMembers {
		if out, err := sjson.DeleteBytes(body, m); err == nil {
			body = out
		}
	}
	return body
}

// wsInbound is the inbound side of openai.responses_ws: the Responses
// inbound side, on a turn without its frame members.
type wsInbound struct{ Inbound }

func (w wsInbound) Parse(ctx context.Context, in ParseInput) (*Request, []Loss, error) {
	in.Body = StripWSFrame(in.Body)
	return w.Inbound.Parse(ctx, in)
}

// responsesWSUnits are the units of openai.responses_ws: its inbound side,
// which converts a turn to every outbound side but that of HTTP Responses,
// and the transport passthrough to HTTP Responses, which serves that pair
// in its place without the IR.
func responsesWSUnits() []Unit {
	responses, ok := canon.Builtin(protocolResponses)
	if !ok || responses.Inbound == nil {
		return nil
	}
	return []Unit{
		{Protocol: ProtocolResponsesWS, Inbound: wsInbound{responses.Inbound}},
		{Legacy: wsPassthrough{}},
	}
}

// wsPassthrough serves a Responses WebSocket turn with an HTTP Responses
// upstream: the request is the turn as it is (the bridge stripped the frame
// and spelled out the history), the reply the upstream's events as they
// are. Nothing goes through the IR, so hosted tools, encrypted reasoning
// and every member the IR has no place for reach the upstream and the
// client untouched, and nothing is lost.
type wsPassthrough struct{}

func (wsPassthrough) From() string { return ProtocolResponsesWS }
func (wsPassthrough) To() string   { return protocolResponses }
func (wsPassthrough) Grade() Grade { return GradeGood }

func (p wsPassthrough) Prepare(body []byte, _ Options) (Converter, []byte, error) {
	if _, err := decodeJObject(body, "request"); err != nil {
		return nil, nil, &RequestError{Cause: err}
	}
	return p, StripWSFrame(body), nil
}

func (wsPassthrough) Response(body []byte) ([]byte, error) { return body, nil }

func (wsPassthrough) NewStream() StreamConverter { return wsPassthroughStream{} }

// Lossless implements lossless.
func (wsPassthrough) Lossless() bool { return true }

// lossless is implemented by a converter that passes a request and its
// reply through as they are, losing nothing (Registry.Conversion ranks it
// first).
type lossless interface{ Lossless() bool }

// Losses implements LossReporter: none.
func (wsPassthrough) Losses() []Loss { return nil }

type wsPassthroughStream struct{}

func (wsPassthroughStream) Event(ev Event) ([]Event, error) {
	ev.Data = append([]byte(nil), ev.Data...)
	return []Event{ev}, nil
}

func (wsPassthroughStream) Flush() ([]Event, error) { return nil, nil }
