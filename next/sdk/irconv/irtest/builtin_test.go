package irtest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irtest"
)

const recorded = "../canon/testdata/recorded"

// The protocol units of the core pass the kit a plugin's converters are
// held to: every built-in protocol, both sides, on each of its endpoints,
// with the recorded requests and replies of the protocol.
func TestBuiltinProtocols(t *testing.T) {
	for _, p := range irconv.Protocols() {
		if p.Task == canon.TaskEmbed || len(p.Needs) > 0 {
			// The kit's vectors are conversations; the embedding and
			// image units have tests of their own (canon/embed_test.go,
			// canon/images_test.go).
			continue
		}
		for _, e := range endpointsOf(p) {
			t.Run(p.Name+e.suffix, func(t *testing.T) { runBuiltin(t, p, e) })
		}
	}
}

// endpoint is one endpoint a protocol is checked on: its id, the forms of
// its replies, and the suffix of its case names in the golden directory.
type endpoint struct {
	id, suffix      string
	streams, bodies bool
}

// endpointsOf are the endpoints a protocol is checked on: the two of
// gemini.generate, one form each (the endpoint decides it); a count's
// reply is one body; any other protocol streams as its request asks.
func endpointsOf(p irconv.ProtocolInfo) []endpoint {
	switch {
	case p.Name == canon.ProtocolGemini:
		return []endpoint{{id: "generate_content", bodies: true}, {id: "stream_generate_content", suffix: "_stream", streams: true}}
	case p.Task == canon.TaskCount:
		return []endpoint{{bodies: true}}
	}
	return []endpoint{{streams: true, bodies: true}}
}

// runBuiltin checks both sides of a built-in protocol on one endpoint.
func runBuiltin(t *testing.T, p irconv.ProtocolInfo, e endpoint) {
	in, _ := irconv.BuiltinInbound(p.Name)
	out, _ := irconv.BuiltinOutbound(p.Name)
	builds, writes := irtest.Requests(), irtest.Replies()
	if p.Task == canon.TaskCount {
		builds, writes = irtest.CountRequests(), irtest.CountReplies()
	}
	params := map[string]string{"model": "client-model"}
	dir := filepath.Join(recorded, p.Name)
	golden := filepath.Join("testdata", "builtin", p.Name)
	t.Run("inbound", func(t *testing.T) {
		requests, invalid := split(named(irtest.Samples(t, filepath.Join(dir, "*.request.json")), ".request", e.suffix), unconvertible[p.Family]+e.suffix)
		irtest.RunInbound(t, in, irtest.InboundCases{
			Protocol: p.Name, EndpointID: e.id, PathParams: params, Peer: out, Golden: golden,
			Requests: requests,
			Invalid:  append(invalid, irtest.Sample{Name: "not_json", Body: []byte(`{"messages":`)}),
			Replies:  renamed(writes, e.suffix),
			NoStream: !e.streams, NoBody: !e.bodies,
		})
	})
	t.Run("outbound", func(t *testing.T) {
		irtest.RunOutbound(t, out, irtest.OutboundCases{Protocol: p.Name, EndpointID: e.id, PathParams: params, Peer: in, Golden: golden,
			Requests: renamedRequests(builds, e.suffix), Replies: e.replies(t, dir)})
	})
}

// replies are the recorded replies of dir in the forms of the endpoint.
func (e endpoint) replies(t *testing.T, dir string) []irtest.Upstream {
	var out []irtest.Upstream
	if e.streams {
		out = append(out, upstreams(t, dir, ".stream.sse", e.suffix, true)...)
	}
	if e.bodies {
		out = append(out, upstreams(t, dir, ".response.json", e.suffix, false)...)
	}
	return out
}

// unconvertible are the recorded requests a family's inbound side rejects:
// a request naming cached content of the upstream has no form in the IR.
var unconvertible = map[string]string{"gemini": "usage_cache"}

// split takes the sample named reject out of samples.
func split(samples []irtest.Sample, reject string) (valid, invalid []irtest.Sample) {
	for _, s := range samples {
		if s.Name == reject {
			invalid = append(invalid, s)
			continue
		}
		valid = append(valid, s)
	}
	return valid, invalid
}

// named takes trim off the samples' names and adds suffix.
func named(samples []irtest.Sample, trim, suffix string) []irtest.Sample {
	for i := range samples {
		samples[i].Name = strings.TrimSuffix(samples[i].Name, trim) + suffix
	}
	return samples
}

// renamed adds suffix to the names of replies.
func renamed(replies []irtest.Reply, suffix string) []irtest.Reply {
	for i := range replies {
		replies[i].Name += suffix
	}
	return replies
}

// renamedRequests adds suffix to the names of requests.
func renamedRequests(requests []irtest.Request, suffix string) []irtest.Request {
	for i := range requests {
		requests[i].Name += suffix
	}
	return requests
}

// upstreams are the recorded replies of dir with the file suffix ext, named
// with suffix.
func upstreams(t *testing.T, dir, ext, suffix string, stream bool) (out []irtest.Upstream) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*"+ext))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(f), ext) + suffix + map[bool]string{true: ".stream", false: ".body"}[stream]
		out = append(out, irtest.Upstream{Name: name, Stream: stream, Body: body})
	}
	return out
}
