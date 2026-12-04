// Package gts1 carries Gemini thought signatures through clients that cannot
// hold them, without any server-side state. A signature rides inside a value
// the client echoes back on its next turn: a tool call id, or the signature
// field of a Claude thinking block. new-api implements the same format
// (relaykit/relayconvert/gts1); keep the two in step (CONVERT-MATRIX §9.10).
//
// Format (gts1):
//
//	payload   P = base64url_nopad(kind byte + raw signature bytes)
//	            kind 0x01 is a Gemini thoughtSignature; 0x02 and 0x03 are reserved
//	binding     = hex(HMAC-SHA256(deployment secret, "gts1:" + scope id))[:8]
//	tool id     = <original id> "__gts1_" <binding> "_" <len(P) decimal> "_" <P>
//	signature   = "gts1." <binding> "." <P>
//
// The binding names the upstream account that issued the signature, so a
// signature is only replayed to that account. The length in a tool id lets a
// truncated id be recognized: a client that cuts ids short would otherwise
// send a damaged signature that still decodes.
package gts1

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
)

const (
	// MaxToolIDBytes bounds an encoded tool id; a longer one is not encoded
	// and the signature does not round-trip.
	MaxToolIDBytes = 2048

	kindGeminiThoughtSignature byte = 0x01

	toolIDMarker    = "__gts1_"
	thinkingPrefix  = "gts1."
	bindingHexChars = 8
)

var (
	// ErrTooLong reports a tool id that would exceed MaxToolIDBytes.
	ErrTooLong = errors.New("gts1: encoded tool id exceeds the length limit")
	// ErrNotEncodable reports a signature or binding that has no gts1 form.
	ErrNotEncodable = errors.New("gts1: signature or binding cannot be encoded")
)

// Signed is a decoded gts1 value.
type Signed struct {
	// ID is the original tool call id (tool ids only).
	ID string
	// Binding is the binding of the account that issued the signature.
	Binding string
	// Signature is the Gemini thoughtSignature (standard base64), or "" when
	// the payload holds a kind this version does not use.
	Signature string
}

// Binding derives the binding of a scope (sup2api: the account id; new-api:
// the channel id, or "channel id:key index" on a multi-key channel) from the
// deployment secret.
func Binding(secret []byte, scope string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("gts1:" + scope))
	return hex.EncodeToString(mac.Sum(nil))[:bindingHexChars]
}

// Contains reports whether a body may carry a gts1 value; a body without the
// marker needs no decoding at all.
func Contains(body []byte) bool {
	return bytes.Contains(body, []byte("gts1"))
}

// IsThinkingSignature reports whether a thinking signature is a gts1 value
// (valid or not) rather than one an upstream issued.
func IsThinkingSignature(signature string) bool {
	return strings.HasPrefix(signature, thinkingPrefix)
}

// IsToolID reports whether a tool call id carries the gts1 marker, valid
// or not (cut short, damaged): DecodeToolID tells.
func IsToolID(id string) bool {
	return strings.Contains(id, toolIDMarker)
}

// EncodeToolID appends a signature to a tool call id. On an error the id is
// returned unchanged.
func EncodeToolID(id string, binding string, signature string) (string, error) {
	payload, ok := encodePayload(signature)
	if !ok || !isBinding(binding) {
		return id, ErrNotEncodable
	}
	encoded := id + toolIDMarker + binding + "_" + strconv.Itoa(len(payload)) + "_" + payload
	if len(encoded) > MaxToolIDBytes {
		return id, ErrTooLong
	}
	return encoded, nil
}

// DecodeToolID splits a tool call id into the original id and its signature.
// Every "__gts1_" from the left is tried, since the payload alphabet contains
// the marker; the first one whose binding, length and payload all check out
// wins. ok is false, and the id is to be kept as is, when none does,
// including when the id was truncated.
func DecodeToolID(id string) (Signed, bool) {
	for offset := 0; ; {
		index := strings.Index(id[offset:], toolIDMarker)
		if index < 0 {
			return Signed{}, false
		}
		start := offset + index
		if signed, ok := decodeToolIDSuffix(id[start+len(toolIDMarker):]); ok {
			signed.ID = id[:start]
			return signed, true
		}
		offset = start + 1
	}
}

// RestoreToolID returns the original id of a tool call id, or the id itself
// when it carries no valid gts1 suffix.
func RestoreToolID(id string) string {
	if signed, ok := DecodeToolID(id); ok {
		return signed.ID
	}
	return id
}

// EncodeThinkingSignature returns the gts1 thinking signature, or "" when
// the signature or binding has no gts1 form.
func EncodeThinkingSignature(binding string, signature string) string {
	payload, ok := encodePayload(signature)
	if !ok || !isBinding(binding) {
		return ""
	}
	return thinkingPrefix + binding + "." + payload
}

// DecodeThinkingSignature decodes a gts1 thinking signature.
func DecodeThinkingSignature(value string) (Signed, bool) {
	rest, ok := strings.CutPrefix(value, thinkingPrefix)
	if !ok {
		return Signed{}, false
	}
	binding, payload, ok := strings.Cut(rest, ".")
	if !ok || !isBinding(binding) {
		return Signed{}, false
	}
	signature, ok := decodePayload(payload)
	if !ok {
		return Signed{}, false
	}
	return Signed{Binding: binding, Signature: signature}, true
}

// decodeToolIDSuffix reads "<binding>_<len>_<payload>" after a marker.
func decodeToolIDSuffix(suffix string) (Signed, bool) {
	if len(suffix) <= bindingHexChars || suffix[bindingHexChars] != '_' {
		return Signed{}, false
	}
	binding := suffix[:bindingHexChars]
	if !isBinding(binding) {
		return Signed{}, false
	}
	lengthText, payload, ok := strings.Cut(suffix[bindingHexChars+1:], "_")
	if !ok || lengthText == "" || strings.TrimLeft(lengthText, "0123456789") != "" {
		return Signed{}, false
	}
	length, err := strconv.Atoi(lengthText)
	if err != nil || length != len(payload) {
		return Signed{}, false
	}
	signature, ok := decodePayload(payload)
	if !ok {
		return Signed{}, false
	}
	return Signed{Binding: binding, Signature: signature}, true
}

func encodePayload(signature string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(signature)
	}
	if err != nil || len(raw) == 0 {
		return "", false
	}
	return base64.RawURLEncoding.EncodeToString(append([]byte{kindGeminiThoughtSignature}, raw...)), true
}

// decodePayload accepts any well-formed payload; only a Gemini kind yields a
// signature, so a reserved kind still restores its tool id.
func decodePayload(payload string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || len(raw) == 0 {
		return "", false
	}
	if raw[0] != kindGeminiThoughtSignature || len(raw) == 1 {
		return "", true
	}
	return base64.StdEncoding.EncodeToString(raw[1:]), true
}

func isBinding(value string) bool {
	if len(value) != bindingHexChars {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
