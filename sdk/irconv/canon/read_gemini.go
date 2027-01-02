package canon

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Gemini generateContent wire shapes, shared by the gemini reader and
// writer.

type geminiResponseJSON struct {
	Candidates     []geminiCandidateJSON `json:"candidates,omitempty"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback,omitempty"`
	UsageMetadata *geminiUsageJSON `json:"usageMetadata,omitempty"`
	ModelVersion  string           `json:"modelVersion,omitempty"`
	ResponseID    string           `json:"responseId,omitempty"`
}

type geminiCandidateJSON struct {
	Content           *geminiContentJSON   `json:"content,omitempty"`
	FinishReason      string               `json:"finishReason,omitempty"`
	Index             int                  `json:"index"`
	GroundingMetadata *geminiGroundingJSON `json:"groundingMetadata,omitempty"`
}

type geminiContentJSON struct {
	Role  string            `json:"role,omitempty"`
	Parts []json.RawMessage `json:"parts"`
}

type geminiPartJSON struct {
	Text             *string             `json:"text,omitempty"`
	Thought          bool                `json:"thought,omitempty"`
	ThoughtSignature string              `json:"thoughtSignature,omitempty"`
	FunctionCall     *geminiFunctionCall `json:"functionCall,omitempty"`
	InlineData       *geminiBlob         `json:"inlineData,omitempty"`
}

type geminiFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiGroundingJSON struct {
	GroundingChunks []struct {
		Web *struct {
			URI   string `json:"uri"`
			Title string `json:"title"`
		} `json:"web"`
	} `json:"groundingChunks"`
	GroundingSupports []struct {
		Segment struct {
			StartIndex int    `json:"startIndex"`
			EndIndex   int    `json:"endIndex"`
			Text       string `json:"text"`
		} `json:"segment"`
		GroundingChunkIndices []int `json:"groundingChunkIndices"`
	} `json:"groundingSupports"`
}

type geminiUsageJSON struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount,omitempty"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount,omitempty"`
	ToolUsePromptTokenCount int64 `json:"toolUsePromptTokenCount,omitempty"`
	TotalTokenCount         int64 `json:"totalTokenCount"`
}

func (u *geminiUsageJSON) ir() Usage {
	return Usage{Input: u.PromptTokenCount + u.ToolUsePromptTokenCount, CacheRead: u.CachedContentTokenCount,
		Output: u.CandidatesTokenCount + u.ThoughtsTokenCount, Reasoning: u.ThoughtsTokenCount}
}

// geminiFinishReasons maps the finish reasons with a client counterpart
// (CONVERT-MATRIX §9.5): safety and policy stops are refusals; OTHER and
// the unspecified reason end the turn like STOP.
var geminiFinishReasons = map[string]FinishReason{
	"STOP": FinishStop, "MAX_TOKENS": FinishLength, "OTHER": FinishStop, "FINISH_REASON_UNSPECIFIED": FinishStop,
	"SAFETY": FinishFilter, "RECITATION": FinishFilter, "BLOCKLIST": FinishFilter, "PROHIBITED_CONTENT": FinishFilter,
	"SPII": FinishFilter, "IMAGE_SAFETY": FinishFilter, "LANGUAGE": FinishFilter,
	"IMAGE_PROHIBITED_CONTENT": FinishFilter, "IMAGE_RECITATION": FinishFilter,
}

// geminiRetryFinish are the finish reasons of a turn the model failed at
// calling tools (or Gemini failed at answering): no client stop reason says
// that, so the reply ends as a retryable upstream error.
var geminiRetryFinish = map[string]bool{
	"MALFORMED_FUNCTION_CALL": true, "UNEXPECTED_TOOL_CALL": true, "TOO_MANY_TOOL_CALLS": true,
	"MISSING_THOUGHT_SIGNATURE": true, "MALFORMED_RESPONSE": true,
}

// geminiRetryStatus is the status of a retryable reply failure: the
// upstream answered, but not usefully (502 Bad Gateway).
const geminiRetryStatus = 502

// geminiReader reads generateContent replies (CONVERT-MATRIX §9.7): every
// stream event is a complete GenerateContentResponse, and so is a
// non-stream body. Consecutive text (or thought) parts form one block.
// The usage of an event goes out before its content, so a client protocol
// that reports usage when the reply starts has it; the finish waits for
// the end of the stream, so a trailing usage-only event still counts.
type geminiReader struct {
	readerBase
	id      string
	seed    string // tool call id seed of a reply without responseId
	parts   int    // parts seen, for Src
	text    strings.Builder
	pending *Finish // finishReason seen, waiting for the end
	// answered: the reply has content the client can use (text, a tool
	// call, an image); reasoning alone is no answer.
	answered bool
	// promptBlocked: promptFeedback blocked the request.
	promptBlocked bool
}

func newGeminiReader(respOpts) eventReader { return &geminiReader{} }

func (r *geminiReader) JSON(body []byte) (*Msg, error) {
	ds, err := r.Event(Event{Data: body})
	if err != nil {
		return nil, err
	}
	end, _ := r.End()
	return collect(append(ds, end...))
}

// End finishes the reply. A reply that ended on a tool failure, or
// without anything to show, is a retryable error; one without a finish
// reason was cut off (the writer reports it).
func (r *geminiReader) End() ([]Delta, error) {
	f := r.pending
	switch {
	case f == nil:
	case geminiRetryFinish[f.Raw]:
		r.fail(UpstreamError{Status: geminiRetryStatus, Message: "Gemini ended the reply with " + f.Raw, Retryable: true})
	case f.Reason == FinishStop && !r.answered:
		r.fail(UpstreamError{Status: geminiRetryStatus, Message: "Gemini returned an empty reply (" + f.Raw + ")", Retryable: true})
	case f.Reason == FinishFilter && !r.answered:
		// A refusal with nothing to show says why.
		r.add("text", Block{Kind: BlockText, Src: r.blockedSrc()}, DeltaText, r.blockedText(f.Raw))
		r.finish(*f)
	default:
		r.finish(*f)
	}
	return r.take(), nil
}

func (r *geminiReader) Event(ev Event) ([]Delta, error) {
	d, ok := eventData(ev)
	if r.done || !ok {
		return nil, nil
	}
	if ue, ok := errorPayload(d); ok {
		r.fail(ue)
		return r.take(), nil
	}
	var resp geminiResponseJSON
	if err := decodeUpstream(d, &resp, "gemini response"); err != nil {
		return nil, err
	}
	if r.id == "" {
		r.id = resp.ResponseID
	}
	r.start(resp.ResponseID, resp.ModelVersion, 0)
	if u := resp.UsageMetadata; u != nil {
		r.usage(u.ir())
	}
	if len(resp.Candidates) > 0 {
		if err := r.candidate(&resp.Candidates[0]); err != nil {
			return nil, err
		}
	} else if pf := resp.PromptFeedback; pf != nil && pf.BlockReason != "" {
		r.pending = &Finish{Reason: FinishFilter, Raw: pf.BlockReason}
		r.promptBlocked = true
	}
	return r.take(), nil
}

func (r *geminiReader) candidate(c *geminiCandidateJSON) error {
	if c.Content != nil {
		for _, raw := range c.Content.Parts {
			if err := r.part(raw); err != nil {
				return err
			}
		}
	}
	if g := c.GroundingMetadata; g != nil {
		r.grounding(g)
	}
	if c.FinishReason != "" {
		reason, ok := geminiFinishReasons[c.FinishReason]
		if !ok && !geminiRetryFinish[c.FinishReason] {
			r.lost.add(LossOther, "response.candidates[0].finishReason")
		}
		r.pending = &Finish{Reason: reason, Raw: c.FinishReason}
	}
	return nil
}

func (r *geminiReader) part(raw json.RawMessage) error {
	var p geminiPartJSON
	if err := decodeUpstream(raw, &p, "gemini part"); err != nil {
		return err
	}
	n := r.parts
	r.parts++
	src := fmt.Sprintf("candidates[0].content.parts[%d]", n)
	switch {
	case p.FunctionCall != nil:
		fc := p.FunctionCall
		id := fc.ID
		if id == "" {
			id = synthCallID(r.callSeed(), n)
		}
		r.answered = true
		r.emitBlock(fmt.Sprintf("f%d", n), Block{Kind: BlockToolCall, ToolID: id, ToolName: fc.Name, ToolKind: ToolFunction,
			Args: compactJSON(fc.Args), Signature: p.ThoughtSignature, Src: src})
	case p.InlineData != nil && p.Thought:
		// An image model's thought image: a draft of the composition
		// it refines, not the image it answers with.
	case p.InlineData != nil:
		r.answered = true
		r.emitBlock(fmt.Sprintf("i%d", n), Block{Kind: BlockImage, MIME: p.InlineData.MimeType, Data: p.InlineData.Data,
			Signature: p.ThoughtSignature, Src: src})
	case p.Text != nil:
		r.textPart(p, src)
	default:
		r.emitBlock(fmt.Sprintf("x%d", n), Block{Kind: BlockOpaque, Raw: append(json.RawMessage(nil), raw...),
			Signature: p.ThoughtSignature, Src: src})
	}
	return nil
}

// blockedSrc is where the upstream said why it refused: the text that
// explains it stands for that.
func (r *geminiReader) blockedSrc() string {
	if r.promptBlocked {
		return "promptFeedback.blockReason"
	}
	return "candidates[0].finishReason"
}

// blockedText explains a refusal without content.
func (r *geminiReader) blockedText(reason string) string {
	if r.promptBlocked {
		return "Request blocked by upstream safety filter (blockReason: " + reason + ")"
	}
	return "Response blocked by upstream safety filter (finishReason: " + reason + ")"
}

// callSeed is the seed of the ids of tool calls without one: the response
// id, else a random value of this reply, so that replies without a
// response id never repeat each other's ids.
func (r *geminiReader) callSeed() string {
	if r.id != "" {
		return r.id
	}
	if r.seed == "" {
		r.seed = randomSeed()
	}
	return r.seed
}

// textPart appends a text or thought part to the open block of its kind.
// A signature on an empty part belongs to the open block.
func (r *geminiReader) textPart(p geminiPartJSON, src string) {
	key, b, op := "text", Block{Kind: BlockText, Src: src}, DeltaText
	if p.Thought {
		key, b, op = "thought", Block{Kind: BlockReasoning, Src: src}, DeltaReasoning
	}
	if *p.Text != "" {
		r.answered = r.answered || key == "text"
		if r.open != key && key == "text" {
			r.text.Reset()
		}
		r.add(key, b, op, *p.Text)
		if key == "text" {
			r.text.WriteString(*p.Text)
		}
	}
	switch {
	case p.ThoughtSignature == "":
	case r.open != "":
		r.signed(r.open, p.ThoughtSignature)
	default:
		r.lost.add(LossReasoning, "response."+src)
	}
}

// grounding adds the web sources of the open text block as citations,
// located by the supported segment's text; sources it cannot locate are
// given without offsets.
func (r *geminiReader) grounding(g *geminiGroundingJSON) {
	const path = "response.candidates[0].groundingMetadata"
	if r.open != "text" {
		if len(g.GroundingChunks) > 0 {
			r.lost.add(LossOther, path)
		}
		return
	}
	i := r.keys["text"]
	text := r.text.String()
	cited := map[int]bool{}
	seen := map[Citation]bool{}
	cite := func(c Citation) {
		if !seen[c] {
			seen[c] = true
			r.emit(Delta{Op: DeltaCitation, Index: i, Cite: &c})
		}
	}
	for _, s := range g.GroundingSupports {
		start, end, ok := locateSegment(text, s.Segment.Text, s.Segment.StartIndex, s.Segment.EndIndex)
		for _, ci := range s.GroundingChunkIndices {
			if ci < 0 || ci >= len(g.GroundingChunks) || g.GroundingChunks[ci].Web == nil || !ok {
				continue
			}
			web := g.GroundingChunks[ci].Web
			cited[ci] = true
			cite(Citation{URL: web.URI, Title: web.Title, Start: start, End: end})
		}
	}
	for ci, ch := range g.GroundingChunks {
		if ch.Web == nil || cited[ci] {
			continue
		}
		r.lost.add(LossOther, path)
		cite(Citation{URL: ch.Web.URI, Title: ch.Web.Title})
	}
}

// locate returns the character range of a segment of text given by byte
// offsets, checked against (or else searched for by) its text.
func locateSegment(text, seg string, start, end int) (int, int, bool) {
	if start < 0 || end > len(text) || start > end || (seg != "" && text[start:end] != seg) {
		if seg == "" {
			return 0, 0, false
		}
		if start = strings.Index(text, seg); start < 0 {
			return 0, 0, false
		}
		end = start + len(seg)
	}
	from := utf8.RuneCountInString(text[:start])
	return from, from + utf8.RuneCountInString(text[start:end]), true
}
