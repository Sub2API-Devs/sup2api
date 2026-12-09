package irwire

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// Encoder writes one reply as wire events, numbering them from 1. The zero
// value is ready to use.
type Encoder struct{ seq uint64 }

// Encode writes deltas as events. Most deltas are one event; a block that
// starts with content (an image, a block of a complete reply) is several.
func (e *Encoder) Encode(ds []canon.Delta) []*irv1.Event {
	var out []*irv1.Event
	for i := range ds {
		out = e.delta(out, &ds[i])
	}
	return out
}

// Msg writes a complete reply as the events of its stream.
func (e *Encoder) Msg(m *canon.Msg) []*irv1.Event {
	out := e.add(nil, &irv1.Event{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: m.ID, Model: m.Model, Created: m.Created}}})
	for i := range m.Blocks {
		out = e.block(out, uint32(i), &m.Blocks[i])
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: uint32(i)}}})
	}
	if m.Usage.Set {
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_Usage{Usage: encodeUsage(&m.Usage)}})
	}
	return e.add(out, &irv1.Event{Kind: &irv1.Event_Finish{Finish: encodeFinish(&m.Finish)}})
}

func (e *Encoder) add(out []*irv1.Event, ev *irv1.Event) []*irv1.Event {
	e.seq++
	ev.Seq = e.seq
	return append(out, ev)
}

// encodeSigner and decodeSigner map who issued a signature; nobody is nil.
func encodeSigner(s canon.Signer) *irv1.Signer {
	if s == (canon.Signer{}) {
		return nil
	}
	return &irv1.Signer{Family: s.Family, Binding: s.Binding}
}

func decodeSigner(w *irv1.Signer) canon.Signer {
	return canon.Signer{Family: w.GetFamily(), Binding: w.GetBinding()}
}

func (e *Encoder) delta(out []*irv1.Event, d *canon.Delta) []*irv1.Event {
	i := uint32(d.Index)
	switch d.Op {
	case canon.DeltaStart:
		s := &irv1.Start{}
		if d.Start != nil {
			s.Id, s.Model, s.Created = d.Start.ID, d.Start.Model, d.Start.Created
		}
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Start{Start: s}})
	case canon.DeltaBlockStart:
		b := d.Block
		if b == nil {
			b = &canon.Block{}
		}
		return e.block(out, i, b)
	case canon.DeltaText:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i, Content: &irv1.Delta_Text{Text: d.Text}}}})
	case canon.DeltaReasoning:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i, Content: &irv1.Delta_Thinking{Thinking: d.Text}}}})
	case canon.DeltaArgs:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i, Content: &irv1.Delta_Args{Args: d.Text}}}})
	case canon.DeltaReasoningState:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Signature{Signature: &irv1.Signature{Index: i, Value: []byte(d.Text), SignedBy: encodeSigner(d.SignedBy), ClientToken: d.GTS1}}})
	case canon.DeltaSealed:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Sealed{Sealed: &irv1.Sealed{Index: i, Raw: d.Sealed, SealedBy: d.SealedBy}}})
	case canon.DeltaCitation:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Citation{Citation: encodeCitation(i, d.Cite)}})
	case canon.DeltaBlockStop:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: i}}})
	case canon.DeltaUsage:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Usage{Usage: encodeUsage(d.Usage)}})
	case canon.DeltaFinish:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Finish{Finish: encodeFinish(d.Finish)}})
	case canon.DeltaError:
		return e.add(out, &irv1.Event{Kind: &irv1.Event_Error{Error: encodeError(d.Err)}})
	}
	return out
}

// block writes the start of a block and the content it starts with. A
// streamed block starts empty but for a tool call's signature and an image;
// a block of a complete reply holds everything.
func (e *Encoder) block(out []*irv1.Event, i uint32, b *canon.Block) []*irv1.Event {
	start := &irv1.BlockStart{Index: i, Type: blockKinds.wire(b.Kind), CallId: b.ToolID, Name: b.ToolName, RawJson: b.Raw, Src: b.Src, Embedding: b.Vector}
	if b.Kind == canon.BlockToolCall {
		start.ToolKind = toolKinds.wire(b.ToolKind)
	}
	if b.Signature != "" {
		start.Signature, start.SignedBy, start.ClientToken = []byte(b.Signature), encodeSigner(b.SignedBy), b.GTS1
	}
	out = e.add(out, &irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: start}})
	switch {
	case b.Kind == canon.BlockImage:
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_ImageData{ImageData: &irv1.ImageData{Index: i, MediaType: b.MIME, Data: imageBytes(b.Data), Final: true, RevisedPrompt: b.Revised}}})
	case b.Text != "" && b.Kind == canon.BlockReasoning:
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i, Content: &irv1.Delta_Thinking{Thinking: b.Text}}}})
	case b.Text != "":
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i, Content: &irv1.Delta_Text{Text: b.Text}}}})
	}
	if b.Args != "" {
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i, Content: &irv1.Delta_Args{Args: b.Args}}}})
	}
	for j := range b.Annotations {
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_Citation{Citation: encodeCitation(i, &b.Annotations[j])}})
	}
	if len(b.Sealed) > 0 {
		out = e.add(out, &irv1.Event{Kind: &irv1.Event_Sealed{Sealed: &irv1.Sealed{Index: i, Raw: b.Sealed, SealedBy: b.SealedBy}}})
	}
	return out
}

// imageBytes decodes an image's base64; one that is not base64 goes as it
// is.
func imageBytes(data string) []byte {
	if b, err := base64.StdEncoding.DecodeString(data); err == nil {
		return b
	}
	if b, err := base64.RawStdEncoding.DecodeString(data); err == nil {
		return b
	}
	return []byte(data)
}

func encodeCitation(i uint32, c *canon.Citation) *irv1.Citation {
	if c == nil {
		return &irv1.Citation{Index: i}
	}
	return &irv1.Citation{Index: i, Url: c.URL, Title: c.Title, Start: int64(c.Start), End: int64(c.End)}
}

func encodeUsage(u *canon.Usage) *irv1.Usage {
	if u == nil {
		return &irv1.Usage{}
	}
	return &irv1.Usage{InputTokens: u.Input, CacheReadTokens: u.CacheRead, CacheWrite_5MTokens: u.CacheWrite5m, CacheWrite_1HTokens: u.CacheWrite1h, OutputTokens: u.Output, ReasoningTokens: u.Reasoning, CountOnly: u.CountOnly}
}

func decodeUsage(w *irv1.Usage) *canon.Usage {
	return &canon.Usage{Set: true, Input: w.GetInputTokens(), CacheRead: w.GetCacheReadTokens(), CacheWrite5m: w.GetCacheWrite_5MTokens(), CacheWrite1h: w.GetCacheWrite_1HTokens(), Output: w.GetOutputTokens(), Reasoning: w.GetReasoningTokens(), CountOnly: w.GetCountOnly()}
}

func encodeFinish(f *canon.Finish) *irv1.Finish {
	if f == nil {
		f = &canon.Finish{}
	}
	return &irv1.Finish{Reason: finishReasons.wire(f.Reason), Anthropic: f.Anthropic, StopSequence: f.StopSequence, Raw: f.Raw}
}

func encodeError(err *canon.UpstreamError) *irv1.Error {
	if err == nil {
		return &irv1.Error{}
	}
	out := &irv1.Error{Class: ErrorClass(err), Status: int32(err.Status), Type: err.Type, Code: err.Code, Message: err.Message, Retryable: err.Retryable}
	if err.RetryAfter > 0 {
		out.RetryAfterMs = proto.Int64(err.RetryAfter.Milliseconds())
	}
	return out
}

// errorClasses labels the HTTP status an error stands for.
var errorClasses = map[int]irv1.Error_Class{
	http.StatusBadRequest:            irv1.Error_CLASS_INVALID_REQUEST,
	http.StatusUnauthorized:          irv1.Error_CLASS_AUTH,
	http.StatusPaymentRequired:       irv1.Error_CLASS_AUTH,
	http.StatusForbidden:             irv1.Error_CLASS_PERMISSION,
	http.StatusNotFound:              irv1.Error_CLASS_NOT_FOUND,
	http.StatusRequestTimeout:        irv1.Error_CLASS_TIMEOUT,
	http.StatusRequestEntityTooLarge: irv1.Error_CLASS_REQUEST_TOO_LARGE,
	http.StatusTooManyRequests:       irv1.Error_CLASS_RATE_LIMIT,
	http.StatusServiceUnavailable:    irv1.Error_CLASS_OVERLOADED,
	http.StatusGatewayTimeout:        irv1.Error_CLASS_TIMEOUT,
	canon.StatusOverloaded:           irv1.Error_CLASS_OVERLOADED,
}

// ErrorClass is the label of an error (Error.class): what the status it
// stands for says (canon.ErrorStatus). A reply that ended without a usable
// answer - an empty one, a stream that was cut - and names no status is an
// empty reply, not an error the upstream reported; an account's error code
// is the credential's.
func ErrorClass(err *canon.UpstreamError) irv1.Error_Class {
	switch {
	case err.Retryable && (err.Status < 400 || err.Status > 599):
		return irv1.Error_CLASS_EMPTY_REPLY
	case canon.AccountErrorCode(err.Code):
		return irv1.Error_CLASS_AUTH
	}
	if class, ok := errorClasses[canon.ErrorStatus(err)]; ok {
		return class
	}
	return irv1.Error_CLASS_UPSTREAM
}

// Decoder reads the wire events of one reply as deltas. The zero value is
// ready to use.
type Decoder struct {
	seq uint64
	// image is an image block whose content has not all come: its start is
	// held until it has.
	image *canon.Delta
	raw   []byte
}

// Decode reads events in order. It fails on a gap in their numbering and on
// an event that is not whole; whether the blocks are in order is for the
// reader of the deltas to check. Events without an in-process form (alive,
// search, facts, an event of a newer version) give no delta.
func (d *Decoder) Decode(evs []*irv1.Event) ([]canon.Delta, error) {
	var out []canon.Delta
	for _, ev := range evs {
		if d.seq++; ev.GetSeq() != d.seq {
			return out, fmt.Errorf("irwire: event %d follows event %d", ev.GetSeq(), d.seq-1)
		}
		var err error
		if out, err = d.event(out, ev); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (d *Decoder) event(out []canon.Delta, ev *irv1.Event) ([]canon.Delta, error) {
	if img, ok := ev.GetKind().(*irv1.Event_ImageData); ok {
		return d.imageData(out, img.ImageData)
	}
	// Anything else ends a held image as far as it came.
	out = d.flushImage(out)
	switch k := ev.GetKind().(type) {
	case *irv1.Event_Start:
		s := k.Start
		out = append(out, canon.Delta{Op: canon.DeltaStart, Start: &canon.Msg{ID: s.GetId(), Model: s.GetModel(), Created: s.GetCreated()}})
		if s.UsageIn != nil {
			out = append(out, canon.Delta{Op: canon.DeltaUsage, Usage: decodeUsage(s.GetUsageIn())})
		}
	case *irv1.Event_BlockStart:
		return d.blockStart(out, k.BlockStart)
	case *irv1.Event_Delta:
		i := int(k.Delta.GetIndex())
		switch c := k.Delta.GetContent().(type) {
		case *irv1.Delta_Text:
			out = append(out, canon.Delta{Op: canon.DeltaText, Index: i, Text: c.Text})
		case *irv1.Delta_Thinking:
			out = append(out, canon.Delta{Op: canon.DeltaReasoning, Index: i, Text: c.Thinking})
		case *irv1.Delta_Args:
			out = append(out, canon.Delta{Op: canon.DeltaArgs, Index: i, Text: c.Args})
		}
	case *irv1.Event_Signature:
		s := k.Signature
		out = append(out, canon.Delta{Op: canon.DeltaReasoningState, Index: int(s.GetIndex()), Text: string(s.GetValue()), SignedBy: decodeSigner(s.GetSignedBy()), GTS1: s.GetClientToken()})
	case *irv1.Event_Sealed:
		out = append(out, canon.Delta{Op: canon.DeltaSealed, Index: int(k.Sealed.GetIndex()), Sealed: k.Sealed.GetRaw(), SealedBy: k.Sealed.GetSealedBy()})
	case *irv1.Event_Citation:
		c := k.Citation
		out = append(out, canon.Delta{Op: canon.DeltaCitation, Index: int(c.GetIndex()), Cite: &canon.Citation{URL: c.GetUrl(), Title: c.GetTitle(), Start: int(c.GetStart()), End: int(c.GetEnd())}})
	case *irv1.Event_BlockStop:
		out = append(out, canon.Delta{Op: canon.DeltaBlockStop, Index: int(k.BlockStop.GetIndex())})
	case *irv1.Event_Usage:
		out = append(out, canon.Delta{Op: canon.DeltaUsage, Usage: decodeUsage(k.Usage)})
	case *irv1.Event_Finish:
		f := k.Finish
		reason, ok := finishReasons.canon(f.GetReason())
		if !ok {
			return out, fmt.Errorf("irwire: event %d: finish has no reason this version knows", ev.GetSeq())
		}
		out = append(out, canon.Delta{Op: canon.DeltaFinish, Finish: &canon.Finish{Reason: reason, Anthropic: f.GetAnthropic(), Raw: f.GetRaw(), StopSequence: f.GetStopSequence()}})
	case *irv1.Event_Error:
		e := k.Error
		out = append(out, canon.Delta{Op: canon.DeltaError, Err: &canon.UpstreamError{Status: int(e.GetStatus()), Type: e.GetType(), Code: e.GetCode(), Message: e.GetMessage(),
			Retryable: e.GetRetryable(), RetryAfter: time.Duration(max(e.GetRetryAfterMs(), 0)) * time.Millisecond}})
	}
	return out, nil
}

// blockStart reads the start of a block. A kind this version has no block
// for (a search block, one a newer version added) is an opaque block: a
// writer drops it and records the loss.
func (d *Decoder) blockStart(out []canon.Delta, s *irv1.BlockStart) ([]canon.Delta, error) {
	kind, ok := blockKinds.canon(s.GetType())
	if !ok {
		kind = canon.BlockOpaque
	}
	b := &canon.Block{Kind: kind, ToolID: s.GetCallId(), ToolName: s.GetName(), Raw: s.GetRawJson(), Src: s.GetSrc(),
		Signature: string(s.GetSignature()), SignedBy: decodeSigner(s.GetSignedBy()), GTS1: s.GetClientToken(), Vector: s.GetEmbedding()}
	if kind == canon.BlockToolCall {
		if b.ToolKind, ok = toolKinds.canon(s.GetToolKind()); !ok || b.ToolKind == canon.ToolWebSearch {
			return out, fmt.Errorf("irwire: block %d: a tool call is a function or a custom call", s.GetIndex())
		}
	}
	delta := canon.Delta{Op: canon.DeltaBlockStart, Index: int(s.GetIndex()), Block: b}
	if kind == canon.BlockImage {
		d.image, d.raw = &delta, nil
		return out, nil
	}
	return append(out, delta), nil
}

// imageData adds content to the held image and lets its start go when the
// content is whole.
func (d *Decoder) imageData(out []canon.Delta, img *irv1.ImageData) ([]canon.Delta, error) {
	if d.image == nil || d.image.Index != int(img.GetIndex()) {
		return out, fmt.Errorf("irwire: image data for block %d, which is not an image that just started", img.GetIndex())
	}
	if img.GetMediaType() != "" {
		d.image.Block.MIME = img.GetMediaType()
	}
	if img.GetRevisedPrompt() != "" {
		d.image.Block.Revised = img.GetRevisedPrompt()
	}
	d.raw = append(d.raw, img.GetData()...)
	if img.GetFinal() {
		out = d.flushImage(out)
	}
	return out, nil
}

func (d *Decoder) flushImage(out []canon.Delta) []canon.Delta {
	if d.image == nil {
		return out
	}
	d.image.Block.Data = base64.StdEncoding.EncodeToString(d.raw)
	out = append(out, *d.image)
	d.image, d.raw = nil, nil
	return out
}
