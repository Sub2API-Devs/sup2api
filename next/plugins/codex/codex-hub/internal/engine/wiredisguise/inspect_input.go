package wiredisguise

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

type singlePassInputScan struct {
	anchorSeed         string
	activeTurnIdx      int
	activeTurnSeed     string
	numInputImages     int
	inputItemCount     int
	inputTailDigest    string
	userTurnDigests    []string
	presentEncHashes   []string
	toolOutputs        []ObservedToolOutput
	missingCallIDs     []string
	missingMsgHashes   []string
	isToolContinuation bool
	hasHistoryItems    bool
	hasTurnInput       bool
	hasInputFile       bool
	hasAdditionalTools bool
}

type inputObjectScanner struct {
	rawBody            []byte
	userID             int64
	apiKeyID           int64
	hasInputFileSubstr bool
	anchorDone         bool
	stepHasEncrypted   bool
	seenNonUser        bool
	userOrd            int
	byCallIdx          map[string]int
	satisfiedCallIDs   map[string]bool
	writeAnchor        func(tag, val string)
	res                *singlePassInputScan
}

func writeInputAnchorSegment(h hash.Hash, hasAnchor *bool, tag, val string) {
	val = strings.TrimSpace(stripInlineSystemReminders(val))
	if val == "" {
		return
	}
	h.Write([]byte(tag))
	if len(val) > maxPromptScanItemSample {
		val = val[:maxPromptScanItemSample]
	}
	h.Write([]byte(val))
	h.Write([]byte{0})
	*hasAnchor = true
}

func scanInboundInputSinglePass(rawBody []byte, root gjson.Result, userID, apiKeyID int64) singlePassInputScan {
	var res singlePassInputScan
	in := root.Get("input")
	anchorH := sha256.New()
	anchorH.Write([]byte("sub2api-conv-anchor:v2\x00"))
	hasAnchor := false
	writeAnchor := func(tag, val string) {
		writeInputAnchorSegment(anchorH, &hasAnchor, tag, val)
	}
	if instr := root.Get("instructions"); instr.Type == gjson.String && strings.TrimSpace(instr.Str) != "" {
		writeAnchor("instr:", instr.Str)
	}
	if !in.Exists() || in.Type == gjson.Null {
		if hasAnchor {
			res.anchorSeed = "anchor:" + hex.EncodeToString(anchorH.Sum(nil)[:16])
		}
		return res
	}
	if in.Type == gjson.String {
		res.inputItemCount = 1
		res.inputTailDigest = codexprim.ShortSHA256Hex(in.Raw, 16)
		scanStringInboundInput(rawBody, in, anchorH, &hasAnchor, writeAnchor, &res)
		return res
	}

	sc := inputObjectScanner{
		rawBody:            rawBody,
		userID:             userID,
		apiKeyID:           apiKeyID,
		hasInputFileSubstr: strings.Contains(in.Raw, "input_file"),
		byCallIdx:          make(map[string]int),
		writeAnchor:        writeAnchor,
		res:                &res,
	}
	if in.IsObject() {
		res.inputItemCount = 1
		res.inputTailDigest = codexprim.ShortSHA256Hex(in.Raw, 16)
		sc.visitObj(in, false)
	} else if in.IsArray() {
		items := in.Array()
		res.inputItemCount = len(items)
		if len(items) > 0 {
			res.inputTailDigest = codexprim.ShortSHA256Hex(items[len(items)-1].Raw, 16)
		}
		for _, item := range items {
			sc.visitObj(item, true)
		}
	}
	if hasAnchor {
		res.anchorSeed = "anchor:" + hex.EncodeToString(anchorH.Sum(nil)[:16])
	}
	return res
}

func scanStringInboundInput(
	rawBody []byte,
	in gjson.Result,
	anchorH hash.Hash,
	hasAnchor *bool,
	writeAnchor func(tag, val string),
	res *singlePassInputScan,
) {
	raw := sliceOfResult(rawBody, in)
	trimmed := strings.TrimSpace(in.Str)
	res.hasTurnInput = trimmed != ""
	if len(in.Raw) <= maxPromptScanItemSample && trimmed != "" && !isSyntheticUserContextText(trimmed) {
		writeAnchor("user:", in.Str)
	}
	if *hasAnchor {
		res.anchorSeed = "anchor:" + hex.EncodeToString(anchorH.Sum(nil)[:16])
	}
	if (len(raw) <= 1024 && trimmed == "") || isSyntheticUserContextText(in.Str) {
		return
	}
	cleaned := strings.TrimSpace(stripAllSyntheticContextSpans(in.Str))
	digest := bodyDigestSeed(raw)
	if cleaned != "" {
		clipped := cleaned
		if len(clipped) > maxPromptScanItemSample {
			clipped = clipped[:maxPromptScanItemSample]
		}
		res.activeTurnSeed = "uturn:0:" + bodyDigestSeed([]byte(cleaned))
		digest = bodyDigestSeed([]byte(clipped))
	} else {
		res.activeTurnSeed = "uturn:0:" + digest
	}
	res.userTurnDigests = []string{shortHex16(digest)}
}

func (sc *inputObjectScanner) visitObj(it gjson.Result, trackReasoning bool) {
	if !it.IsObject() {
		sc.res.hasTurnInput, sc.anchorDone, sc.stepHasEncrypted = true, true, false
		return
	}
	typ := strings.TrimSpace(it.Get("type").Str)
	role := strings.TrimSpace(it.Get("role").Str)
	if typ != "compaction_trigger" {
		sc.res.hasTurnInput = true
	}
	if typ == "additional_tools" {
		sc.res.hasAdditionalTools = true
	}
	if sc.hasInputFileSubstr && !sc.res.hasInputFile && itemHasInputFile(it, typ) {
		sc.res.hasInputFile = true
	}
	if !sc.anchorDone {
		sc.anchorDone = feedAnchorFromItem(sc.rawBody, it, typ, role, sc.writeAnchor)
	}
	sc.recordUserTurnOrContinuation(it, typ, role)
	if obs, ok := codexprim.ParseObservedToolOutput(it, typ); ok {
		obs.CallID = canonicalizeInboundCallID(sc.userID, sc.apiKeyID, obs.CallID)
		if idx, dup := sc.byCallIdx[obs.CallID]; dup {
			sc.res.toolOutputs[idx] = obs
		} else {
			sc.byCallIdx[obs.CallID] = len(sc.res.toolOutputs)
			sc.res.toolOutputs = append(sc.res.toolOutputs, obs)
		}
	}
	if trackReasoning {
		scanReasoningItem(it, typ, role, sc.userID, sc.apiKeyID, &sc.stepHasEncrypted, &sc.satisfiedCallIDs, &sc.res.missingCallIDs, &sc.res.missingMsgHashes)
	}
	codexprim.CollectItemEncryptedHashes(it, &sc.res.presentEncHashes)
}

func countContentInputImages(content gjson.Result) int {
	if !content.IsArray() {
		return 0
	}
	n := 0
	for _, part := range content.Array() {
		if part.IsObject() && strings.TrimSpace(part.Get("type").Str) == "input_image" {
			n++
		}
	}
	return n
}

func canonicalizeInboundCallID(userID, apiKeyID int64, rawCallID string) string {
	cid := strings.TrimSpace(rawCallID)
	if cid == "" || isGenuineOpenAICallID(cid) {
		return cid
	}
	return canonicalForeignCallIDForCaller(userID, apiKeyID, cid)
}

func (sc *inputObjectScanner) recordUserTurnOrContinuation(it gjson.Result, typ, role string) {
	if (typ == "" || typ == "message") && role == "user" {
		content := it.Get("content")
		imgCount := countContentInputImages(content)
		cleanUser := extractCleanUserContent(sc.rawBody, content)
		if cleanUser != "" {
			dig := bodyDigestSeed([]byte(cleanUser))
			sc.res.activeTurnIdx = sc.userOrd
			sc.res.activeTurnSeed = "uturn:" + strconv.Itoa(sc.userOrd) + ":" + dig
			sc.res.userTurnDigests = append(sc.res.userTurnDigests, shortHex16(dig))
			sc.userOrd++
			sc.res.isToolContinuation = false
			if sc.seenNonUser {
				sc.res.numInputImages = imgCount
				sc.seenNonUser = false
			} else {
				sc.res.numInputImages += imgCount
			}
		} else if imgCount > 0 {
			if sc.seenNonUser {
				sc.res.numInputImages = imgCount
				sc.seenNonUser = false
			} else {
				sc.res.numInputImages += imgCount
			}
		}
		return
	}
	isDevOrSys := (typ == "" || typ == "message") && (role == "developer" || role == "system")
	if typ != "additional_tools" && typ != "configuration_update" && !isDevOrSys {
		sc.seenNonUser = true
		sc.res.hasHistoryItems = true
		sc.res.isToolContinuation = isTurnContinuationItemType(typ)
	}
}

func shortHex16(h string) string {
	if len(h) > 16 {
		return h[:16]
	}
	return h
}

func isTurnContinuationItemType(typ string) bool {
	return toolOutputItemPrefix(typ) != "" ||
		typ == "mcp_approval_response" ||
		typ == "compaction" ||
		typ == "compaction_summary"
}

func scanReasoningItem(
	it gjson.Result,
	typ, role string,
	userID, apiKeyID int64,
	stepHasEncrypted *bool,
	satisfiedCallIDs *map[string]bool,
	missingCallIDs, missingMsgHashes *[]string,
) {
	switch {
	case typ == "reasoning":
		if codexprim.IsValidOpenAIFernet(strings.TrimSpace(it.Get("encrypted_content").Str)) {
			*stepHasEncrypted = true
		}
	case (typ == "" || typ == "message") && strings.EqualFold(role, "assistant"):
		if !*stepHasEncrypted {
			if mhash, ok := codexprim.AssistantContentHash(it.Get("content")); ok {
				*missingMsgHashes = append(*missingMsgHashes, mhash)
			}
		}
		*stepHasEncrypted = false
	case typ == "function_call" || typ == "custom_tool_call":
		recordCallReasoningScan(canonicalizeInboundCallID(userID, apiKeyID, it.Get("call_id").Str), *stepHasEncrypted, satisfiedCallIDs, missingCallIDs)
	case typ == "function_call_output" || typ == "custom_tool_call_output":
		if cid := canonicalizeInboundCallID(userID, apiKeyID, it.Get("call_id").Str); cid != "" && !(*satisfiedCallIDs)[cid] && !slices.Contains(*missingCallIDs, cid) {
			*missingCallIDs = append(*missingCallIDs, cid)
		}
		*stepHasEncrypted = false
	default:
		*stepHasEncrypted = false
	}
}

func recordCallReasoningScan(cid string, stepHasEncrypted bool, satisfiedCallIDs *map[string]bool, missingCallIDs *[]string) {
	if cid == "" {
		return
	}
	if stepHasEncrypted {
		if *satisfiedCallIDs == nil {
			*satisfiedCallIDs = make(map[string]bool, 4)
		}
		(*satisfiedCallIDs)[cid] = true
		return
	}
	if !slices.Contains(*missingCallIDs, cid) {
		*missingCallIDs = append(*missingCallIDs, cid)
	}
}
