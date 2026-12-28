package simstate

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

const (
	maxAccountEncPlainJSONBytes = 28 * 1024
	maxAccountEncPackedRawBytes = 42_000
)

var errCorruptAccountEncRing = errors.New("simstate: corrupt packed AccountEncRing")

type accountEncRingWire struct {
	Bindings    []ReasoningIDBinding `json:"bindings,omitempty"`
	Packed      string               `json:"packed,omitempty"`
	UpdatedAtMs int64                `json:"updated_at_ms,omitempty"`
}

// MarshalJSON keeps human-readable `bindings` JSON up to 28 KiB (within inline Pub/Sub limits)
// and switches to binary-packed base64 above 28 KiB so 2048 bindings fit safely < 60 KiB.
func (r AccountEncRing) MarshalJSON() ([]byte, error) {
	bindings := r.Bindings
	if len(bindings) > MaxAccountEncBindings {
		bindings = bindings[len(bindings)-MaxAccountEncBindings:]
	}
	if estimatePlainAccountEncJSONBytes(bindings) <= maxAccountEncPlainJSONBytes {
		plain, err := json.Marshal(accountEncRingWire{Bindings: bindings, UpdatedAtMs: r.UpdatedAtMs})
		if err == nil && len(plain) <= maxAccountEncPlainJSONBytes {
			return plain, nil
		}
	}
	return json.Marshal(accountEncRingWire{Packed: packAccountEncBindings(bindings), UpdatedAtMs: r.UpdatedAtMs})
}

func estimatePlainAccountEncJSONBytes(bindings []ReasoningIDBinding) int {
	est := 32
	for _, b := range bindings {
		if b.ItemID != "" {
			est += 17 + len(b.EncHash) + len(b.ItemID)
		} else {
			est += 9 + len(b.EncHash)
		}
	}
	return est
}

// UnmarshalJSON decodes either plain `bindings` JSON or compact `packed` base64 JSON.
func (r *AccountEncRing) UnmarshalJSON(data []byte) error {
	var wire accountEncRingWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	r.UpdatedAtMs = wire.UpdatedAtMs
	if wire.Packed != "" {
		bindings, err := unpackAccountEncBindings(wire.Packed)
		if err != nil {
			return err
		}
		r.Bindings = bindings
		return nil
	}
	r.Bindings = wire.Bindings
	if len(r.Bindings) > MaxAccountEncBindings {
		r.Bindings = slices.Clone(r.Bindings[len(r.Bindings)-MaxAccountEncBindings:])
	}
	return nil
}

func packAccountEncBindings(bindings []ReasoningIDBinding) string {
	totalRS := 0
	for _, b := range bindings {
		if isLowerHex32(b.EncHash) && codexprim.IsValidOpenAIReasoningID(b.ItemID) {
			totalRS++
		}
	}
	rsBudget := max((maxAccountEncPackedRawBytes-17*len(bindings))/25, 0)
	skipRS := max(totalRS-rsBudget, 0)
	buf := make([]byte, 0, min(17*len(bindings)+25*min(totalRS, rsBudget), maxAccountEncPackedRawBytes))
	for _, b := range bindings {
		hasRS := isLowerHex32(b.EncHash) && codexprim.IsValidOpenAIReasoningID(b.ItemID)
		keepRS := hasRS && skipRS == 0
		if hasRS && skipRS > 0 {
			skipRS--
		}
		buf = encodePackedBinding(buf, b, keepRS)
	}
	return base64.RawStdEncoding.EncodeToString(buf)
}

func encodePackedBinding(dst []byte, b ReasoningIDBinding, allowRS bool) []byte {
	var hBuf [16]byte
	if len(b.EncHash) != 32 {
		return dst
	}
	if n, err := hex.Decode(hBuf[:], []byte(b.EncHash)); err != nil || n != 16 {
		return dst
	}
	if allowRS {
		var idBuf [25]byte
		if n, err := hex.Decode(idBuf[:], []byte(b.ItemID[3:])); err == nil && n == 25 {
			return append(append(append(dst, 1), hBuf[:]...), idBuf[:]...)
		}
	}
	return append(append(dst, 0), hBuf[:]...)
}

func unpackAccountEncBindings(encoded string) ([]ReasoningIDBinding, error) {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	out := make([]ReasoningIDBinding, 0, min(len(raw)/17, MaxAccountEncBindings))
	for pos := 0; pos < len(raw); {
		b, nextPos, ok := decodeOnePackedBinding(raw, pos)
		if !ok {
			return nil, errCorruptAccountEncRing
		}
		out, pos = append(out, b), nextPos
	}
	if len(out) > MaxAccountEncBindings {
		out = slices.Clone(out[len(out)-MaxAccountEncBindings:])
	}
	return out, nil
}

func decodeOnePackedBinding(raw []byte, pos int) (ReasoningIDBinding, int, bool) {
	if pos < 0 || len(raw)-pos < 17 || raw[pos] > 1 {
		return ReasoningIDBinding{}, 0, false
	}
	h := hex.EncodeToString(raw[pos+1 : pos+17])
	if raw[pos] == 0 {
		return ReasoningIDBinding{EncHash: h}, pos + 17, true
	}
	if len(raw)-pos < 42 {
		return ReasoningIDBinding{}, 0, false
	}
	return ReasoningIDBinding{EncHash: h, ItemID: "rs_" + hex.EncodeToString(raw[pos+17:pos+42])}, pos + 42, true
}
