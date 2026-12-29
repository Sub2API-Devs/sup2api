package engine

import (
	"encoding/json"
	"strings"
)

// GenerateSummary holds key response fields extracted from a completed GenerateContentResponse.
type GenerateSummary struct {
	ModelVersion string
	OutputText   string
	InputTokens  int
	OutputTokens int
}

// sanitizeGenerateResponse unwraps v1internal `{response:...}`, removes what leaked of agy's own setup outside
// code blocks, and ensures usageMetadata fields are complete.
func (e *Engine) sanitizeGenerateResponse(root map[string]any, fallbackModel string) ([]byte, GenerateSummary, error) {
	resp := unwrapResponseMap(root)
	if strField(resp, "modelVersion") == "" && fallbackModel != "" {
		resp["modelVersion"] = fallbackModel
	}
	var outText strings.Builder
	cands, _ := resp["candidates"].([]any)
	for _, c := range cands {
		cm, _ := c.(map[string]any)
		content, _ := cm["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		if len(parts) == 0 {
			continue
		}
		san := newPartSanitizer(e.accountsDir())
		parts = san.flush(sanitizeParts(san, parts))
		content["parts"] = parts
		appendAnswerText(&outText, parts)
	}

	inTok, outTok := ensureUsageMetadata(resp, outText.String())
	outBytes, err := json.Marshal(resp)
	if err != nil {
		return nil, GenerateSummary{}, err
	}
	return outBytes, GenerateSummary{
		ModelVersion: strField(resp, "modelVersion"),
		OutputText:   strings.TrimSpace(outText.String()),
		InputTokens:  inTok,
		OutputTokens: outTok,
	}, nil
}

func sanitizeParts(san *partSanitizer, parts []any) []any {
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		if pm, _ := p.(map[string]any); pm != nil {
			out = san.add(out, pm)
		}
	}
	return out
}

func appendAnswerText(dst *strings.Builder, parts []any) {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if thought, _ := pm["thought"].(bool); !thought {
			dst.WriteString(strField(pm, "text"))
		}
	}
}

func unwrapResponseMap(root map[string]any) map[string]any {
	if inner, ok := root["response"].(map[string]any); ok && inner != nil {
		return inner
	}
	return root
}

func ensureUsageMetadata(resp map[string]any, outText string) (promptTok, candTok int) {
	um, _ := resp["usageMetadata"].(map[string]any)
	if um == nil {
		um = map[string]any{}
		resp["usageMetadata"] = um
	}
	promptTok = intField(um, "promptTokenCount")
	candTok = intField(um, "candidatesTokenCount")
	thoughtTok := intField(um, "thoughtsTokenCount")
	if candTok == 0 && len(outText) > 0 {
		candTok = max(1, (len(outText)+3)/4)
	}
	totalTok := intField(um, "totalTokenCount")
	if totalTok < promptTok+candTok+thoughtTok {
		totalTok = promptTok + candTok + thoughtTok
	}
	um["promptTokenCount"] = promptTok
	um["candidatesTokenCount"] = candTok
	um["totalTokenCount"] = totalTok
	if _, ok := um["promptTokensDetails"]; !ok && promptTok > 0 {
		um["promptTokensDetails"] = []map[string]any{{"modality": "TEXT", "tokenCount": promptTok}}
	}
	return promptTok, candTok
}

func intField(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return max(0, int(v))
	case int:
		return max(0, v)
	}
	return 0
}
