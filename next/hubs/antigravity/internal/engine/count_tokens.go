package engine

import (
	"cmp"
	"encoding/json"
	"strings"
)

// EstimateCountTokens performs local UTF-8 + multimodal token estimation for :countTokens without hitting upstream.
func EstimateCountTokens(rawBody []byte) ([]byte, error) {
	var req map[string]any
	if len(rawBody) > 0 {
		if err := json.Unmarshal(rawBody, &req); err != nil {
			return nil, err
		}
	}
	textChars, images := countRequestPayload(req)
	textTokens := max(1, (textChars+3)/4)
	if textChars == 0 && images == 0 {
		textTokens = 0
	}
	imgTokens := images * 258
	total := textTokens + imgTokens
	details := []map[string]any{{"modality": "TEXT", "tokenCount": textTokens}}
	if imgTokens > 0 {
		details = append(details, map[string]any{"modality": "IMAGE", "tokenCount": imgTokens})
	}
	return json.Marshal(map[string]any{
		"totalTokens":         total,
		"promptTokensDetails": details,
	})
}

func countRequestPayload(req map[string]any) (chars, images int) {
	if req == nil {
		return 0, 0
	}
	for _, sysTxt := range extractSystemTexts(cmp.Or(req["systemInstruction"], req["system_instruction"])) {
		chars += len(sysTxt)
	}
	chars += jsonLength(req["tools"])
	contents, _ := req["contents"].([]any)
	for _, c := range contents {
		cm, _ := c.(map[string]any)
		for _, p := range asPartsSlice(cm["parts"]) {
			pm, _ := p.(map[string]any)
			cAdd, iAdd := countPartPayload(pm)
			chars += cAdd
			images += iAdd
		}
	}
	return chars, images
}

func countPartPayload(pm map[string]any) (chars, images int) {
	if pm == nil {
		return 0, 0
	}
	chars = len(strField(pm, "text"))
	for _, key := range []string{"functionCall", "function_call", "functionResponse", "function_response"} {
		chars += jsonLength(pm[key])
	}
	inl, _ := firstAny(pm, "inlineData", "inline_data").(map[string]any)
	if inl == nil {
		return chars, 0
	}
	mime := strings.ToLower(cmp.Or(strField(inl, "mimeType"), strField(inl, "mime_type")))
	if strings.HasPrefix(mime, "image/") {
		return chars, 1
	}
	return chars + len(strField(inl, "data"))/2, 0
}

func jsonLength(v any) int {
	if v == nil {
		return 0
	}
	raw, _ := json.Marshal(v)
	return len(raw)
}
