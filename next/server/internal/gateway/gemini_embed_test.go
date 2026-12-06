package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/gemini"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

const (
	embedModel = "gemini-embedding-001"
	// embedNoUsage is a model whose embeddings the test upstream answers
	// without usageMetadata, as an upstream that strips it would.
	embedNoUsage = "embedding-no-usage"
)

var (
	embedBody      = json.RawMessage(`{"content":{"parts":[{"text":"alpha"},{"text":"beta"}]},"taskType":"RETRIEVAL_QUERY"}`)
	batchEmbedBody = json.RawMessage(`{"requests":[{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"alpha"}]}},` +
		`{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"beta"}]}}]}`)
)

// geminiTestPath is /<version>/models/<model><method> with the version the
// gemini preset sends (gemini.Version): the one the Gemini client called.
func geminiTestPath(m *pluginv1.RequestMeta, method string) string {
	return "/" + gemini.Version(m) + "/models/" + m.GetModel() + method
}

// geminiEmbedAnswer is Google's answer to embedContent ({embedding}) and
// batchEmbedContents ({embeddings}), with usageMetadata.promptTokenCount
// unless the model is embedNoUsage.
func geminiEmbedAnswer(w http.ResponseWriter, path string) {
	out := `{"embedding":{"values":[0.1,0.2]}`
	if strings.HasSuffix(path, ":batchEmbedContents") {
		out = `{"embeddings":[{"values":[0.1]},{"values":[0.2]}]`
	}
	if !strings.Contains(path, embedNoUsage) {
		out += `,"usageMetadata":{"promptTokenCount":7}`
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(out + "}"))
}

// embedEnv is apiEnv with prices for the embedding models.
func embedEnv(t *testing.T) (*env, *apiUpstream, *fakePlatform) {
	e, u, _, gp := apiEnv(t)
	e.pricer.mu.Lock()
	for _, m := range []string{embedModel, embedNoUsage} {
		e.pricer.rules[m] = &core.PriceRule{ID: 10, Model: m, Mode: "visual"}
	}
	e.pricer.mu.Unlock()
	return e, u, gp
}

// embedContent and batchEmbedContents go upstream on the version the client
// called, with the body as it is, and are billed on the answer's
// usageMetadata.promptTokenCount.
func TestGeminiEmbedEndpoints(t *testing.T) {
	e, u, gp := embedEnv(t)
	key := map[string]string{"x-goog-api-key": testKey}
	for _, version := range []string{gemini.VersionV1Beta, gemini.VersionV1} {
		for _, c := range []struct {
			method, protocol, answer string
			body                     json.RawMessage
		}{
			{":embedContent", gemini.ProtocolEmbed, "embedding.values", embedBody},
			{":batchEmbedContents", gemini.ProtocolBatchEmbed, "embeddings.1.values", batchEmbedBody},
		} {
			path := "/" + version + "/models/" + embedModel + c.method
			r := e.post(path, c.body, key)
			require.Equal(t, 200, r.status, string(r.body))
			assert.True(t, r.json().Get(c.answer).IsArray(), string(r.body))
			up := u.last()
			assert.Equal(t, path, up.path)
			assert.JSONEq(t, string(c.body), string(up.body))
			m := gp.builds[len(gp.builds)-1].GetMeta()
			assert.Equal(t, c.protocol, m.GetProtocol())
			assert.Equal(t, embedModel, m.GetModel())
			rec := e.record()
			assert.True(t, rec.Success && rec.Billable, "%s %+v", path, rec)
			assert.Equal(t, c.protocol, rec.Protocol)
			assert.Equal(t, "/"+version+"/models/:model"+c.method, rec.Endpoint)
			assert.Equal(t, embedModel, rec.Model)
			assert.Equal(t, core.UsageTokens{Input: 7}, rec.Tokens)
		}
	}
}

// An answer without usageMetadata is unreported like any answer the core
// reads no usage from (CONTRACTS §25.3): the client keeps it, the record
// is free.
func TestGeminiEmbedWithoutUsage(t *testing.T) {
	e, _, _ := embedEnv(t)
	r := e.post("/v1beta/models/"+embedNoUsage+":embedContent", embedBody, map[string]string{"x-goog-api-key": testKey})
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	assert.False(t, rec.Billable)
	assert.Equal(t, core.UsageErrorUnreported, rec.ErrorType)
	assert.Equal(t, core.UsageExtractUnreported, rec.UsageExtract)
}

// The pre-charge estimate of both methods counts the texts of every
// content (request.promptTextPaths), on both versions.
func TestGeminiEmbedPromptText(t *testing.T) {
	bodies := map[string]json.RawMessage{gemini.ProtocolEmbed: embedBody, gemini.ProtocolBatchEmbed: batchEmbedBody}
	var seen int
	for _, p := range platforms.Builtin() {
		for _, ep := range p.Endpoints {
			body, ok := bodies[ep.Protocol]
			if !ok {
				continue
			}
			seen++
			assert.Equal(t, "alpha\nbeta", extractPromptText(body, ep.Request.PromptTextPaths, 0), ep.ID)
		}
	}
	assert.Equal(t, 4, seen)
}

// embedConvEnv is a group whose one account is of the given plugin (openai
// account 11 or gemini account 21) and serves protocols through
// conversion.
func embedConvEnv(t *testing.T, plugin string, protocols ...string) (*env, *apiUpstream) {
	u := newAPIUpstream(t)
	p := apiPlatform(u)
	id := map[string]int64{"openai": 11, "gemini": 21}[plugin]
	e := newEnv(t, func(e *env) {
		e.conv = convert.Default()
		e.addAccountType(plugin, "apikey", p, manifest.AccountPlatform{Platform: plugin, Answer: manifest.AnswerPassthrough})
		e.accounts.addTyped(testGroup, id, 99, plugin+"-acct", plugin, "apikey")
		e.accounts.serveOn(id, protocols...)
		for _, m := range []string{embedModel, "text-embedding-3-small"} {
			e.pricer.rules[m] = &core.PriceRule{ID: 10, Model: m, Mode: "visual"}
		}
	})
	return e, u
}

// An OpenAI embeddings client served by a Gemini account: the request goes
// to batchEmbedContents with the model in every request, the answer comes
// back as OpenAI's, and the record bills the Gemini answer's usage.
func TestEmbeddingsToGemini(t *testing.T) {
	e, u := embedConvEnv(t, "gemini", "openai.embeddings")
	r := e.post("/v1/embeddings", map[string]any{"model": embedModel, "input": []string{"alpha", "beta"}, "dimensions": 8}, bearer())
	require.Equal(t, 200, r.status, string(r.body))
	j := r.json()
	assert.Equal(t, "list", j.Get("object").String(), string(r.body))
	assert.Equal(t, "[0.1]", j.Get("data.0.embedding").Raw)
	assert.Equal(t, int64(1), j.Get("data.1.index").Int())
	assert.Equal(t, int64(7), j.Get("usage.prompt_tokens").Int())
	up := u.last()
	assert.True(t, strings.HasSuffix(up.path, "/models/"+embedModel+":batchEmbedContents"), up.path)
	assert.JSONEq(t, `{"requests":[{"model":"models/`+embedModel+`","content":{"parts":[{"text":"alpha"}]},"outputDimensionality":8},`+
		`{"model":"models/`+embedModel+`","content":{"parts":[{"text":"beta"}]},"outputDimensionality":8}]}`, string(up.body))
	rec := e.record()
	assert.True(t, rec.Success && rec.Billable, "%+v", rec)
	assert.Equal(t, "openai.embeddings", rec.Protocol)
	assert.Equal(t, gemini.ProtocolBatchEmbed, rec.UpstreamProtocol)
	assert.Equal(t, core.UsageTokens{Input: 7}, rec.Tokens)

	// Token ids cannot be converted: the client hears it, nothing goes
	// upstream.
	n := len(u.calls)
	r = e.post("/v1/embeddings", map[string]any{"model": embedModel, "input": []int{1, 2}}, bearer())
	assert.Equal(t, 400, r.status, string(r.body))
	assert.Len(t, u.calls, n)
}

// A Gemini embedContent client served by an OpenAI account.
func TestGeminiEmbedToOpenAI(t *testing.T) {
	e, u := embedConvEnv(t, "openai", gemini.ProtocolEmbed, gemini.ProtocolBatchEmbed)
	key := map[string]string{"x-goog-api-key": testKey}
	r := e.post("/v1beta/models/text-embedding-3-small:embedContent", embedBody, key)
	require.Equal(t, 200, r.status, string(r.body))
	assert.JSONEq(t, `{"embedding":{"values":[0.1]},"usageMetadata":{"promptTokenCount":5}}`, string(r.body))
	up := u.last()
	assert.Equal(t, "/v1/embeddings", up.path)
	assert.JSONEq(t, `{"model":"text-embedding-3-small","input":["alpha\nbeta"]}`, string(up.body))
	rec := e.record()
	assert.True(t, rec.Success && rec.Billable, "%+v", rec)
	assert.Equal(t, gemini.ProtocolEmbed, rec.Protocol)
	assert.Equal(t, "openai.embeddings", rec.UpstreamProtocol)
	assert.Equal(t, core.UsageTokens{Input: 5}, rec.Tokens)

	r = e.post("/v1beta/models/text-embedding-3-small:batchEmbedContents", json.RawMessage(
		`{"requests":[{"model":"models/text-embedding-3-small","content":{"parts":[{"text":"one"}]}}]}`), key)
	require.Equal(t, 200, r.status, string(r.body))
	assert.JSONEq(t, `{"embeddings":[{"values":[0.1]}],"usageMetadata":{"promptTokenCount":5}}`, string(r.body))
	assert.Equal(t, gemini.ProtocolBatchEmbed, e.record().Protocol)
}
