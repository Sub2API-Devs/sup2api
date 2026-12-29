package engine

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"strings"
)

// PrepareUpstreamRequest normalizes an inbound Gemini GenerateContentRequest according to HubSettings. The session ID is
// rewritten for the account in every case: one ID seen from two accounts would link them.
func PrepareUpstreamRequest(rawReq map[string]any, model string, settings HubSettings, isACP bool, accountID int64) map[string]any {
	if rawReq == nil {
		rawReq = map[string]any{}
	}
	if !settings.NormalizeRequests {
		return passthroughRequest(rawReq, settings.StripBillingHeaders, accountID)
	}

	rawContents, _ := rawReq["contents"].([]any)
	firstModelIdx := findFirstModelTurn(rawContents)
	callNameByID := make(map[string]string)
	var extraSys []string
	var contents []any
	prevRole := ""

	for i, item := range rawContents {
		cm, _ := item.(map[string]any)
		if cm == nil {
			continue
		}
		rawRole := strings.ToLower(strings.TrimSpace(strField(cm, "role")))
		rawParts := asPartsSlice(cm["parts"])
		if rawRole == "system" || rawRole == "developer" {
			extraSys = appendPartTexts(extraSys, rawParts)
			continue
		}
		role := normalizeTurnRole(rawRole, prevRole, rawParts)
		preModel := firstModelIdx == -1 || i < firstModelIdx
		normParts := normalizeTurnParts(rawParts, preModel, settings.StripBillingHeaders, callNameByID)
		if len(normParts) == 0 {
			continue
		}
		prevRole = role
		contents = appendOrMergeTurn(contents, role, normParts)
	}

	hoistThoughtsAndFillSignatures(contents, model)

	rawSys := cmp.Or(rawReq["systemInstruction"], rawReq["system_instruction"])
	sysInst := BuildCanonicalSystemInstruction(extraSys, rawSys, true, settings.StripBillingHeaders, isACP)

	out := map[string]any{"contents": contents}
	if sysInst != nil {
		out["systemInstruction"] = sysInst
	}
	tools, hasFuncs := normalizeRequestTools(rawReq["tools"])
	if len(tools) > 0 {
		out["tools"] = tools
	}
	if hasFuncs {
		if tc := normalizeToolConfig(firstAny(rawReq, "toolConfig", "tool_config")); tc != nil {
			out["toolConfig"] = tc
		}
	}
	if ss, ok := firstAny(rawReq, "safetySettings", "safety_settings").([]any); ok && len(ss) > 0 {
		out["safetySettings"] = ss
	}
	if gc := normalizeGenerationConfig(firstAny(rawReq, "generationConfig", "generation_config"), model); gc != nil {
		out["generationConfig"] = gc
	}
	if sid := firstString(rawReq, "sessionId", "session_id"); sid != "" {
		out["sessionId"] = accountSessionID(accountID, sid)
	}
	return out
}

// accountSessionID derives the session ID an account shows upstream: a signed decimal int64, as Antigravity sends it.
func accountSessionID(accountID int64, sid string) string {
	sum := sha256.Sum256([]byte("agy-session:" + strconv.FormatInt(accountID, 10) + ":" + sid))
	return strconv.FormatInt(int64(binary.BigEndian.Uint64(sum[:8])), 10)
}

func passthroughRequest(rawReq map[string]any, stripBilling bool, accountID int64) map[string]any {
	cloned := cloneJSONMap(rawReq)
	for _, key := range []string{"sessionId", "session_id"} {
		if sid := strField(cloned, key); sid != "" {
			cloned[key] = accountSessionID(accountID, sid)
		}
	}
	if !stripBilling {
		return cloned
	}
	for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
		if sm, ok := cloned[sysKey].(map[string]any); ok {
			scrubBillingInParts(asPartsSlice(sm["parts"]))
		}
	}
	if list, ok := cloned["contents"].([]any); ok {
		for _, c := range list {
			if cm, _ := c.(map[string]any); cm != nil {
				scrubBillingInParts(asPartsSlice(cm["parts"]))
			}
		}
	}
	return cloned
}

func scrubBillingInParts(parts []any) {
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if txt, ok := pm["text"].(string); ok && txt != "" {
			pm["text"] = StripBillingHeadersOnly(txt)
		}
	}
}

func findFirstModelTurn(contents []any) int {
	for i, c := range contents {
		cm, _ := c.(map[string]any)
		r := strings.ToLower(strings.TrimSpace(strField(cm, "role")))
		if r == "model" || r == "assistant" {
			return i
		}
	}
	return -1
}

func normalizeTurnRole(rawRole, prevRole string, parts []any) string {
	switch rawRole {
	case "user", "tool", "function":
		return "user"
	case "model", "assistant":
		return "model"
	}
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm["functionResponse"] != nil || pm["function_response"] != nil {
			return "user"
		}
	}
	if prevRole == "" || prevRole == "model" {
		return "user"
	}
	return "model"
}

func normalizeTurnParts(rawParts []any, preModel, stripBilling bool, callNameByID map[string]string) []any {
	var out []any
	for _, rp := range rawParts {
		pm, _ := rp.(map[string]any)
		if np := normalizeSinglePart(pm, preModel, stripBilling, callNameByID); np != nil {
			out = append(out, np)
		}
	}
	return out
}

func normalizeSinglePart(pm map[string]any, preModel, stripBilling bool, callNameByID map[string]string) map[string]any {
	if pm == nil {
		return nil
	}
	out := make(map[string]any)
	if txt, hasTxt := pm["text"].(string); hasTxt {
		if stripBilling {
			txt = StripBillingHeadersOnly(txt)
		}
		out["text"] = CleanWAFTriggers(txt, preModel)
	}
	if thought, _ := pm["thought"].(bool); thought {
		out["thought"] = true
	}
	if sig := cmp.Or(strField(pm, "thoughtSignature"), strField(pm, "thought_signature")); sig != "" {
		out["thoughtSignature"] = sig
	}
	copyPartMediaAndCalls(pm, out, callNameByID)
	if len(out) == 0 || (len(out) == 1 && out["text"] == "") {
		return nil
	}
	return out
}

func copyPartMediaAndCalls(pm, out map[string]any, callNameByID map[string]string) {
	if inl, _ := firstAny(pm, "inlineData", "inline_data").(map[string]any); inl != nil {
		data := strField(inl, "data")
		mime := cmp.Or(strField(inl, "mimeType"), strField(inl, "mime_type"), "application/octet-stream")
		if data != "" {
			out["inlineData"] = map[string]any{"mimeType": mime, "data": data}
		}
	}
	if fd, _ := firstAny(pm, "fileData", "file_data").(map[string]any); fd != nil {
		if uri := cmp.Or(strField(fd, "fileUri"), strField(fd, "file_uri")); uri != "" {
			m := map[string]any{"fileUri": uri}
			if mime := cmp.Or(strField(fd, "mimeType"), strField(fd, "mime_type")); mime != "" {
				m["mimeType"] = mime
			}
			out["fileData"] = m
		}
	}
	if fc, _ := firstAny(pm, "functionCall", "function_call").(map[string]any); fc != nil {
		copyFunctionCall(fc, out, callNameByID)
	}
	if fr, _ := firstAny(pm, "functionResponse", "function_response").(map[string]any); fr != nil {
		copyFunctionResponse(fr, out, callNameByID)
	}
}

func copyFunctionCall(fc, out map[string]any, callNameByID map[string]string) {
	name := strings.TrimSpace(strField(fc, "name"))
	if name == "" {
		return
	}
	args, _ := fc["args"].(map[string]any)
	if args == nil {
		args = map[string]any{}
	}
	fcm := map[string]any{"name": name, "args": args}
	if id := strField(fc, "id"); id != "" {
		fcm["id"] = id
		callNameByID[id] = name
	}
	out["functionCall"] = fcm
}

func copyFunctionResponse(fr, out map[string]any, callNameByID map[string]string) {
	id := strField(fr, "id")
	name := strings.TrimSpace(cmp.Or(strField(fr, "name"), callNameByID[id]))
	if name == "" {
		return
	}
	respObj, ok := fr["response"].(map[string]any)
	if !ok || respObj == nil {
		respObj = map[string]any{"output": cmp.Or(fr["response"], any(""))}
	}
	frm := map[string]any{"name": name, "response": respObj}
	if id != "" {
		frm["id"] = id
	}
	out["functionResponse"] = frm
}

func appendOrMergeTurn(contents []any, role string, parts []any) []any {
	if len(contents) > 0 {
		last := contents[len(contents)-1].(map[string]any)
		if last["role"] == role {
			last["parts"] = append(last["parts"].([]any), parts...)
			return contents
		}
	}
	return append(contents, map[string]any{"role": role, "parts": parts})
}

func hoistThoughtsAndFillSignatures(contents []any, model string) {
	isClaude := strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "claude-")
	for _, c := range contents {
		cm := c.(map[string]any)
		if cm["role"] == "model" {
			hoistSingleModelTurn(cm, isClaude)
		}
	}
}

func hoistSingleModelTurn(cm map[string]any, isClaude bool) {
	parts := cm["parts"].([]any)
	var thoughts, others []any
	hasSig := false
	var firstFC map[string]any
	for _, p := range parts {
		pm := p.(map[string]any)
		if strField(pm, "thoughtSignature") != "" {
			hasSig = true
		}
		if pm["functionCall"] != nil && firstFC == nil {
			firstFC = pm
		}
		if th, _ := pm["thought"].(bool); th {
			thoughts = append(thoughts, pm)
		} else {
			others = append(others, pm)
		}
	}
	cm["parts"] = append(thoughts, others...)
	if !isClaude && !hasSig && firstFC != nil {
		firstFC["thoughtSignature"] = DummyThoughtSignature
	}
}
