package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

func isCompactionReplayItemType(typ string) bool {
	return typ == "compaction" || typ == "compaction_summary" || typ == "context_compaction"
}

func isTrustedAccountFernet(raw string, ids TurnIdentity) bool {
	trimmed := strings.TrimSpace(raw)
	if !codexprim.IsValidOpenAIFernet(trimmed) {
		return false
	}
	if ids.EncryptedRectifyDisabled {
		return true
	}
	encHash := codexprim.ShortSHA256Hex(trimmed, 16)
	if ids.ReasoningCacheChecked {
		_, ok := ids.ReasoningIDsByEncHash[encHash]
		return ok
	}
	return !ids.ForceSalted
}

func hasNonEmptyTextOrParts(v gjson.Result) bool {
	if v.Type == gjson.String {
		return strings.TrimSpace(v.Str) != ""
	}
	if !v.IsArray() {
		return false
	}
	for _, part := range v.Array() {
		if part.Type == gjson.String && strings.TrimSpace(part.Str) != "" {
			return true
		}
		if part.IsObject() && strings.TrimSpace(part.Get("text").Str) != "" {
			return true
		}
	}
	return false
}

func hasNonEmptyCompactionPlaintext(item gjson.Result) bool {
	return hasNonEmptyTextOrParts(item.Get("summary")) ||
		hasNonEmptyTextOrParts(item.Get("content")) ||
		hasNonEmptyTextOrParts(item.Get("text"))
}

func sanitizeCompactionReplayItem(d *jsonedit.Doc, item gjson.Result, ids TurnIdentity, strippedPartEnc bool) bool {
	obj := d.Object(item)
	stripID := ids.ForceSalted || strippedPartEnc
	if enc := item.Get("encrypted_content"); enc.Exists() {
		if enc.Type != gjson.String || !isTrustedAccountFernet(enc.Str, ids) {
			obj.Delete("encrypted_content")
			stripID = true
			if !hasNonEmptyCompactionPlaintext(item) {
				return true
			}
		}
	}
	idRes := item.Get("id")
	if idRes.Exists() && (stripID || idRes.Type != gjson.String || shouldStripReplayItemID(item, strings.TrimSpace(idRes.Str))) {
		obj.Delete("id")
	}
	return false
}

func shouldDropEmptiedReplayMessage(item gjson.Result, rect contentRectifyResult, untrustedEnc, keptTopEnc bool) bool {
	if keptTopEnc || (!untrustedEnc && len(rect.removedContentIdxs) == 0) {
		return false
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	if typ != "agent_message" && typ != "" && typ != "message" {
		return false
	}
	if rect.hasContentParts {
		return rect.finalContentLen == 0
	}
	c := item.Get("content")
	return !c.Exists() || c.Type == gjson.Null
}

func sanitizeGeneralReplayItem(d *jsonedit.Doc, item gjson.Result, ids TurnIdentity, rect contentRectifyResult) bool {
	obj := d.Object(item)
	untrustedEnc := rect.strippedEncrypted
	keptTopEnc := false
	if enc := item.Get("encrypted_content"); enc.Exists() {
		if enc.Type == gjson.String && isTrustedAccountFernet(enc.Str, ids) {
			keptTopEnc = true
		} else {
			obj.Delete("encrypted_content")
			untrustedEnc = true
		}
	}
	if efa := item.Get("encrypted_function_args"); efa.Exists() {
		if !sanitizeEncryptedFunctionArgs(d, obj, item, efa, ids) {
			untrustedEnc = true
		}
	}
	if shouldDropEmptiedReplayMessage(item, rect, untrustedEnc, keptTopEnc) {
		return true
	}
	if strings.TrimSpace(item.Get("type").Str) == "web_search_call" {
		// codex-rs ResponseItem::WebSearchCall has neither field, so a replay never carries them.
		obj.Delete("results")
		obj.Delete("action.sources")
	}
	idRes := item.Get("id")
	if idRes.Exists() && (ids.ForceSalted || untrustedEnc || len(rect.removedContentIdxs) > 0 || idRes.Type != gjson.String || shouldStripReplayItemID(item, strings.TrimSpace(idRes.Str))) {
		obj.Delete("id")
	}
	return false
}

func sanitizeEncryptedFunctionArgs(d *jsonedit.Doc, obj jsonedit.Object, item, efa gjson.Result, ids TurnIdentity) bool {
	if efa.Type == gjson.String {
		if isTrustedAccountFernet(efa.Str, ids) {
			return true
		}
		obj.Delete("encrypted_function_args")
		return false
	}
	if !efa.IsArray() {
		obj.Delete("encrypted_function_args")
		return false
	}
	elems := efa.Array()
	if len(elems) == 0 {
		if ids.ForceSalted && !ids.EncryptedRectifyDisabled {
			obj.Delete("encrypted_function_args")
			return false
		}
		return true
	}
	keptNames, allTrusted := partitionEncryptedArgElements(item, elems, ids)
	if allTrusted {
		return true
	}
	scrubUntrustedEncryptedArgValues(d, item, elems, ids)
	if len(keptNames) > 0 {
		d.Replace(efa, marshalJSONNoEscape(keptNames))
	} else {
		obj.Delete("encrypted_function_args")
	}
	return false
}

func partitionEncryptedArgElements(item gjson.Result, elems []gjson.Result, ids TurnIdentity) ([]string, bool) {
	argsRes := item.Get("arguments")
	var argsObj gjson.Result
	hasArgsObj := false
	if argsRes.Type == gjson.String && gjson.Valid(argsRes.Str) {
		argsObj = gjson.Parse(argsRes.Str)
		hasArgsObj = argsObj.IsObject()
	}
	kept := make([]string, 0, len(elems))
	allTrusted := true
	for _, el := range elems {
		if name, ok := trustedEncryptedArgElement(el, argsObj, hasArgsObj, ids); ok {
			kept = append(kept, name)
		} else {
			allTrusted = false
		}
	}
	return kept, allTrusted
}

func trustedEncryptedArgElement(el, argsObj gjson.Result, hasArgsObj bool, ids TurnIdentity) (string, bool) {
	if el.Type != gjson.String {
		return "", false
	}
	trimmed := strings.TrimSpace(el.Str)
	if isTrustedAccountFernet(trimmed, ids) {
		return el.Str, true
	}
	if hasArgsObj {
		if v := argsObj.Get(gjson.Escape(trimmed)); v.Type == gjson.String && isTrustedAccountFernet(v.Str, ids) {
			return trimmed, true
		}
	}
	return "", false
}

func scrubUntrustedEncryptedArgValues(d *jsonedit.Doc, item gjson.Result, elems []gjson.Result, ids TurnIdentity) {
	argsRes := item.Get("arguments")
	if argsRes.Type != gjson.String || !gjson.Valid(argsRes.Str) {
		return
	}
	editedArgs, err := jsonedit.Edit([]byte(argsRes.Str), func(sub *jsonedit.Doc) {
		clearListedUntrustedArgFields(sub, elems, ids)
	})
	if err == nil && string(editedArgs) != argsRes.Str {
		d.Replace(argsRes, marshalJSONNoEscape(string(editedArgs)))
	}
}

func clearListedUntrustedArgFields(sub *jsonedit.Doc, elems []gjson.Result, ids TurnIdentity) {
	root := sub.Root()
	if !root.IsObject() {
		return
	}
	for _, el := range elems {
		if el.Type != gjson.String {
			continue
		}
		v := root.Get(gjson.Escape(strings.TrimSpace(el.Str)))
		if v.Type == gjson.String && !isTrustedAccountFernet(v.Str, ids) {
			sub.Replace(v, []byte(`""`))
		}
	}
}
