package main

import (
	"encoding/json"
	"testing"
)

// A Gemini request asking for images gets a Gemini image model's answer:
// the thought image, a sentence and the image, with the image tokens; an
// imageConfig Google would refuse is a 400.
func TestGeminiImage(t *testing.T) {
	_, srv := newTestServer(t)
	key := map[string]string{"x-goog-api-key": "AIza-mock-1", "x-mock-chunk-delay-ms": "1"}
	body := `{"contents":[{"role":"user","parts":[{"text":"a cat"}]}],"generationConfig":{"responseModalities":["IMAGE"],` +
		`"imageConfig":{"aspectRatio":"3:2","imageSize":"2K"}}}`

	m := decode(t, post(t, srv, "/v1beta/models/gemini-3-pro-image:generateContent", key, body))
	parts := get(m, "candidates").([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 3 || parts[0].(map[string]any)["thought"] != true || get(parts[2], "inlineData", "data") != mockImage ||
		num(get(m, "usageMetadata", "candidatesTokenCount")) != geminiImageTokens ||
		get(m, "usageMetadata", "candidatesTokensDetails").([]any)[0].(map[string]any)["modality"] != "IMAGE" {
		t.Fatalf("image = %v", m)
	}

	_, data := sseData(t, post(t, srv, "/v1beta/models/gemini-3-pro-image:streamGenerateContent?alt=sse", key, body))
	var last map[string]any
	_ = json.Unmarshal([]byte(data[len(data)-1]), &last)
	if len(data) != 3 || get(last, "candidates").([]any)[0].(map[string]any)["finishReason"] != "STOP" ||
		num(get(last, "usageMetadata", "candidatesTokenCount")) != geminiImageTokens {
		t.Fatalf("image stream = %v", data)
	}

	for _, bad := range []string{`{"aspectRatio":"7:4"}`, `{"imageSize":"2k"}`, `{"outputMimeType":"image/webp"}`} {
		b := `{"contents":[{"role":"user","parts":[{"text":"a cat"}]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":` + bad + `}}`
		resp := post(t, srv, "/v1beta/models/gemini-3-pro-image:generateContent", key, b)
		if e := decode(t, resp); resp.StatusCode != 400 || get(e, "error", "status") != "INVALID_ARGUMENT" {
			t.Fatalf("%s = %d %v", bad, resp.StatusCode, e)
		}
	}
}
