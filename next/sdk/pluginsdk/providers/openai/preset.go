package openai

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/standard"
)

// Protocol ids of the built-in openai platform (sdk/platforms/openai.json).
const (
	ProtocolChat           = "openai.chat"
	ProtocolResponses      = "openai.responses"
	ProtocolResponsesWS    = "openai.responses_ws"
	ProtocolEmbeddings     = "openai.embeddings"
	ProtocolImages         = "openai.images"
	ResponsesWebSocketBeta = "responses_websockets=2026-02-06" // openai-beta of the websocket handshake
)

// The paths of openai.images below the API's /v1, as the built-in
// generations and edits endpoints have them.
var (
	imagesGenerationsPath = imagesPath(platforms.EndpointImagesGenerations)
	imagesEditsPath       = imagesPath(platforms.EndpointImagesEdits)
)

func imagesPath(id string) string {
	e, _ := platforms.Endpoint(manifest.PlatformOpenAI, id)
	return strings.TrimPrefix(e.Path, "/v1")
}

// ImagesPath is the path of openai.images on the endpoint id below the
// API's /v1, as the built-in endpoint has it: /images/edits on
// platforms.EndpointImagesEdits, /images/generations on any other id (the
// generations endpoint, or "" from a core that names none).
func ImagesPath(endpoint string) string {
	if endpoint == platforms.EndpointImagesEdits {
		return imagesEditsPath
	}
	return imagesGenerationsPath
}

// APIKey is an OpenAI API key account type: Bearer key on
// https://api.openai.com (a trailing /v1 not repeated), chat completions
// with the usage of a stream requested, responses over HTTP and websocket,
// embeddings, image generations and edits by the upstream endpoint (JSON
// bodies, forwarded as they are: their stream reports its usage unasked),
// the OpenAI error policy, a one-token chat test (and the cheapest request
// of responses, embeddings and image generations for an account serving
// those) and the model listing. It filters no request field.
func APIKey(id string) standard.Type {
	return standard.Type{
		ID:              id,
		Spec:            spec(),
		Auth:            standard.Auth{Header: "authorization", Prefix: "Bearer "},
		Headers:         []standard.Header{standard.Set("content-type", standard.Fixed("application/json"))},
		Routes:          routes(),
		DefaultProtocol: ProtocolChat,
		Classify:        Policy,
		Test:            &standard.Test{Protocol: ProtocolChat, Model: "gpt-4o-mini", Body: func(m string) string { return ChatPingBody(m, 1) }},
		Tests: []standard.Test{
			{Protocol: ProtocolResponses, Model: "gpt-4o-mini", Body: ResponsesPingBody},
			{Protocol: ProtocolEmbeddings, Model: "text-embedding-3-small", Body: EmbeddingsPingBody},
			{Protocol: ProtocolImages, Model: "gpt-image-1-mini", Body: ImagesPingBody},
		},
		Models: &apikey.ModelList{Path: "/v1/models", IdsPath: "data.#.id"},
	}
}

// spec is the credential rule of an OpenAI key. The non-string key keeps
// code "pattern" and this wording: the frozen golden cases ("validate
// non-string key") pin them.
func spec() apikey.Spec {
	return apikey.Spec{
		DefaultBaseURL: "https://api.openai.com",
		Versions:       []string{"/v1"},
		Texts: apikey.Texts{
			UnsupportedAccountType: apikey.UnsupportedAccountTypeText,
			KeyNotString:           "API key must be a string / api_key 必须是字符串",
		},
	}
}

// routes are the OpenAI API's paths of the protocols.
func routes() map[string]standard.Route {
	return map[string]standard.Route{
		ProtocolChat:      {Path: standard.Path("/v1/chat/completions"), Edit: IncludeStreamUsage},
		ProtocolResponses: {Path: standard.Path("/v1/responses")},
		ProtocolResponsesWS: {
			Path:      standard.Path("/v1/responses"),
			WebSocket: true,
			Headers:   []standard.Header{standard.AppendTo("openai-beta", standard.Fixed(ResponsesWebSocketBeta))},
		},
		ProtocolEmbeddings: {Path: standard.Path("/v1/embeddings")},
		ProtocolImages:     {Path: func(r *standard.Request) string { return "/v1" + ImagesPath(r.Endpoint) }},
	}
}

// IncludeStreamUsage is the edit of a chat completion: a stream asks for
// the usage chunk (stream_options.include_usage), which the host's usage
// rules read; without it the host reads no usage. A stream is meta.stream
// or a body the core made stream (Request.Stream, pluginsdk.RequestStream).
func IncludeStreamUsage(d *jsonedit.Doc, r *standard.Request) {
	if r.Stream {
		d.Set("stream_options.include_usage", []byte("true"))
	}
}
