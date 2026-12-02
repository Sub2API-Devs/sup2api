package convert

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// SignatureBinder is implemented by a bound converter whose replies can
// carry Gemini thought signatures under a gts1 binding (CONVERT-MATRIX
// §9.10).
type SignatureBinder interface {
	// WithSignatureBinding returns the converter with its replies carrying
	// signatures under binding; the request side is unchanged.
	WithSignatureBinding(binding string) Converter
}

// BindSignatures returns c with its replies carrying signatures under
// binding, c itself when it cannot carry them.
func BindSignatures(c Converter, binding string) Converter {
	if b, ok := c.(SignatureBinder); ok {
		return b.WithSignatureBinding(binding)
	}
	return c
}

// WithSignatureBinding implements SignatureBinder for a bound pair.
func (p *pairConverter) WithSignatureBinding(binding string) Converter {
	if !p.bound || p.opts.signatureBinding == binding {
		return p
	}
	q := &pairConverter{from: p.from, to: p.to, grade: p.grade, req: p.req, reader: p.reader, writer: p.writer,
		bound: true, opts: p.opts, reqLost: p.reqLost}
	q.opts.signatureBinding = binding
	return q
}

// StripGTS1 removes the gts1 values (package gts1) from an Anthropic
// Messages request bound for an upstream that cannot read them: anything
// but Gemini (CONVERT-MATRIX §9.10). A session that ran on a Gemini
// account carries them in its history. new-api strips the same way
// (relay/common/thought_signature.go).
//
//   - tool_use ids and tool_result tool_use_ids get their original id
//     back, both alike, so calls and results stay paired;
//   - a thinking block signed "gts1." is removed: no Claude upstream issued
//     that signature, and it would be rejected. A message left empty goes
//     too.
//   - Manual extended thinking requires the final assistant turn to start
//     with a thinking block while the request is in a tool loop. A history
//     that carried gts1 values has Gemini turns, which often hold no
//     thinking block at all (Gemini signs the call, not a thought), and
//     removing gts1 thinking blocks takes away the rest: when the turn is
//     left without one, thinking is turned off for this request. Known
//     limit: a Gemini turn that left no gts1 value at all cannot be told
//     from a Claude turn, so its thinking stays and Anthropic may reject
//     the request.
//
// A body without "gts1" is returned as is, without being parsed.
func StripGTS1(body []byte) ([]byte, error) {
	if !gts1.Contains(body) {
		return body, nil
	}
	messages := gjson.GetBytes(body, "messages").Array()
	stripped := false
	var err error
	for i := len(messages) - 1; i >= 0; i-- {
		blocks := messages[i].Get("content").Array()
		kept := len(blocks)
		for j := len(blocks) - 1; j >= 0; j-- {
			path := "messages." + strconv.Itoa(i) + ".content." + strconv.Itoa(j)
			block := blocks[j]
			switch block.Get("type").String() {
			case "thinking":
				if gts1.IsThinkingSignature(block.Get("signature").String()) {
					body, err = sjson.DeleteBytes(body, path)
					stripped, kept = true, kept-1
				}
			case "tool_use":
				body, err = restoreToolID(body, path+".id", block.Get("id").String(), &stripped)
			case "tool_result":
				body, err = restoreToolID(body, path+".tool_use_id", block.Get("tool_use_id").String(), &stripped)
			}
			if err != nil {
				return nil, err
			}
		}
		if len(blocks) > 0 && kept == 0 {
			if body, err = sjson.DeleteBytes(body, "messages."+strconv.Itoa(i)); err != nil {
				return nil, err
			}
		}
	}
	if stripped && gjson.GetBytes(body, "thinking.type").String() == "enabled" && toolLoopTurnLacksThinking(body) {
		return sjson.DeleteBytes(body, "thinking")
	}
	return body, nil
}

func restoreToolID(body []byte, path, id string, stripped *bool) ([]byte, error) {
	restored := gts1.RestoreToolID(id)
	if restored == id {
		return body, nil
	}
	*stripped = true
	return sjson.SetBytes(body, path, restored)
}

// toolLoopTurnLacksThinking reports a request that ends in tool results
// whose last assistant message does not start with a thinking block.
func toolLoopTurnLacksThinking(body []byte) bool {
	messages := gjson.GetBytes(body, "messages").Array()
	if len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	inToolLoop := last.Get("role").String() == "user" && slices.ContainsFunc(last.Get("content").Array(), func(b gjson.Result) bool {
		return b.Get("type").String() == "tool_result"
	})
	if !inToolLoop {
		return false
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Get("role").String() != "assistant" {
			continue
		}
		first := messages[i].Get("content.0.type").String()
		return first != "thinking" && first != "redacted_thinking"
	}
	return false
}

// SignatureRejected reports a Gemini 400 that rejects a replayed thought
// signature ("Corrupted thought signature.", "Thought signature is not
// valid"), as new-api reads it. The request is fine without the
// signature: the gateway runs it once more on the same account without
// replaying any (Options.NoSignatureReplay).
func SignatureRejected(status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	m := gjson.GetBytes(body, "error.message")
	if !m.Exists() {
		m = gjson.GetBytes(body, "0.error.message") // a stream's error as a JSON array
	}
	message := strings.ToLower(m.String())
	if !strings.Contains(message, "thought signature") && !strings.Contains(message, "thought_signature") {
		return false
	}
	return strings.Contains(message, "invalid") || strings.Contains(message, "corrupted") || strings.Contains(message, "not valid")
}
