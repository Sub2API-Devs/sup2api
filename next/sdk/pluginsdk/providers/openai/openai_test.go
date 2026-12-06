package openai

import (
	"context"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/standard"
)

// The chat test asks for one token in max_tokens, except from the models
// OpenAI refuses max_tokens for (the o series and gpt-5 onward): they reason
// within the limit and get max_completion_tokens 16.
func TestChatPingBodyLimit(t *testing.T) {
	const tok, reason = `"max_tokens":1`, `"max_completion_tokens":16`
	for model, limit := range map[string]string{
		"gpt-4o-mini": tok, "gpt-4.1": tok, "gpt-image-1": tok, "gpt-oss-120b": tok,
		"golden-model": tok, "deepseek-chat": tok, "omni-moderation-latest": tok,
		"o1": reason, "o3-mini": reason, "o4-mini": reason,
		"gpt-5": reason, "gpt-5.4": reason, "gpt-5-mini": reason,
		"gpt-6.2-astra": reason, "gpt-10": reason,
	} {
		want := `{` + limit + `,"messages":[{"content":"ping","role":"user"}],"model":"` + model + `"}`
		if got := ChatPingBody(model, 1); got != want {
			t.Errorf("%s: %s, want %s", model, got, want)
		}
	}
}

// openai.images goes to generations or edits by its upstream endpoint; the
// image test generates (the core tests images_generations).
func TestImagesFollowEndpoint(t *testing.T) {
	p := standard.New(APIKey("apikey"))
	acc := &pluginv1.Account{Id: 1, Type: "apikey", CredentialsJson: `{"api_key":"sk-0123456789"}`}
	for endpoint, path := range map[string]string{
		platforms.EndpointImagesGenerations: "/v1/images/generations",
		platforms.EndpointImagesEdits:       "/v1/images/edits",
		"":                                  "/v1/images/generations",
	} {
		meta := &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: endpoint, Model: "gpt-image-2"}
		out, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{Account: acc, Meta: meta, Body: []byte(`{}`)})
		if want := "https://api.openai.com" + path; err != nil || out.GetUrl() != want {
			t.Errorf("%q: %s %v, want %s", endpoint, out.GetUrl(), err, want)
		}
	}
	out, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{Account: acc,
		Protocols: []string{ProtocolImages}, Endpoints: []string{platforms.EndpointImagesGenerations}})
	if err != nil || out.GetUrl() != "https://api.openai.com/v1/images/generations" || out.GetUsageProtocol() != ProtocolImages {
		t.Errorf("image test: %s %s %v", out.GetUrl(), out.GetUsageProtocol(), err)
	}
}
