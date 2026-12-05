package conformance

import "testing"

// A case without an upstream endpoint gets the one the core would send it
// on: the type's first endpoint of the protocol in the case's form, else its
// first (a stream-only type takes a whole request as a stream).
func TestUpstreamEndpoint(t *testing.T) {
	d, err := readManifest([]byte(`{"accountTypes": [
		{"id": "all", "platforms": [{"platform": "gemini"}, {"platform": "openai"}]},
		{"id": "v1stream", "platforms": [{"platform": "gemini", "endpoints": ["stream_generate_content_v1", "count_tokens_v1"]}]}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		accountType, protocol string
		stream                bool
		want                  string
	}{
		{"all", "gemini.generate", false, "generate_content"},
		{"all", "gemini.generate", true, "stream_generate_content"},
		{"all", "openai.images", false, "images_generations"},
		{"v1stream", "gemini.generate", false, "stream_generate_content_v1"},
		{"v1stream", "gemini.count_tokens", false, "count_tokens_v1"},
		{"v1stream", "gemini.embed", false, ""},
	} {
		if got := d.upstreamEndpoint(c.accountType, c.protocol, c.stream); got != c.want {
			t.Errorf("%s %s stream=%v: %q, want %q", c.accountType, c.protocol, c.stream, got, c.want)
		}
	}
	if _, ep, _ := d.route("all", "openai.images", "images_edits"); ep == nil || ep.ID != "images_edits" {
		t.Errorf("route of images_edits: %v", ep)
	}
}
