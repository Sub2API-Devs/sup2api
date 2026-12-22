package wiredisguise

import (
	"cmp"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

// InspectOptions configures single-pass inbound request inspection.
type InspectOptions struct {
	ClientProtocol     string
	SessionFingerprint string
	RequestID          string
	UserID             int64
	ApiKeyID           int64
	ModelOverride      string
	WebSocket          bool
	EmulateClient      bool
	NowMs              int64
}

// ObservedToolOutput aliases the shared single-pass tool output record.
type ObservedToolOutput = codexprim.ObservedToolOutput

// InboundModelSpec holds model profile and Responses Lite capability facts.
type InboundModelSpec struct {
	BodyDigest               string
	Model                    string
	Profile                  ModelProfile
	ReasoningEffort          string
	ReasoningSummary         string
	ServiceTier              string
	CanonicalToolChoice      string
	ExplicitResponsesLiteOff bool
	InferredResponsesLite    bool
	ResponsesLiteCandidate   bool
}

// InboundMetaSpec holds turn-metadata classification facts.
type InboundMetaSpec struct {
	IsGuardian           bool
	MemgenRequest        bool
	RequestKind          string
	ThreadSource         string
	Subagent             string
	HistoryInit          string
	HasCodexTurnMetadata bool
	IsMemoryKind         bool
}

// InboundClientSpec holds client session, thread, turn, and lineage identifiers.
type InboundClientSpec struct {
	ClientPCK              string
	ExternalSessKey        string
	AnchorSeed             string
	ActiveTurnSeed         string
	ActiveTurnIdx          int
	HasActiveUserTurn      bool
	RawClientThreadUUID    string
	RawClientParentUUID    string
	RawClientForkedUUID    string
	ClientOwnerKey         string
	ClientInst             string
	ClientThr              string
	ClientSess             string
	ClientTurn             string
	ClientTurnFromHeaderTM bool
	ClientWin              string
	ClientCtxWin           string
	RawParentThread        string
	RawParentTurn          string
	RawRootTurn            string
	TurnStartedMs          int64
	TMWindowNum            int
	HasTMWindowNum         bool
	PreviousResponseID     string
}

// InboundFlags holds transport and emulation execution flags.
type InboundFlags struct {
	WebSocket          bool
	IsPrewarm          bool
	IsProbe            bool
	IsToolContinuation bool
	PreferBorrow       bool
	EmulateClient      bool
	PopulateDefaults   bool
}

// InboundInputSpec holds single-pass input array scan results.
type InboundInputSpec struct {
	HasInputFile               bool
	HasAdditionalTools         bool
	UserTurnDigests            []string
	PresentReasoningEncHashes  []string
	ToolOutputs                []ObservedToolOutput
	HasMissingReasoningTargets bool
	MissingReasoningCallIDs    []string
	MissingReasoningMsgHashes  []string
}

// InboundEnvelope holds all immutable request facts extracted from one gjson parse of rawBody.
type InboundEnvelope struct {
	InboundModelSpec
	InboundMetaSpec
	InboundClientSpec
	InboundFlags
	InboundInputSpec
}

// InspectInbound parses rawBody ONCE and extracts all immutable model, control,
// correlation, continuation, tool-output, and reasoning-target facts.
func InspectInbound(rawBody []byte, inboundHeaders map[string]string, opts InspectOptions) (InboundEnvelope, error) {
	if len(rawBody) == 0 || !gjson.ValidBytes(rawBody) {
		return InboundEnvelope{}, status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	root := parseBytesReadOnly(rawBody)
	if !root.IsObject() {
		return InboundEnvelope{}, status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}

	ws := opts.WebSocket
	prewarm := ws && root.Get("generate").Type == gjson.False
	isProbe := strings.HasPrefix(strings.TrimSpace(opts.SessionFingerprint), "probe-") ||
		(opts.UserID == 0 && opts.ApiKeyID == 0 && strings.HasPrefix(strings.TrimSpace(opts.RequestID), "probe-"))

	cm := root.Get("client_metadata")
	tm, tmFromHeader, hasCodexTM := parseInboundTurnMetadata(cm, inboundHeaders)
	rawReqKind := strings.TrimSpace(tm.Get("request_kind").Str)
	if tmFromHeader && !prewarm && strings.EqualFold(rawReqKind, "prewarm") {
		rawReqKind = ""
	}

	scan := scanInboundInputSinglePass(rawBody, root)
	isMemgen := isMemgenTurnRequest(root, inboundHeaders, tm)
	populateDefaults := opts.EmulateClient && shouldCompleteConversationalDefaults(root, inboundHeaders, opts.ClientProtocol, scan.hasTurnInput, isMemgen)

	subagent := NormalizeSubagentHeader(firstNonEmpty(cm.Get("x-openai-subagent").Str, inboundHeader(inboundHeaders, "x-openai-subagent")))
	isGuardian := detectGuardian(cm, tm, inboundHeaders, subagent)
	bodyDigest := bodyDigestSeed(rawBody)

	clientSpec, subagent := inspectClientCorrelation(root, cm, tm, tmFromHeader, inboundHeaders, opts, scan, bodyDigest, subagent)
	reqKind := resolvePreliminaryRequestKind(prewarm, isMemgen, rawReqKind)
	threadSrc := resolvePreliminaryThreadSource(tm, rawReqKind, subagent, clientSpec.RawParentThread, isGuardian)
	historyInit := "new"
	if hi, ok := NormalizeHistoryInitialization(tm.Get("history_initialization").Str); ok {
		historyInit = hi
	}
	modelSpec := inspectModelAndControls(root, inboundHeaders, opts, scan, bodyDigest, hasCodexTM, isGuardian, populateDefaults)

	return InboundEnvelope{
		InboundModelSpec: modelSpec,
		InboundMetaSpec: InboundMetaSpec{
			IsGuardian:           isGuardian,
			MemgenRequest:        isMemgenHeaderFlag(cm, inboundHeaders, reqKind, subagent),
			RequestKind:          reqKind,
			ThreadSource:         threadSrc,
			Subagent:             subagent,
			HistoryInit:          historyInit,
			HasCodexTurnMetadata: hasCodexTM,
			IsMemoryKind:         strings.EqualFold(strings.TrimSpace(tm.Get("request_kind").Str), "memory"),
		},
		InboundClientSpec: clientSpec,
		InboundFlags: InboundFlags{
			WebSocket:          ws,
			IsPrewarm:          prewarm,
			IsProbe:            isProbe,
			IsToolContinuation: scan.isToolContinuation,
			PreferBorrow:       isAuxiliaryHelperCall(opts.ClientProtocol, clientSpec.ExternalSessKey, root, inboundHeaders, rawReqKind, threadSrc),
			EmulateClient:      opts.EmulateClient,
			PopulateDefaults:   populateDefaults,
		},
		InboundInputSpec: InboundInputSpec{
			HasInputFile:               scan.hasInputFile,
			HasAdditionalTools:         scan.hasAdditionalTools,
			UserTurnDigests:            scan.userTurnDigests,
			PresentReasoningEncHashes:  scan.presentEncHashes,
			ToolOutputs:                scan.toolOutputs,
			HasMissingReasoningTargets: len(scan.missingCallIDs) > 0 || len(scan.missingMsgHashes) > 0,
			MissingReasoningCallIDs:    scan.missingCallIDs,
			MissingReasoningMsgHashes:  scan.missingMsgHashes,
		},
	}, nil
}

func isMemgenHeaderFlag(cm gjson.Result, inboundHeaders map[string]string, reqKind, subagent string) bool {
	if reqKind == "memory" {
		return false
	}
	return strings.EqualFold(subagent, "memory_consolidation") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-memgen-request"), "true") ||
		strings.EqualFold(strings.TrimSpace(cm.Get("x-openai-memgen-request").Str), "true")
}

func inspectModelAndControls(
	root gjson.Result,
	inboundHeaders map[string]string,
	opts InspectOptions,
	scan singlePassInputScan,
	bodyDigest string,
	hasCodexTM, isGuardian, populateDefaults bool,
) InboundModelSpec {
	model := cmp.Or(strings.TrimSpace(opts.ModelOverride), strings.TrimSpace(root.Get("model").Str))
	profile := ModelProfileFor(model)
	effort, summary := inspectPreliminaryReasoning(root, profile, populateDefaults, hasCodexTM)
	var serviceTier string
	if st := root.Get("service_tier"); st.Type == gjson.String && !isGuardian {
		serviceTier = NormalizeServiceTierValue(st.Str, profile)
	}
	_, canonicalTC := NormalizeToolChoiceSpec(root.Get("tool_choice"))
	explicitLiteOff := explicitResponsesLiteDisabled(root, inboundHeaders)
	inferredLite := !explicitLiteOff && ((root.Get("reasoning").IsObject() && strings.EqualFold(strings.TrimSpace(root.Get("reasoning.context").Str), "all_turns")) ||
		scan.hasAdditionalTools)
	explicitLiteOn := !explicitLiteOff && explicitResponsesLiteEnabled(root, inboundHeaders)
	rliteCand := !explicitLiteOff && (inferredLite || explicitLiteOn ||
		(populateDefaults && canAutoEnableRLitePreScanned(root.Get("tools"), canonicalTC, scan.hasInputFile, profile)))

	return InboundModelSpec{
		BodyDigest:               bodyDigest,
		Model:                    model,
		Profile:                  profile,
		ReasoningEffort:          effort,
		ReasoningSummary:         summary,
		ServiceTier:              serviceTier,
		CanonicalToolChoice:      canonicalTC,
		ExplicitResponsesLiteOff: explicitLiteOff,
		InferredResponsesLite:    inferredLite,
		ResponsesLiteCandidate:   rliteCand,
	}
}

func inspectClientCorrelation(
	root, cm, tm gjson.Result,
	tmFromHeader bool,
	inboundHeaders map[string]string,
	opts InspectOptions,
	scan singlePassInputScan,
	bodyDigest, subagent string,
) (InboundClientSpec, string) {
	hdrThr := inboundHeader(inboundHeaders, "thread-id")
	hdrSess := inboundHeader(inboundHeaders, "session-id")
	clientPCK := strings.TrimSpace(root.Get("prompt_cache_key").Str)
	clientSess := firstNonEmpty(cm.Get("session_id").Str, tm.Get("session_id").Str)
	if clientSess == "" && (clientPCK == "" || hdrThr != "") {
		clientSess = hdrSess
	}
	clientThr := firstNonEmpty(cm.Get("thread_id").Str, tm.Get("thread_id").Str, hdrThr)
	clientWin := firstNonEmpty(cm.Get("x-codex-window-id").Str, tm.Get("window_id").Str, inboundHeader(inboundHeaders, "x-codex-window-id"))
	if clientThr == "" && clientSess == "" {
		if winLHS, _, ok := ParseClientWindowID(clientWin); ok {
			if _, validV7 := CanonicalUUIDv7At(winLHS, opts.NowMs); validV7 {
				clientThr = winLHS
			}
		}
	}
	cmTurn := strings.TrimSpace(cm.Get("turn_id").Str)
	clientTurn := firstNonEmpty(cmTurn, tm.Get("turn_id").Str)
	turnFromHdrTM := cmTurn == "" && tmFromHeader && clientTurn != ""

	var externalSessKey, anchorSeed string
	if clientThr == "" && clientSess == "" {
		if clientPCK == "" {
			externalSessKey = extractExternalClientSessionKey(root, inboundHeaders, opts.SessionFingerprint)
			if externalSessKey == "" {
				anchorSeed = scan.anchorSeed
			}
		} else {
			externalSessKey = extractClaudeExplicitSessionKey(root, inboundHeaders)
		}
	}
	rawParentThread := firstNonEmpty(cm.Get("x-codex-parent-thread-id").Str, tm.Get("parent_thread_id").Str, inboundHeader(inboundHeaders, "x-codex-parent-thread-id"))
	externalSessKey, rawParentThread, subagent = applyClaudeSubagentCorrelation(
		root, inboundHeaders, scan.anchorSeed, bodyDigest, externalSessKey, rawParentThread, subagent,
	)

	rawClientThrUUID, rawParentUUID, rawForkedUUID, clientOwnerKey := resolveClientOwnerAndLineageUUIDs(
		tm, externalSessKey, clientThr, clientSess, clientPCK, rawParentThread, opts.NowMs,
	)

	activeIdx, activeSeed := 0, ""
	if clientTurn == "" {
		activeIdx, activeSeed = scan.activeTurnIdx, scan.activeTurnSeed
	}
	var prevRespID string
	if pr := root.Get("previous_response_id"); pr.Type == gjson.String {
		prevRespID = strings.TrimSpace(pr.Str)
	}
	turnStartedMs, tmWinNum, hasTMWin := extractTurnMetaNumbers(tm, opts.NowMs)

	return InboundClientSpec{
		ClientPCK:              clientPCK,
		ExternalSessKey:        externalSessKey,
		AnchorSeed:             anchorSeed,
		ActiveTurnSeed:         activeSeed,
		ActiveTurnIdx:          activeIdx,
		HasActiveUserTurn:      scan.activeTurnSeed != "",
		RawClientThreadUUID:    rawClientThrUUID,
		RawClientParentUUID:    rawParentUUID,
		RawClientForkedUUID:    rawForkedUUID,
		ClientOwnerKey:         clientOwnerKey,
		ClientInst:             firstNonEmpty(cm.Get("x-codex-installation-id").Str, tm.Get("installation_id").Str),
		ClientThr:              clientThr,
		ClientSess:             clientSess,
		ClientTurn:             clientTurn,
		ClientTurnFromHeaderTM: turnFromHdrTM,
		ClientWin:              clientWin,
		ClientCtxWin:           strings.TrimSpace(tm.Get("context_window_id").Str),
		RawParentThread:        rawParentThread,
		RawParentTurn:          firstNonEmpty(cm.Get("parent_turn_id").Str, tm.Get("parent_turn_id").Str),
		RawRootTurn:            firstNonEmpty(cm.Get("root_turn_id").Str, tm.Get("root_turn_id").Str),
		TurnStartedMs:          turnStartedMs,
		TMWindowNum:            tmWinNum,
		HasTMWindowNum:         hasTMWin,
		PreviousResponseID:     prevRespID,
	}, subagent
}
