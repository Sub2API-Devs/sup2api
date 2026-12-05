package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// A Gemini image model (ai.google.dev/gemini-api/docs/image-generation): a
// generateContent request whose generationConfig.responseModalities asks for
// IMAGE is answered with a thought image (the model's draft, thought: true),
// a sentence and the image, with the image's tokens under
// candidatesTokensDetails. imageConfig is checked as Google documents it
// (aspectRatio and imageSize of the listed values, nothing else); a request
// out of it is a 400 INVALID_ARGUMENT, as Google refuses it.

// mockThoughtImage is the base64 of the draft ("draft").
const mockThoughtImage = "ZHJhZnQ="

// geminiImageTokens are the output tokens of one image (1290 at 1K).
const geminiImageTokens = 1290

var (
	geminiAspectRatios = []string{"1:1", "1:4", "4:1", "1:8", "8:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}
	geminiImageSizes   = []string{"512", "1K", "2K", "4K"}
)

// geminiImageConfig is the generationConfig of a request, as far as image
// output goes.
type geminiImageConfig struct {
	GenerationConfig struct {
		ResponseModalities []string                   `json:"responseModalities"`
		ImageConfig        map[string]json.RawMessage `json:"imageConfig"`
	} `json:"generationConfig"`
}

// geminiImageRequest reports a request asking for images; problem is why
// Google would refuse its imageConfig, "" when it would not.
func geminiImageRequest(body []byte) (image bool, problem string) {
	var c geminiImageConfig
	_ = json.Unmarshal(body, &c)
	for _, m := range c.GenerationConfig.ResponseModalities {
		if strings.EqualFold(m, "IMAGE") {
			image = true
		}
	}
	for k, raw := range c.GenerationConfig.ImageConfig {
		var v string
		_ = json.Unmarshal(raw, &v)
		switch {
		case k == "aspectRatio" && !slices.Contains(geminiAspectRatios, v),
			k == "imageSize" && !slices.Contains(geminiImageSizes, v):
			return image, fmt.Sprintf("mock: invalid value at 'generation_config.image_config.%s' (%s)", k, raw)
		case k != "aspectRatio" && k != "imageSize":
			return image, "mock: unknown name \"" + k + "\" at 'generation_config.image_config'"
		}
	}
	return image, ""
}

// geminiImage answers an image request: one JSON body, or three stream
// chunks (the draft, the sentence, the image with the finish and usage).
func (s *server) geminiImage(w http.ResponseWriter, r *http.Request, id int64, b behaviour, model string, stream bool, problem string) {
	if problem != "" {
		s.setStatus(id, 400)
		geminiError(w, 400, "INVALID_ARGUMENT", problem)
		return
	}
	s.setStatus(id, 200)
	w.Header().Set("x-mock-request-id", strconv.FormatInt(id, 10))
	respID := fmt.Sprintf("mock-%d-%06d", id, rand.IntN(1000000))
	draft := map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": mockThoughtImage}, "thought": true}
	text := map[string]any{"text": "Here is the image."}
	image := map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": mockImage}}
	usage := geminiUsage(b.usage, geminiImageTokens, 0)
	usage["candidatesTokensDetails"] = []any{map[string]any{"modality": "IMAGE", "tokenCount": geminiImageTokens}}
	usage["promptTokensDetails"] = []any{map[string]any{"modality": "TEXT", "tokenCount": b.usage.InputTokens}}
	event := func(finish string, parts ...any) map[string]any {
		c := map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "index": 0}
		ev := map[string]any{"candidates": []any{c}, "modelVersion": model, "responseId": respID}
		if finish != "" {
			c["finishReason"] = finish
			ev["usageMetadata"] = usage
		}
		return ev
	}
	if !stream {
		writeJSON(w, 200, event("STOP", draft, text, image))
		return
	}
	events := []map[string]any{event("", draft), event("", text), event("STOP", image)}
	if r.URL.Query().Get("alt") != "sse" {
		geminiStreamJSON(w, r, events, b.chunkDelay)
		return
	}
	sw := startSSE(w, r, b.chunkDelay)
	for _, ev := range events {
		if !sw.send("", ev) {
			return
		}
	}
}
