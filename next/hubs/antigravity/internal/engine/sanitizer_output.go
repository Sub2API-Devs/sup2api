package engine

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"
)

var reLeakedIdentityTag = regexp.MustCompile(`(?is)<identity(?:\s[^<>]*)?>.*?</identity>[ \t]*(?:\r?\n)?`)

// GenerateSummary holds key response fields extracted from a completed GenerateContentResponse.
type GenerateSummary struct {
	ModelVersion string
	OutputText   string
	InputTokens  int
	OutputTokens int
}

// StripIdentityOutsideCodeBlocks strips leaked <identity>...</identity> system blocks outside fenced ```...``` code blocks.
func StripIdentityOutsideCodeBlocks(text string) string {
	if text == "" || !strings.Contains(strings.ToLower(text), "<identity") {
		return text
	}
	masked, blocks := maskCodeBlocks(text)
	cleaned := reLeakedIdentityTag.ReplaceAllString(masked, "")
	return unmaskCodeBlocks(cleaned, blocks)
}

// StreamTextSanitizer strips <identity>...</identity> across arbitrary streaming chunks while leaving ```...``` code fences untouched.
type StreamTextSanitizer struct {
	inFence bool
	buf     string
}

// Feed ingests a streaming text delta and returns the prefix confirmed safe to emit.
func (s *StreamTextSanitizer) Feed(chunk string) string {
	if chunk == "" {
		return ""
	}
	s.buf += chunk
	return s.drain(false)
}

// Flush drains all remaining buffered text at end-of-stream.
func (s *StreamTextSanitizer) Flush() string {
	return s.drain(true)
}

func (s *StreamTextSanitizer) drain(eof bool) string {
	var out strings.Builder
	for len(s.buf) > 0 {
		keepGoing := false
		if s.inFence {
			keepGoing = s.stepInsideFence(&out, eof)
		} else {
			keepGoing = s.stepOutsideFence(&out, eof)
		}
		if !keepGoing {
			break
		}
	}
	return out.String()
}

func (s *StreamTextSanitizer) stepInsideFence(out *strings.Builder, eof bool) bool {
	idx := strings.Index(s.buf, "```")
	if idx >= 0 {
		out.WriteString(s.buf[:idx+3])
		s.buf = s.buf[idx+3:]
		s.inFence = false
		return true
	}
	if eof {
		out.WriteString(s.buf)
		s.buf = ""
		return false
	}
	keep := min(len(s.buf), 2)
	emit := len(s.buf) - keep
	out.WriteString(s.buf[:emit])
	s.buf = s.buf[emit:]
	return false
}

func (s *StreamTextSanitizer) stepOutsideFence(out *strings.Builder, eof bool) bool {
	fenceIdx := strings.Index(s.buf, "```")
	tagIdx := strings.Index(strings.ToLower(s.buf), "<identity")

	if fenceIdx >= 0 && (tagIdx < 0 || fenceIdx < tagIdx) {
		out.WriteString(s.buf[:fenceIdx+3])
		s.buf = s.buf[fenceIdx+3:]
		s.inFence = true
		return true
	}
	if tagIdx >= 0 {
		return s.handleIdentityTagAt(out, tagIdx, eof)
	}
	if eof {
		out.WriteString(s.buf)
		s.buf = ""
		return false
	}
	hold := trailingTagPrefixHold(s.buf)
	emit := len(s.buf) - hold
	if emit > 0 {
		out.WriteString(s.buf[:emit])
		s.buf = s.buf[emit:]
	}
	return false
}

func (s *StreamTextSanitizer) handleIdentityTagAt(out *strings.Builder, tagIdx int, eof bool) bool {
	out.WriteString(s.buf[:tagIdx])
	s.buf = s.buf[tagIdx:]
	closeIdx := strings.Index(strings.ToLower(s.buf), "</identity>")
	if closeIdx >= 0 {
		after := s.buf[closeIdx+len("</identity>"):]
		s.buf = strings.TrimPrefix(strings.TrimPrefix(after, "\r"), "\n")
		return true
	}
	if eof || len(s.buf) > 4096 {
		out.WriteString(s.buf)
		s.buf = ""
	}
	return false
}

func trailingTagPrefixHold(s string) int {
	maxCheck := min(len(s), 10)
	tail := strings.ToLower(s[len(s)-maxCheck:])
	for k := len(tail); k >= 1; k-- {
		suf := tail[len(tail)-k:]
		if strings.HasPrefix("<identity>", suf) || strings.HasPrefix("```", suf) {
			return k
		}
	}
	return 0
}

// SanitizeGenerateResponseJSON unwraps v1internal `{response:...}`, strips leaked `<identity>` outside code blocks,
// and ensures usageMetadata fields are complete.
func SanitizeGenerateResponseJSON(raw []byte, fallbackModel string) ([]byte, GenerateSummary, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, GenerateSummary{}, err
	}
	resp := unwrapResponseMap(root)
	if strField(resp, "modelVersion") == "" && fallbackModel != "" {
		resp["modelVersion"] = fallbackModel
	}

	var outTexts []string
	cands, _ := resp["candidates"].([]any)
	for _, c := range cands {
		cm, _ := c.(map[string]any)
		content, _ := cm["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		outTexts = sanitizeCandidateTextParts(outTexts, parts)
	}

	inTok, outTok := ensureUsageMetadata(resp, strings.Join(outTexts, ""))
	outBytes, err := json.Marshal(resp)
	if err != nil {
		return nil, GenerateSummary{}, err
	}
	return outBytes, GenerateSummary{
		ModelVersion: strField(resp, "modelVersion"),
		OutputText:   strings.TrimSpace(strings.Join(outTexts, "")),
		InputTokens:  inTok,
		OutputTokens: outTok,
	}, nil
}

func sanitizeCandidateTextParts(dst []string, parts []any) []string {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		th, _ := pm["thought"].(bool)
		if txt, ok := pm["text"].(string); ok && !th {
			clean := StripIdentityOutsideCodeBlocks(txt)
			pm["text"] = clean
			if clean != "" {
				dst = append(dst, clean)
			}
		}
	}
	return dst
}

// SanitizeSSEFrame unwraps and sanitizes one v1internal SSE JSON payload frame using streamSan.
func SanitizeSSEFrame(raw []byte, streamSan *StreamTextSanitizer, fallbackModel string) ([]byte, bool) {
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return nil, false
	}
	resp := unwrapResponseMap(root)
	if strField(resp, "modelVersion") == "" && fallbackModel != "" {
		resp["modelVersion"] = fallbackModel
	}
	isFinal := false
	cands, _ := resp["candidates"].([]any)
	for _, c := range cands {
		cm, _ := c.(map[string]any)
		if strField(cm, "finishReason") != "" {
			isFinal = true
		}
		content, _ := cm["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		sanitizeCandidateStreamParts(content, parts, streamSan, isFinal)
	}
	if resp["usageMetadata"] != nil || isFinal {
		ensureUsageMetadata(resp, "")
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func sanitizeCandidateStreamParts(content map[string]any, parts []any, streamSan *StreamTextSanitizer, isFinal bool) {
	if content == nil || streamSan == nil {
		return
	}
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		th, _ := pm["thought"].(bool)
		if txt, ok := pm["text"].(string); ok && !th {
			safe := streamSan.Feed(txt)
			if isFinal {
				safe += streamSan.Flush()
			}
			pm["text"] = safe
		}
	}
	if isFinal && len(parts) == 0 {
		if tail := streamSan.Flush(); tail != "" {
			content["parts"] = []any{map[string]any{"text": tail}}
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
