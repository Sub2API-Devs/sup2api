package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type contentRectifyResult struct {
	normTools          []byte
	removedContentIdxs []int
	preContentLen      int
	finalContentLen    int
	hasContentParts    bool
	strippedEncrypted  bool
}

type partEncryptedDecision uint8

const (
	partKeepIntact partEncryptedDecision = iota
	partKeepDeleteEncKey
	partDropElement
)

type partArrayRectifyOutcome struct {
	removedIdxs       []int
	preLen            int
	finalLen          int
	strippedUntrusted bool
}

func isToolOutputItemType(typ string) bool {
	if toolOutputItemPrefix(typ) != "" {
		return true
	}
	switch typ {
	case "computer_call_output", "shell_call_output", "apply_patch_call_output":
		return true
	default:
		return false
	}
}

func partHasPlainOrMediaPayload(part gjson.Result) bool {
	return part.Get("text").Exists() ||
		part.Get("refusal").Exists() ||
		part.Get("image_url").Exists() ||
		part.Get("file_id").Exists() ||
		part.Get("file_data").Exists() ||
		part.Get("file_url").Exists() ||
		part.Get("audio_url").Exists() ||
		part.Get("input_audio").Exists()
}

func decidePartEncryptedAction(part gjson.Result, ids TurnIdentity) (partEncryptedDecision, bool) {
	if !part.IsObject() {
		return partKeepIntact, false
	}
	enc := part.Get("encrypted_content")
	if strings.TrimSpace(part.Get("type").Str) == "encrypted_content" {
		if enc.Type == gjson.String && isTrustedAccountFernet(enc.Str, ids) {
			return partKeepIntact, false
		}
		return partDropElement, true
	}
	if !enc.Exists() {
		return partKeepIntact, false
	}
	if enc.Type == gjson.String && isTrustedAccountFernet(enc.Str, ids) {
		return partKeepIntact, false
	}
	if enc.Type == gjson.Null {
		return partKeepDeleteEncKey, false
	}
	if partHasPlainOrMediaPayload(part) {
		return partKeepDeleteEncKey, true
	}
	return partDropElement, true
}

func sanitizeKeptContentPart(
	d *jsonedit.Doc,
	part gjson.Result,
	deleteEnc, responsesLite, emulateClient bool,
	profile ModelProfile,
) {
	if !part.IsObject() {
		return
	}
	if emulateClient && part.Get("prompt_cache_breakpoint").Exists() {
		d.Object(part).Delete("prompt_cache_breakpoint")
	}
	if emulateClient && part.Get("cache_control").Exists() {
		d.Object(part).Delete("cache_control")
	}
	if deleteEnc {
		d.Object(part).Delete("encrypted_content")
	}
	if part.Get("type").Str != "input_image" {
		return
	}
	det := part.Get("detail")
	if responsesLite {
		if det.Exists() {
			d.Object(part).Delete("detail")
		}
	} else if det.Type == gjson.String && strings.EqualFold(strings.TrimSpace(det.Str), "original") && !profile.SupportsImageDetailOriginal {
		d.Replace(det, []byte(`"high"`))
	}
}

func sanitizeStandalonePartSlice(rawPart []byte, deleteEnc, responsesLite, emulateClient bool, profile ModelProfile) []byte {
	edited, err := jsonedit.Edit(rawPart, func(sub *jsonedit.Doc) {
		sanitizeKeptContentPart(sub, sub.Root(), deleteEnc, responsesLite, emulateClient, profile)
	})
	if err != nil {
		return rawPart
	}
	return edited
}

func rectifyPartArray(
	d *jsonedit.Doc, src []byte, arr gjson.Result, ids TurnIdentity,
	responsesLite, emulateClient bool, profile ModelProfile, emptyOnStrip []byte,
) partArrayRectifyOutcome {
	elems := arr.Array()
	out := partArrayRectifyOutcome{preLen: len(elems), finalLen: len(elems)}
	if len(elems) == 0 {
		return out
	}
	decisions := make([]partEncryptedDecision, len(elems))
	for i, part := range elems {
		dec, untrusted := decidePartEncryptedAction(part, ids)
		decisions[i] = dec
		if untrusted {
			out.strippedUntrusted = true
		}
		if dec == partDropElement {
			out.removedIdxs = append(out.removedIdxs, i)
		}
	}
	if len(out.removedIdxs) == 0 {
		for i, part := range elems {
			sanitizeKeptContentPart(d, part, decisions[i] == partKeepDeleteEncKey, responsesLite, emulateClient, profile)
		}
		return out
	}
	out.finalLen = len(elems) - len(out.removedIdxs)
	if out.finalLen == 0 {
		d.Replace(arr, emptyOnStrip)
		return out
	}
	kept := make([][]byte, 0, out.finalLen)
	for i, part := range elems {
		if decisions[i] == partDropElement {
			continue
		}
		kept = append(kept, sanitizeStandalonePartSlice(sliceOfResult(src, part), decisions[i] == partKeepDeleteEncKey, responsesLite, emulateClient, profile))
	}
	d.Replace(arr, joinJSONArray(kept))
	return out
}

func hasNonEmptyToolPayloadValue(v gjson.Result) bool {
	if !v.Exists() || v.Type == gjson.Null {
		return false
	}
	if v.Type == gjson.String {
		return v.Str != ""
	}
	if v.IsArray() {
		return len(v.Array()) > 0
	}
	return true
}

func rectifyToolOutputItem(
	d *jsonedit.Doc, src []byte, item gjson.Result, ids TurnIdentity,
	responsesLite, emulateClient bool, profile ModelProfile,
) bool {
	outField := item.Get("output")
	ciField := item.Get("content_items")
	strippedParts, strippedUntrusted, hasRemaining, outReplaced := false, false, false, false

	if outField.IsArray() {
		res := rectifyPartArray(d, src, outField, ids, responsesLite, emulateClient, profile, []byte(`""`))
		strippedUntrusted = strippedUntrusted || res.strippedUntrusted
		if len(res.removedIdxs) > 0 {
			strippedParts, outReplaced = true, res.finalLen == 0
		}
		hasRemaining = hasRemaining || res.finalLen > 0
	} else {
		hasRemaining = hasRemaining || hasNonEmptyToolPayloadValue(outField)
	}
	if ciField.IsArray() {
		res := rectifyPartArray(d, src, ciField, ids, responsesLite, emulateClient, profile, []byte("[]"))
		strippedUntrusted = strippedUntrusted || res.strippedUntrusted
		strippedParts = strippedParts || len(res.removedIdxs) > 0
		hasRemaining = hasRemaining || res.finalLen > 0
	} else {
		hasRemaining = hasRemaining || hasNonEmptyToolPayloadValue(ciField)
	}
	topEnc := item.Get("encrypted_content")
	topEncStripped := topEnc.Exists() && topEnc.Type != gjson.Null &&
		(topEnc.Type != gjson.String || !isTrustedAccountFernet(topEnc.Str, ids))
	if (strippedParts || topEncStripped) && !hasRemaining && !outReplaced {
		if outField.Exists() {
			d.Replace(outField, []byte(`""`))
		} else {
			d.Object(item).Set("output", []byte(`""`))
		}
	}
	return strippedUntrusted
}

func filterSliceByRemovedIndices[T any](in []T, removedIdxs []int) []T {
	if len(removedIdxs) == 0 || len(in) == 0 {
		return in
	}
	out := make([]T, 0, max(0, len(in)-len(removedIdxs)))
	rmPos := 0
	for i, elem := range in {
		if rmPos < len(removedIdxs) && removedIdxs[rmPos] == i {
			rmPos++
			continue
		}
		out = append(out, elem)
	}
	return out
}
