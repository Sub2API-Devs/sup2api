package pluginsdk_test

import (
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The account test's endpoint of a protocol is the one at its index.
func TestTestEndpoint(t *testing.T) {
	in := &pluginv1.BuildTestRequestRequest{Protocols: []string{"openai.chat", "gemini.generate", "openai.images"},
		Endpoints: []string{"chat_completions", "stream_generate_content_v1"}}
	for protocol, want := range map[string]string{
		"openai.chat": "chat_completions", "gemini.generate": "stream_generate_content_v1",
		"openai.images": "", "anthropic.messages": "",
	} {
		if got := pluginsdk.TestEndpoint(in, protocol); got != want {
			t.Errorf("%s: %q, want %q", protocol, got, want)
		}
	}
}
