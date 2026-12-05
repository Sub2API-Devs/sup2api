package account

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// taskConverters convert as the core's registry pairs since #26: within a
// task (chat, embeddings), an image request to an upstream answering with
// images, never within one API (the two Gemini generation protocols, the
// two Gemini embedding ones). Count protocols are never converted here:
// they follow their generation protocol (estimated locally otherwise).
type taskConverters struct{}

var taskDomain = map[string]string{
	"openai.chat": "chat", "openai.responses": "chat", "openai.responses_ws": "chat", "anthropic.messages": "chat",
	"gemini.generate": "chat", "gemini.stream_generate": "chat",
	"openai.embeddings": "embeddings", "gemini.embed": "embeddings", "gemini.batch_embed": "embeddings",
	"openai.images": "images", "openai.images_edit": "images",
}

func (taskConverters) Conversion(client, upstream string) (core.Conversion, bool) {
	inboundOnly := upstream == "openai.images" || upstream == "openai.images_edit" || upstream == "gemini.embed" || upstream == "openai.responses_ws"
	sameAPI := client == upstream || (client[:7] == "gemini." && upstream[:7] == "gemini." && taskDomain[client] == taskDomain[upstream])
	ok := !inboundOnly && !sameAPI && taskDomain[client] != "" && taskDomain[upstream] != ""
	switch taskDomain[client] {
	case "images":
		ok = ok && (upstream == "openai.responses" || upstream == "gemini.generate" || upstream == "gemini.stream_generate")
	default:
		ok = ok && taskDomain[client] == taskDomain[upstream]
	}
	return fairConversion(client, upstream, ok)
}

// taskGen is testGen with the built-in platforms as the core declares
// them since #26 (openai with the WebSocket, images and embeddings
// endpoints; gemini with its generation, count and embedding endpoints)
// and a gemini API key type.
func taskGen() (g *fakeGen, gem core.AccountTypeBinding) {
	g = testGen(&fakePlatform{})
	named := func(id, method, path, protocol, billing string) manifest.Endpoint {
		e := ep(method, path, protocol, billing)
		e.ID = id
		return e
	}
	ws := named("responses_websocket", "GET", "/v1/responses", "openai.responses_ws", "usage")
	ws.Kind = manifest.EndpointKindWebSocket
	for i := range g.plats {
		if g.plats[i].Platform.ID == "openai" {
			g.plats[i].Platform.Endpoints = []manifest.Endpoint{
				named("chat_completions", "POST", "/v1/chat/completions", "openai.chat", "usage"),
				named("embeddings", "POST", "/v1/embeddings", "openai.embeddings", "usage"),
				named("responses", "POST", "/v1/responses", "openai.responses", "usage"),
				ws,
				named("images_generations", "POST", "/v1/images/generations", "openai.images", "usage"),
				named("images_edits", "POST", "/v1/images/edits", "openai.images_edit", "usage"),
			}
		}
	}
	g.plats = append(g.plats, core.PlatformBinding{Builtin: true, Platform: manifest.Platform{ID: "gemini", Label: manifest.LocalizedText{"en": "Gemini"},
		Endpoints: []manifest.Endpoint{
			named("generate_content", "POST", "/v1beta/models/:model:generateContent", "gemini.generate", "usage"),
			named("stream_generate_content", "POST", "/v1beta/models/:model:streamGenerateContent", "gemini.stream_generate", "usage"),
			named("count_tokens", "POST", "/v1beta/models/:model:countTokens", "gemini.count_tokens", "free"),
			named("embed_content", "POST", "/v1beta/models/:model:embedContent", "gemini.embed", "usage"),
			named("batch_embed_contents", "POST", "/v1beta/models/:model:batchEmbedContents", "gemini.batch_embed", "usage"),
		}}})
	plugin := core.PluginInfo{Key: "gemini"}
	gem = core.AccountTypeBinding{Plugin: plugin, Type: manifest.AccountType{ID: "apikey",
		Platforms: []manifest.AccountPlatform{{Platform: "gemini", Answer: manifest.AnswerPassthrough}}}}
	g.plugins = append(g.plugins, plugin)
	g.types = append(g.types, gem)
	return g, gem
}

// The #26 conversions reach the list an account may tick, each with its
// domain and the declared protocol it is sent upstream as: embeddings,
// images (to a Gemini image model), the WebSocket Responses (through the
// HTTP bridge) and the text protocols; a count protocol is never listed
// (it follows its generation protocol), nor what the type declares.
func TestSelectableProtocolsByTask(t *testing.T) {
	g, gem := taskGen()
	got := map[string][2]string{}
	for _, sp := range selectableProtocols(context.Background(), g, gem.Type, typeProtocols(g, gem, taskConverters{})) {
		got[sp.Protocol] = [2]string{sp.Domain, sp.TargetProtocol}
	}
	require.Equal(t, map[string][2]string{
		"openai.chat":         {"chat", "gemini.generate"},
		"openai.responses":    {"chat", "gemini.generate"},
		"openai.responses_ws": {"chat", "gemini.generate"},
		"anthropic.messages":  {"chat", "gemini.generate"},
		"openai.embeddings":   {"embeddings", "gemini.batch_embed"},
		"openai.images":       {"images", "gemini.generate"},
		"openai.images_edit":  {"images", "gemini.generate"},
	}, got)

	// What the account accepts as extra protocols is the same list.
	serving := typeServing{protocols: typeProtocols(g, gem, taskConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	_, fe := normalizeExtraProtocols(context.Background(), []string{"openai.embeddings", "openai.images", "openai.responses_ws", "anthropic.count_tokens", "gemini.embed"}, serving, nil)
	require.Equal(t, []string{"extra_protocols[3]:invalid", "extra_protocols[4]:native"}, fieldErrors(fe))
}
