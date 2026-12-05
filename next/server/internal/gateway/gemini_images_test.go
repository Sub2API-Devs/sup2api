package gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// gemImageModel is the Gemini image model the test upstream draws with.
const gemImageModel = "gemini-3-pro-image"

// geminiImageAnswer is a Gemini image model's answer: a thought image (a
// draft), a word and the image, in one JSON body or as a stream.
func geminiImageAnswer(w http.ResponseWriter, path string) {
	const (
		draft = `{"inlineData":{"mimeType":"image/png","data":"ZHJhZnQ="},"thought":true}`
		word  = `{"text":"Here it is."}`
		image = `{"inlineData":{"mimeType":"image/png","data":"aGk="}}`
		usage = `"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":1290,"totalTokenCount":1299,` +
			`"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290}]},"modelVersion":"` + gemImageModel + `"`
	)
	chunk := func(parts, rest string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[` + parts + `]}` + rest + `}]`
	}
	if strings.HasSuffix(path, ":generateContent") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chunk(draft+","+word+","+image, `,"finishReason":"STOP"`) + "," + usage + "}"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	sseData(w, "", chunk(draft, "")+"}")
	sseData(w, "", chunk(word, "")+"}")
	sseData(w, "", chunk(image, `,"finishReason":"STOP"`)+","+usage+"}")
}

// An OpenAI image client served by a Gemini account through the IR: the
// prompt (and the edit's images) go to the image model as a Gemini request
// asking for an image, the answer comes back as the image API's without the
// model's draft, and the record bills the Gemini answer.
func TestImagesToGemini(t *testing.T) {
	e, u := embedConvEnv(t, "gemini", "openai.images", "openai.images_edit")
	e.pricer.rules[gemImageModel] = &core.PriceRule{ID: 13, Model: gemImageModel, Mode: "visual"}
	for _, c := range []struct {
		path, protocol, event string
		body                  map[string]any
		parts                 int
	}{
		{"/v1/images/generations", "openai.images", "image_generation.completed",
			map[string]any{"model": gemImageModel, "prompt": "a red fox", "size": "1536x1024"}, 1},
		{"/v1/images/edits", "openai.images_edit", "image_edit.completed", map[string]any{"model": gemImageModel, "prompt": "add a hat",
			"images": []any{map[string]any{"image_url": "data:image/png;base64,iVBORw0KGgo="}}}, 2},
	} {
		r := e.post(c.path, c.body, bearer())
		require.Equal(t, 200, r.status, "%s: %s", c.path, r.body)
		j := r.json()
		assert.Equal(t, "aGk=", j.Get("data.0.b64_json").String(), string(r.body))
		assert.Equal(t, int64(1), j.Get("data.#").Int(), string(r.body))
		assert.Equal(t, int64(1299), j.Get("usage.total_tokens").Int(), string(r.body))
		assert.NotContains(t, string(r.body), "ZHJhZnQ=")
		up := u.last()
		assert.True(t, strings.HasSuffix(up.path, "/models/"+gemImageModel+":generateContent"), up.path)
		assert.Equal(t, `["IMAGE"]`, gjson.GetBytes(up.body, "generationConfig.responseModalities").Raw, string(up.body))
		assert.Equal(t, int64(c.parts), gjson.GetBytes(up.body, "contents.0.parts.#").Int(), string(up.body))
		rec := e.record()
		assert.True(t, rec.Success && rec.Billable, "%+v", rec)
		assert.Equal(t, c.protocol, rec.Protocol)
		assert.Equal(t, "gemini.generate", rec.UpstreamProtocol)
		assert.Equal(t, int64(9), rec.Tokens.Input)
		assert.Equal(t, int64(1290), rec.Tokens.Output)
		// The Gemini rules read the IMAGE share of candidatesTokensDetails (#26 C1).
		assert.Equal(t, int64(1290), rec.Tokens.ImageOutput)
		assert.Equal(t, int64(0), rec.Tokens.ImageInput)

		c.body["stream"] = true
		r = e.post(c.path, c.body, bearer())
		require.Equal(t, 200, r.status, "%s stream: %s", c.path, r.body)
		out := string(r.body)
		assert.True(t, strings.HasPrefix(r.header.Get("Content-Type"), "text/event-stream"), r.header.Get("Content-Type"))
		assert.Contains(t, out, "event: "+c.event+"\n")
		assert.Contains(t, out, `"b64_json":"aGk="`)
		assert.NotContains(t, out, "ZHJhZnQ=")
		assert.Equal(t, 1, strings.Count(out, "event: "))
		assert.True(t, strings.Contains(u.last().path, ":streamGenerateContent"), u.last().path)
		rec = e.record()
		assert.True(t, rec.Success && rec.Stream && rec.Billable, "%+v", rec)
		assert.Equal(t, int64(1290), rec.Tokens.Output)
		assert.Equal(t, int64(1290), rec.Tokens.ImageOutput)
	}

	// Gemini draws one image a request: n > 1 is the client's error, and
	// nothing goes upstream.
	n := len(u.calls)
	r := e.post("/v1/images/generations", map[string]any{"model": gemImageModel, "prompt": "foxes", "n": 2}, bearer())
	assert.Equal(t, 400, r.status, string(r.body))
	assert.Contains(t, r.json().Get("error.message").String(), "only one image per request", string(r.body))
	assert.Len(t, u.calls, n)
}
