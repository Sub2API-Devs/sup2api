package canon

import (
	"context"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// Client endpoints of protocols of several, as the tests name a client
// (testRegistry.Resolve): the protocol, "@", the endpoint the request
// comes to.
const (
	pGeminiStream = ProtocolGemini + "@stream_generate_content"
	pImagesEdit   = ProtocolImages + "@" + platforms.EndpointImagesEdits
)

// The stream of a gemini.generate request is its endpoint's; a protocol
// whose requests say it keeps theirs.
func TestEndpointStream(t *testing.T) {
	for _, tc := range []struct {
		protocol, endpoint string
		stream, want       bool
	}{
		{ProtocolGemini, "stream_generate_content", false, true},
		{ProtocolGemini, "stream_generate_content_v1", false, true},
		{ProtocolGemini, "generate_content", true, false},
		{ProtocolGemini, "", true, true},
		{ProtocolChat, "chat_completions", true, true},
		{ProtocolChat, "chat_completions", false, false},
		// An endpoint of another protocol says nothing of this one.
		{ProtocolGeminiCount, "stream_generate_content", true, true},
	} {
		if got := EndpointStream(tc.protocol, tc.endpoint, tc.stream); got != tc.want {
			t.Errorf("%s %s %v: %v", tc.protocol, tc.endpoint, tc.stream, got)
		}
	}
	in, _ := Builtin(ProtocolGemini)
	for endpoint, want := range map[string]bool{"stream_generate_content": true, "generate_content": false, "": false} {
		req, _, err := in.Inbound.Parse(context.Background(), ParseInput{Body: []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`), EndpointID: endpoint})
		if err != nil || req.Stream != want {
			t.Errorf("%q: stream %v, %v", endpoint, req != nil && req.Stream, err)
		}
	}
}
