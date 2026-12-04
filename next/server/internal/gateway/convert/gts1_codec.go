package convert

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// Signatures is the core's SignatureCodec: gts1 (package gts1,
// CONVERT-MATRIX §9.10). It carries Gemini thought signatures only, each
// under the binding of the account that issued it; the protocol sides of
// the SDK and of plugins never see the format.
var Signatures canon.SignatureCodec = gts1Codec{}

type gts1Codec struct{}

// carried is the binding a signature travels under: "" for a signature
// another family issued, and without a binding.
func (gts1Codec) carried(by canon.Signer) string {
	if by.Family != canon.PlatformGemini {
		return ""
	}
	return by.Binding
}

func (c gts1Codec) WrapThinking(by canon.Signer, signature string) string {
	binding := c.carried(by)
	if binding == "" {
		return ""
	}
	return gts1.EncodeThinkingSignature(binding, signature)
}

// WrapToolID leaves an id that would grow past gts1.MaxToolIDBytes as it
// is.
func (c gts1Codec) WrapToolID(id string, by canon.Signer, signature string) string {
	binding := c.carried(by)
	if binding == "" {
		return id
	}
	wrapped, _ := gts1.EncodeToolID(id, binding, signature)
	return wrapped
}

func (gts1Codec) UnwrapThinking(value string) (canon.Signed, canon.SigState) {
	if !gts1.IsThinkingSignature(value) {
		return canon.Signed{}, canon.SigNone
	}
	return signed(gts1.DecodeThinkingSignature(value))
}

func (gts1Codec) UnwrapToolID(id string) (canon.Signed, canon.SigState) {
	if !gts1.IsToolID(id) {
		return canon.Signed{}, canon.SigNone
	}
	return signed(gts1.DecodeToolID(id))
}

// signed is a decoded gts1 value as the IR takes it: one that did not
// decode (cut short, damaged) is foreign.
func signed(s gts1.Signed, ok bool) (canon.Signed, canon.SigState) {
	if !ok {
		return canon.Signed{}, canon.SigForeign
	}
	return canon.Signed{ID: s.ID, Signature: s.Signature, By: canon.Signer{Family: canon.PlatformGemini, Binding: s.Binding}}, canon.SigOwn
}
