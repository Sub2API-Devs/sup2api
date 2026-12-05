package convert

import "github.com/Sub2API-Devs/sup2api/next/server/internal/core"

// A form conversion (CONTRACTS §155) serves a protocol with the protocol of
// the same API in the other stream mode (core.FormSibling): a
// gemini.generate request with an account type declaring only
// gemini.stream_generate, or the other way round. The two take the same
// body and answer the same reply, so the request goes upstream as it is and
// the reply comes back as it is, in the upstream's form; the gateway
// reshapes it into the client's (gateway/formfit.go: an event stream
// collected into the whole reply, a whole reply expanded into the stream),
// as it reshapes the answer of an upstream answering in the other form
// (defect D27). Nothing goes through the IR and nothing is lost.
//
// It is not a conversion between two protocols: the core provides it,
// neither side's provider matters, and the type's accounts serve it as
// they serve the upstream protocol (core.Conversion.Form), with no extra
// protocol to open.

// formConverter is the form conversion of one pair of siblings.
type formConverter struct{ from, to string }

func (f formConverter) From() string { return f.from }
func (f formConverter) To() string   { return f.to }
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

// addFormPairs adds the form conversion of every pair of siblings whose
// client protocol has an inbound side and whose upstream protocol has both
// sides: the gateway reshapes the upstream's reply with them (an event
// stream read by its outbound side and written whole by its inbound side,
// or the other way round). A transition converter of the pair, if any,
// stays.
func (r *Registry) addFormPairs() {
	for from := range r.in {
		to := core.FormSibling(from)
		if to == "" {
			continue
		}
		k := pair{from, to}
		_, readable := r.out[to]
		_, writable := r.in[to]
		if _, taken := r.pairs[k]; taken || !readable || !writable {
			continue
		}
		r.pairs[k] = formConverter{from: from, to: to}
	}
}
