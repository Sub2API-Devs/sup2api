package gemini

import (
	"net/url"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/standard"
)

// Protocol ids of the built-in gemini platform (sdk/platforms/gemini.json).
// gemini.generate has a whole and a stream endpoint in each version; the
// request's upstream endpoint picks the method (GenerateMethod) and the
// version (EndpointVersion).
const (
	ProtocolGenerate    = "gemini.generate"
	ProtocolCountTokens = "gemini.count_tokens"
	ProtocolEmbed       = "gemini.embed"
	ProtocolBatchEmbed  = "gemini.batch_embed"
)

// APIKey is a Gemini API key account type: x-goog-api-key on
// https://generativelanguage.googleapis.com (a trailing /v1beta or /v1
// replaced by the upstream endpoint's version), the model of the request's
// metadata in the path of generateContent or streamGenerateContent (SSE),
// whichever the upstream endpoint is, countTokens, embedContent and
// batchEmbedContents (bodies as they are, never converted), the Gemini
// error policy, a one-token generate test (streamed when the core tests a
// stream endpoint, for an account that only serves streamGenerateContent)
// and the model listing.
func APIKey(id string) standard.Type {
	return standard.Type{
		ID:      id,
		Spec:    apikey.Spec{DefaultBaseURL: "https://generativelanguage.googleapis.com", Versions: []string{"/v1beta", "/v1"}},
		Auth:    standard.Auth{Header: "x-goog-api-key"},
		Headers: []standard.Header{standard.Set("content-type", standard.Fixed("application/json"))},
		Routes: map[string]standard.Route{
			ProtocolGenerate:    modelRoute(GenerateMethod),
			ProtocolCountTokens: modelRoute(method("countTokens")),
			ProtocolEmbed:       modelRoute(method("embedContent")),
			ProtocolBatchEmbed:  modelRoute(method("batchEmbedContents")),
		},
		DefaultProtocol: ProtocolGenerate,
		Classify:        Policy,
		Test:            &standard.Test{Protocol: ProtocolGenerate, Model: "gemini-2.5-flash-lite", Body: generatePing},
		Models:          &apikey.ModelList{Path: "/v1beta/models?pageSize=1000", IdsPath: "models.#.name", StripPrefix: "models/"},
	}
}

// generatePing is the test body of gemini.generate (the model is in the
// path).
func generatePing(string) string { return GenerateContentPingBody(1) }

// method is a model method the same on every endpoint of its protocol.
func method(name string) func(endpoint string) string {
	return func(string) string { return name }
}

// modelRoute is a method of a model, /<version>/models/<model>:<method>:
// the version and the method are those of the upstream endpoint
// (EndpointVersion, method), the model the request's meta.model without a
// "models/" prefix, required.
func modelRoute(method func(endpoint string) string) standard.Route {
	return standard.Route{
		Path: func(r *standard.Request) string {
			return "/" + EndpointVersion(r.Endpoint) + "/models/" + url.PathEscape(r.Model) + ":" + method(r.Endpoint)
		},
		Model: standard.Model{FromMeta: true, TrimPrefix: "models/", Required: true, Missing: "model is required (path /v1beta/models/{model}:...)"},
	}
}
