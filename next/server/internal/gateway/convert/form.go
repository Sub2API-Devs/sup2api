package convert

import "github.com/Sub2API-Devs/sup2api/next/sdk/manifest"

// A form conversion (CONTRACTS §155, §156) serves a client endpoint with
// its form partner (manifest.Platform.FormPartner): the endpoint of the
// same protocol taking the same request in the other stream mode, such as
// gemini.generate's generateContent with an account type declaring only
// streamGenerateContent, or the other way round. The two take the same
// body and answer the same reply, so the request goes upstream as it is
// and the reply comes back as it is, in the upstream's form; the gateway
// reshapes it into the client's (gateway/formfit.go: an event stream
// collected into the whole reply, a whole reply expanded into the stream),
// as it reshapes the answer of an upstream answering in the other form
// (defect D27). Nothing goes through the IR and nothing is lost.
//
// It is no conversion between two protocols: the core provides it,
// neither side's provider matters, and the type's accounts serve it as
// they serve the protocol (core.Conversion.Form), with no extra protocol
// to open.

// formConverter is the form conversion of the endpoints of one protocol.
type formConverter struct{ protocol string }

func (f formConverter) From() string { return f.protocol }
func (f formConverter) To() string   { return f.protocol }
func (formConverter) Grade() Grade   { return GradeGood }

// Prepare implements Converter: the body as it is, once it is a JSON object.
func (f formConverter) Prepare(body []byte, _ Options) (Converter, []byte, error) {
	if _, err := decodeJObject(body, "request"); err != nil {
		return nil, nil, &RequestError{Cause: err}
	}
	return f, body, nil
}

// Response implements Converter: the reply as it is.
func (formConverter) Response(body []byte) ([]byte, error) { return body, nil }

// NewStream implements Converter: the upstream's events as they are.
func (formConverter) NewStream() StreamConverter { return wsPassthroughStream{} }

// Lossless implements lossless.
func (formConverter) Lossless() bool { return true }

// Losses implements LossReporter: none.
func (formConverter) Losses() []Loss { return nil }

// Form implements former.
func (formConverter) Form() bool { return true }

// former is implemented by a form conversion.
type former interface{ Form() bool }

// IsForm reports whether c is a form conversion (CONTRACTS §155).
func IsForm(c Converter) bool {
	f, ok := c.(former)
	return ok && f.Form()
}

// Form returns the form conversion serving the client endpoint of platform
// pf with the upstream endpoint: its form partner, of a protocol whose
// replies the registry reads and writes (the gateway reshapes the
// upstream's reply with the protocol's two sides). ok is false for any
// other two endpoints.
func (r *Registry) Form(pf *manifest.Platform, client, upstream manifest.Endpoint) (Converter, bool) {
	partner, ok := pf.FormPartner(client)
	if !ok || partner.ID != upstream.ID || r == nil {
		return nil, false
	}
	_, _, readable := r.Outbound(client.Protocol)
	_, _, writable := r.Inbound(client.Protocol)
	if !readable || !writable {
		return nil, false
	}
	return formConverter{protocol: client.Protocol}, true
}
