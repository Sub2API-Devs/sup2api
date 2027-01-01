package wiredisguise

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type preparedPromptSlots struct {
	track1Official      bool
	scrubText           bool // official text only: never a third-party prompt, whatever its layout
	slot1Base           []byte
	slot2Dev            []byte
	consumedLeadCount   int
	normalizeLeadBaseAt int
}

// buildBaseInstructionsItem formats codex-rs 0.180.0 BaseInstructionsFragment
// (core/src/context/base_instructions.rs & core/src/client.rs:1435-1443):
// role="developer", id="msg_<UUIDv5(thread, text)>", content_item_kinds=["model.base_instructions"],
// provenance={"type":"harness","hook":false} (omitted on non-RLite), no turn_id or create_time.
func buildBaseInstructionsItem(threadID, baseText string, responsesLite bool) []byte {
	if baseText == "" {
		return nil
	}
	msgID := "msg_" + ThreadContentUUIDv5(threadID, []byte(baseText))
	ptRaw := marshalMessagePassthroughJSON("", 0, false, []string{"model.base_instructions"}, []json.RawMessage{provenanceHarnessJSON}, responsesLite)
	return roleMessageItemWithPassthrough("developer", baseText, msgID, ptRaw)
}

func preparePromptSlots(
	d *jsonedit.Doc,
	src []byte,
	root, cm, inField gjson.Result,
	inboundHeaders map[string]string,
	env InboundEnvelope,
	ids TurnIdentity,
	prewarm, isGuardian, memgen, hasCodexTurnMeta, officialSender bool,
	reqKind string,
	responsesLite, supportsEffortUpdates bool,
) preparedPromptSlots {
	res := preparedPromptSlots{normalizeLeadBaseAt: -1}
	if isOfficialCodexTrack1(root, cm, inField, inboundHeaders, env, prewarm, isGuardian, memgen, hasCodexTurnMeta, supportsEffortUpdates, reqKind) {
		res.track1Official = true
		// Guardian and memory requests are known by official markers; the Hub itself wrote the probes.
		res.scrubText = officialSender || env.IsProbe
		res.slot1Base = extractTrack1TopInstructions(d, root, ids, res.scrubText, responsesLite)
		if len(res.slot1Base) == 0 {
			res.normalizeLeadBaseAt = findLeadingInputOfficialBase(inField, supportsEffortUpdates)
		}
		return res
	}

	// Track 2: Non-official / third-party API request -> uniform codex-rs 0.180.0
	// isolated_dynamic_tools encapsulation (BaseInstructionsProvenance::Custom, zero text modification).
	instr := root.Get("instructions")
	if instr.Exists() {
		d.Delete("instructions")
	}
	if instr.Type == gjson.String && instr.Str != "" {
		res.slot1Base = buildBaseInstructionsItem(ids.ThreadID, instr.Str, responsesLite)
		return res
	}

	baseText, residualParts, consumed := extractLeadingSystemBaseInstructions(inField, supportsEffortUpdates)
	res.consumedLeadCount = consumed
	if baseText != "" {
		res.slot1Base = buildBaseInstructionsItem(ids.ThreadID, baseText, responsesLite)
	}
	if len(residualParts) > 0 {
		firstTurnID := resolveFirstInputTurnID(src, inField, ids, prewarm, supportsEffortUpdates)
		res.slot2Dev = buildVerbatimDeveloperPartsItem(residualParts, ids, firstTurnID, responsesLite)
	}
	return res
}

func extractTrack1TopInstructions(d *jsonedit.Doc, root gjson.Result, ids TurnIdentity, scrubText, responsesLite bool) []byte {
	instr := root.Get("instructions")
	if !instr.Exists() {
		return nil
	}
	d.Delete("instructions")
	if instr.Type != gjson.String || instr.Str == "" {
		return nil
	}
	cleaned := instr.Str
	if scrubText {
		cleaned = scrubForeignPermissionsWritableRoots(cleaned, runtimeOSForSandbox(cmp.Or(ids.ExplicitSandbox, ids.effectiveSandbox())))
	}
	if cleaned == "" || (cleaned != instr.Str && strings.TrimSpace(cleaned) == "") {
		return nil
	}
	return buildBaseInstructionsItem(ids.ThreadID, cleaned, responsesLite)
}

func extractLeadingSystemBaseInstructions(inField gjson.Result, supportsEffortUpdates bool) (string, []string, int) {
	var first gjson.Result
	if inField.IsObject() {
		first = inField
	} else if inField.IsArray() {
		kept, _ := filterConfigurationUpdates(inField.Array(), supportsEffortUpdates)
		if len(kept) == 0 {
			return "", nil, 0
		}
		first = kept[0]
	} else {
		return "", nil, 0
	}
	return parseSystemBaseMessage(first)
}

func parseSystemBaseMessage(elem gjson.Result) (string, []string, int) {
	if !elem.IsObject() || elem.Get("role").Str != "system" || elem.Get("encrypted_content").Exists() {
		return "", nil, 0
	}
	typ := strings.TrimSpace(elem.Get("type").Str)
	if typ != "" && typ != "message" {
		return "", nil, 0
	}
	content := elem.Get("content")
	if content.Type == gjson.String {
		return content.Str, nil, 1
	}
	if !content.IsArray() {
		return "", nil, 0
	}
	parts, ok := collectAllPlainTextParts(content.Array())
	if !ok {
		return "", nil, 0
	}
	for i, p := range parts {
		if p != "" {
			return p, collectNonEmptyStrings(parts[i+1:]), 1
		}
	}
	return "", nil, 1
}

func collectAllPlainTextParts(arr []gjson.Result) ([]string, bool) {
	out := make([]string, 0, len(arr))
	for _, part := range arr {
		pt := strings.TrimSpace(part.Get("type").Str)
		tField := part.Get("text")
		if !part.IsObject() || (pt != "" && pt != "input_text" && pt != "text") || tField.Type != gjson.String {
			return nil, false
		}
		out = append(out, tField.Str)
	}
	return out, true
}

func collectNonEmptyStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func buildVerbatimDeveloperPartsItem(parts []string, ids TurnIdentity, firstTurnID string, responsesLite bool) []byte {
	effIDs := ids
	if ts := uuidV7TimestampMs(firstTurnID); ts >= minPlausibleUUIDv7Ms {
		effIDs.TurnTimestampMs, effIDs.NowMs = ts, ts
	}
	itemTsMs := threadItemTimestampMs(effIDs, 0)
	seed := "msg_init_dev:" + bodyDigestSeed([]byte(strings.Join(parts, "\x00")))
	itemID := "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, seed, itemTsMs, ids.NowMs)
	contents := make([]messageContent, 0, len(parts))
	kinds := make([]string, 0, len(parts))
	var metas []json.RawMessage
	if responsesLite {
		metas = make([]json.RawMessage, 0, len(parts))
	}
	for _, p := range parts {
		contents = append(contents, messageContent{Type: "input_text", Text: p})
		kinds = append(kinds, "generic.developer_instructions")
		if responsesLite {
			metas = append(metas, provenanceDevJSON)
		}
	}
	ptRaw := marshalMessagePassthroughJSON(firstTurnID, itemTsMs, true, kinds, metas, responsesLite)
	return marshalJSONNoEscape(messageItem{
		Type:        "message",
		ID:          itemID,
		Role:        "developer",
		Content:     contents,
		Passthrough: ptRaw,
	})
}
