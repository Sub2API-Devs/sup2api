package engine

import "strings"

// GenerateSummary holds key response fields of a completed answer.
type GenerateSummary struct {
	ModelVersion string
	OutputText   string
	InputTokens  int
	OutputTokens int
}

func appendAnswerText(dst *strings.Builder, parts []any) {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if thought, _ := pm["thought"].(bool); !thought {
			dst.WriteString(strField(pm, "text"))
		}
	}
}
