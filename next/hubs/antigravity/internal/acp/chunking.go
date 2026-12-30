package acp

import (
	"math"
	"strings"
	"unicode/utf8"
)

const (
	// agy cuts one user input at about 192 KB when it builds the upstream prompt, so longer input is fed to the
	// session in several turns.
	singlePromptBytes = 172 << 10
	promptChunkBytes  = 166 << 10
	// maxContextTokens is the largest context window of any offered model.
	maxContextTokens = 1_050_000

	chunkFooter = "\n\n(The input continues in the next message. Reply only \"ok\" for now.)"
	finalHeader = "(This is the last part of the input. Answer based on everything sent so far.)\n\n"
)

// splitPromptBlocks divides blocks into the turns they have to be sent in; the last one asks for the answer.
func splitPromptBlocks(blocks []PromptBlock) [][]PromptBlock {
	if textBytes(blocks) <= singlePromptBytes {
		return [][]PromptBlock{blocks}
	}
	var chunks [][]PromptBlock
	var cur []PromptBlock
	room := promptChunkBytes
	for _, b := range blocks {
		for b.Type == "text" && len(b.Text) > room {
			cut := textCut(b.Text, room)
			if part := b.Text[:cut]; part != "" {
				cur = append(cur, PromptBlock{Type: "text", Text: part})
			}
			b.Text = b.Text[cut:]
			chunks = append(chunks, cur)
			cur, room = nil, promptChunkBytes
		}
		if b.Type != "text" || b.Text != "" {
			cur = append(cur, b)
			room -= len(b.Text)
		}
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	last := len(chunks) - 1
	for i := range chunks[:last] {
		chunks[i] = append(chunks[i], PromptBlock{Type: "text", Text: chunkFooter})
	}
	chunks[last] = append([]PromptBlock{{Type: "text", Text: finalHeader}}, chunks[last]...)
	return chunks
}

// textCut returns where to cut text so that at most limit bytes go first: after a line break near the end of that
// range when there is one, and never inside a character.
func textCut(text string, limit int) int {
	limit = min(limit, len(text))
	for limit > 0 && limit < len(text) && !utf8.RuneStart(text[limit]) {
		limit--
	}
	from := limit - limit*15/100
	for _, sep := range []string{"\n\n", "\n"} {
		if i := strings.LastIndex(text[from:limit], sep); i >= 0 {
			return from + i + len(sep)
		}
	}
	return limit
}

func textBytes(blocks []PromptBlock) int {
	total := 0
	for _, b := range blocks {
		total += len(b.Text)
	}
	return total
}

func checkContextBudget(blocks []PromptBlock) error {
	if estimateContextTokens(blocks) <= maxContextTokens {
		return nil
	}
	return &ACPError{Status: 400, Message: "Input exceeds the maximum context window of 1M tokens / 输入超出最大上下文窗口"}
}

func estimateContextTokens(blocks []PromptBlock) int {
	ascii, wide, images := 0, 0, 0
	for _, b := range blocks {
		if b.Type != "text" {
			images++
			continue
		}
		runes := utf8.RuneCountInString(b.Text)
		narrow := 0
		for i := range len(b.Text) {
			if b.Text[i] < utf8.RuneSelf {
				narrow++
			}
		}
		ascii += narrow
		wide += runes - narrow
	}
	return int(math.Ceil(float64(ascii)/3.6+float64(wide)/1.45)) + images*258
}
