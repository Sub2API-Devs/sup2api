package convert

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// endpointSample is an endpoint a protocol is sampled on, and the suffix
// of the names of its cases.
type endpointSample struct{ suffix, id string }

// sampledEndpoints are the endpoints of the protocols of several: every
// one is sampled (CONTRACTS §156).
var sampledEndpoints = map[string][]endpointSample{
	canon.ProtocolGemini: {{"", "generate_content"}, {"_stream", "stream_generate_content"}},
	canon.ProtocolImages: {{"", "images_generations"}, {"_edit", canon.EndpointImagesEdits}},
}

// endpointsSampled are the endpoints a protocol is sampled on: its first
// built-in one, unless it has several.
func endpointsSampled(protocol string) []endpointSample {
	if s, ok := sampledEndpoints[protocol]; ok {
		return s
	}
	for _, p := range platforms.Builtin() {
		for _, e := range p.Endpoints {
			if e.Protocol == protocol {
				return []endpointSample{{id: e.ID}}
			}
		}
	}
	return []endpointSample{{}}
}

// goldenVariant is one combination of the endpoints a pair is sampled on:
// the suffix of its cases' names and the endpoints they name (case.json
// client_endpoint, upstream_endpoint).
type goldenVariant struct{ suffix, client, upstream string }

// goldenVariants are the combinations of the endpoints of a pair's two
// protocols, the client's suffix first ("_edit_stream").
func goldenVariants(p PairInfo) []goldenVariant {
	var out []goldenVariant
	for _, c := range endpointsSampled(p.From) {
		for _, u := range endpointsSampled(p.To) {
			out = append(out, goldenVariant{c.suffix + u.suffix, c.id, u.id})
		}
	}
	return out
}

// variantOf is the variant a case of a pair is of: the one with the
// longest suffix its name ends with.
func variantOf(p PairInfo, name string) goldenVariant {
	var best goldenVariant
	for _, v := range goldenVariants(p) {
		if strings.HasSuffix(name, v.suffix) && len(v.suffix) >= len(best.suffix) {
			best = v
		}
	}
	return best
}

// Every case names the endpoints of its variant.
func TestGoldenEndpoints(t *testing.T) {
	for _, p := range Default().Pairs() {
		dirs, _ := filepath.Glob(filepath.Join("testdata", "golden", p.From+"~"+p.To, "*"))
		for _, dir := range dirs {
			gc, v := loadCase(t, dir), variantOf(p, filepath.Base(dir))
			if gc.ClientEndpoint != v.client || gc.UpstreamEndpoint != v.upstream {
				t.Errorf("%s: endpoints %s -> %s, want %s -> %s", dir, gc.ClientEndpoint, gc.UpstreamEndpoint, v.client, v.upstream)
			}
		}
	}
}
