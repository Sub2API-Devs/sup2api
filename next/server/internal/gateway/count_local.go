package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
)

// Local count_tokens estimates (CONVERT-MATRIX §8, D9): an account picked
// on a local route answers a count_tokens request without an upstream. The
// request is parsed by the inbound side of its generation protocol
// (core.CountTokensFamily) and counted on the IR (convert.Counted): its
// text with the core tokenizer, media as fixed amounts, those of an image
// of 1024×1024 that is not downloaded. A protocol with an inbound side
// therefore has a local estimate, whoever provides the side. The reply is
// only the count in the client protocol's shape, without further headers.

// Fixed token counts of media.
const (
	anthropicImageTokens = 1373 // resized into 1568 px, 28 px tiles + 4
	geminiImageTokens    = 1290 // 768 px tiles
	openAIImageTokens    = 765  // 512 px tiles of 170, + 85
	fileTokens           = 4096 // PDFs and other documents
	audioTokens          = 256
	videoTokens          = 8192
)

// imageTokens are the tokens of an image by the platform of the client
// protocol; a platform not listed counts Anthropic's, the largest.
var imageTokens = map[string]int64{
	manifest.PlatformAnthropic: anthropicImageTokens,
	manifest.PlatformGemini:    geminiImageTokens,
	manifest.PlatformOpenAI:    openAIImageTokens,
}

// countLocally answers a count_tokens request on a local route, or on a
// converted route falling back to the estimate (typeRoute.countFallback).
func (c *call) countLocally(ctx context.Context) attemptResult {
	n, err := estimateTokens(ctx, c.g.conv.Registry(), c.ep.Protocol, c.jsonBody())
	if err != nil {
		return attemptResult{kind: attemptReturn, err: &gwError{Status: http.StatusBadRequest, Code: core.ErrInvalidArgument.Code,
			Message: "request cannot be counted: " + err.Error(), RecordType: errTypeInvalidRequest}}
	}
	c.rec.StatusCode, c.rec.Success, c.rec.ErrorType, c.rec.ErrorMessage = http.StatusOK, true, "", ""
	w := c.c.Writer
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(countReply(ctx, c.g.conv.Registry(), c.ep.Protocol, n)); err != nil {
		c.rec.Success, c.rec.ErrorType, c.rec.StatusCode = false, errTypeClientCanceled, statusClientClosed
	}
	return attemptResult{kind: attemptDone}
}

// countReply is the client protocol's count_tokens reply of n tokens: as
// the writer of its inbound side writes it, the one a converted count's
// reply goes through; the protocol's own shape when there is none, or it
// fails.
func countReply(ctx context.Context, reg *convert.Registry, protocol string, n int64) []byte {
	if in, _, ok := reg.Inbound(protocol); ok {
		if w, err := in.NewWriter(convert.WriteOpen{Ctx: ctx}); err == nil {
			if body, err := convert.WriteAll(w, convert.CountReply(n)); err == nil && len(body) > 0 {
				return body
			}
		}
	}
	if protocol == "gemini.count_tokens" {
		return fmt.Appendf(nil, `{"totalTokens":%d}`, n)
	}
	return fmt.Appendf(nil, `{"input_tokens":%d}`, n)
}

// estimateTokens estimates the input tokens of a count_tokens request of
// protocol, parsed by the inbound side reg has for its generation protocol.
func estimateTokens(ctx context.Context, reg *convert.Registry, protocol string, body []byte) (int64, error) {
	in, _, ok := reg.Inbound(core.CountTokensFamily(protocol))
	if !ok {
		return 0, fmt.Errorf("no local estimate for %s", protocol)
	}
	req, _, err := in.Parse(ctx, convert.ParseInput{Body: canon.GeminiCountedRequest(body)})
	if err != nil {
		return 0, err
	}
	return estimateRequest(ctx, req)
}

// estimateRequest estimates the input tokens of a parsed request: its
// text with the core tokenizer, its media as fixed amounts.
func estimateRequest(ctx context.Context, req *convert.Request) (int64, error) {
	n := req.Counted()
	text := strings.Join(n.Text, "\n")
	if len(text) > tokenizer.MaxTextBytes {
		text = strings.ToValidUTF8(text[:tokenizer.MaxTextBytes], "")
	}
	count, _, err := tokenizer.Count(ctx, text, "o200k_base")
	image, ok := imageTokens[n.Platform]
	if !ok {
		image = anthropicImageTokens
	}
	return count + int64(n.Images)*image + int64(n.Files)*fileTokens + int64(n.Audio)*audioTokens + int64(n.Video)*videoTokens, err
}

// streamInputEstimate is convert.Options.InputEstimate: the local estimate
// of a converted request, shown in the opening event of a stream before
// the upstream told its usage (D23); 0 when it fails. Only the client sees
// it: usage is billed as read from the upstream's answer (forward).
func streamInputEstimate(ctx context.Context, req *convert.Request) int64 {
	if req == nil {
		return 0
	}
	n, err := estimateRequest(ctx, req)
	if err != nil {
		return 0
	}
	return n
}
