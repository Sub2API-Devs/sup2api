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
// held to: every built-in protocol, both sides, with the recorded requests
// and replies of the protocol.
func TestBuiltinProtocols(t *testing.T) {
	for _, p := range irconv.Protocols() {
		if p.Task != canon.TaskGenerate || len(p.Needs) > 0 {
			// The kit's vectors are conversations; the embedding and
			// image units have tests of their own (canon/embed_test.go,
			// canon/images_test.go).
			continue
		}
		in, _ := irconv.BuiltinInbound(p.Name)
		out, _ := irconv.BuiltinOutbound(p.Name)
		// The two Gemini protocols are one API in one form each; a count
		// reply is one body.
		gemini := strings.HasPrefix(p.Name, "gemini.")
		count := strings.HasSuffix(p.Name, ".count_tokens")
		streams := !count && (!gemini || p.Name == "gemini.stream_generate")
		bodies := !gemini || count || p.Name == "gemini.generate"
		var builds []irtest.Request
		var writes []irtest.Reply
		if count {
			builds, writes = irtest.CountRequests(), irtest.CountReplies()
		}
		params := map[string]string{"model": "client-model"}
		dir := filepath.Join(recorded, p.Name)
		golden := filepath.Join("testdata", "builtin", p.Name)

		t.Run(p.Name+"/inbound", func(t *testing.T) {
			requests, invalid := split(named(irtest.Samples(t, filepath.Join(dir, "*.request.json")), ".request"), unconvertible[p.Family])
			irtest.RunInbound(t, in, irtest.InboundCases{
				Protocol: p.Name, PathParams: params, Peer: out, Golden: golden,
				Requests: requests,
				Invalid:  append(invalid, irtest.Sample{Name: "not_json", Body: []byte(`{"messages":`)}),
				Replies:  writes,
				NoStream: !streams, NoBody: !bodies,
			})
		})
		t.Run(p.Name+"/outbound", func(t *testing.T) {
			var replies []irtest.Upstream
			if streams {
				replies = append(replies, upstreams(t, dir, ".stream.sse", true)...)
			}
			if bodies {
				replies = append(replies, upstreams(t, dir, ".response.json", false)...)
			}
			irtest.RunOutbound(t, out, irtest.OutboundCases{Protocol: p.Name, PathParams: params, Peer: in, Golden: golden,
				Requests: builds, Replies: replies})
		})
	}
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

func named(samples []irtest.Sample, suffix string) []irtest.Sample {
	for i := range samples {
		samples[i].Name = strings.TrimSuffix(samples[i].Name, suffix)
	}
	return samples
}

func upstreams(t *testing.T, dir, suffix string, stream bool) (out []irtest.Upstream) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*"+suffix))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(f), suffix) + map[bool]string{true: ".stream", false: ".body"}[stream]
		out = append(out, irtest.Upstream{Name: name, Stream: stream, Body: body})
	}
	return out
}
