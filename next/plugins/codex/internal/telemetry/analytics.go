package telemetry

import (
	"cmp"
	"encoding/json"
	"strings"
)

const (
	EventThreadInitialized = "codex_thread_initialized"
	EventTurn              = "codex_turn_event"
	EventWebSearch         = "codex_web_search_event"
	EventImageGeneration   = "codex_image_generation_event"
	EventCompaction        = "codex_compaction_event"
)

// TrackEventsRequest is the wire payload of POST /backend-api/codex/analytics-events/events.
type TrackEventsRequest struct {
	Events []TrackEventEnvelope `json:"events"`
}

// TrackEventEnvelope wraps one typed analytics event.
type TrackEventEnvelope struct {
	EventType   string `json:"event_type"`
	EventParams any    `json:"event_params"`
}

// AppServerClientMetadata matches CodexAppServerClientMetadata in codex-rs/analytics/src/events.rs.
type AppServerClientMetadata struct {
	ProductClientID        string  `json:"product_client_id"`
	ClientName             *string `json:"client_name"`
	ClientVersion          *string `json:"client_version"`
	RPCTransport           string  `json:"rpc_transport"`
	ExperimentalAPIEnabled *bool   `json:"experimental_api_enabled"`
}

// RuntimeMetadata matches CodexRuntimeMetadata in codex-rs/analytics/src/events.rs.
type RuntimeMetadata struct {
	CodexRsVersion   string `json:"codex_rs_version"`
	RuntimeOS        string `json:"runtime_os"`
	RuntimeOSVersion string `json:"runtime_os_version"`
	RuntimeArch      string `json:"runtime_arch"`
}

// ImagePreparationMetadata matches codex-rs/analytics/src/facts.rs.
type ImagePreparationMetadata struct {
	MessageRole     *string `json:"message_role"`
	ItemID          *string `json:"item_id"`
	EffectiveDetail string  `json:"effective_detail"`
	SourceWidth     uint32  `json:"source_width"`
	SourceHeight    uint32  `json:"source_height"`
	PreparedWidth   uint32  `json:"prepared_width"`
	PreparedHeight  uint32  `json:"prepared_height"`
}

// ThreadInitializedEventParams matches ThreadInitializedEventParams in
// codex-rs/analytics/src/events.rs (rust-v0.179.0).
// Every nullable Option omits "omitempty" so unset fields serialize as JSON null.
type ThreadInitializedEventParams struct {
	ThreadID           string                  `json:"thread_id"`
	SessionID          string                  `json:"session_id"`
	AppServerClient    AppServerClientMetadata `json:"app_server_client"`
	Runtime            RuntimeMetadata         `json:"runtime"`
	Model              string                  `json:"model"`
	Ephemeral          bool                    `json:"ephemeral"`
	IsWorktree         *bool                   `json:"is_worktree"`
	ThreadSource       *string                 `json:"thread_source"`
	InitializationMode string                  `json:"initialization_mode"`
	SubagentSource     *string                 `json:"subagent_source"`
	ParentThreadID     *string                 `json:"parent_thread_id"`
	ForkedFromThreadID *string                 `json:"forked_from_thread_id"`
	CreatedAt          uint64                  `json:"created_at"` // Unix seconds
}

// CodexTurnEventParams matches CodexTurnEventParams in codex-rs/analytics/src/events.rs
// (rust-v0.179.0) with all 14 critical_path_* fields flattened at the top level,
// 8 tool counts, 6 token counts, and Unix-second started_at / completed_at.
// Explicitly excludes 0.180-alpha fields (windows_mxc_opt_out, granular_approval_config).
type CodexTurnEventParams struct {
	// Flattened CriticalPathEventParams (14 fields; incomplete_reasons uses skip_serializing_if Vec::is_empty).
	CriticalPathStatus                     string   `json:"critical_path_status"`
	CriticalPathDurationMs                 *uint64  `json:"critical_path_duration_ms"`
	CriticalPathInferenceMs                *uint64  `json:"critical_path_inference_ms"`
	CriticalPathSamplingMs                 *uint64  `json:"critical_path_sampling_ms"`
	CriticalPathSamplingEngineTTFTMs       *uint64  `json:"critical_path_sampling_engine_ttft_ms"`
	CriticalPathSamplingEngineGenerationMs *uint64  `json:"critical_path_sampling_engine_generation_ms"`
	CriticalPathCompactionMs               *uint64  `json:"critical_path_compaction_ms"`
	CriticalPathAutoReviewMs               *uint64  `json:"critical_path_auto_review_ms"`
	CriticalPathAutoReviewOverheadMs       *uint64  `json:"critical_path_auto_review_overhead_ms"`
	CriticalPathUserWaitMs                 *uint64  `json:"critical_path_user_wait_ms"`
	CriticalPathToolsMs                    *uint64  `json:"critical_path_tools_ms"`
	CriticalPathOverheadMs                 *uint64  `json:"critical_path_overhead_ms"`
	CriticalPathUnknownMs                  *uint64  `json:"critical_path_unknown_ms"`
	CriticalPathIncompleteReasons          []string `json:"critical_path_incomplete_reasons,omitempty"`

	ThreadID                    string                     `json:"thread_id"`
	SessionID                   string                     `json:"session_id"`
	TurnID                      string                     `json:"turn_id"`
	ActivePluginIDsAtTurnStart  *[]string                  `json:"active_plugin_ids_at_turn_start"`
	VoiceSessionID              *string                    `json:"voice_session_id"`
	RootTurnID                  *string                    `json:"root_turn_id"`
	TurnTrigger                 *string                    `json:"turn_trigger"`
	CodexTurnSource             *string                    `json:"codex_turn_source"`
	SubmissionType              *string                    `json:"submission_type"`
	AppServerClient             AppServerClientMetadata    `json:"app_server_client"`
	Runtime                     RuntimeMetadata            `json:"runtime"`
	Ephemeral                   bool                       `json:"ephemeral"`
	ThreadSource                *string                    `json:"thread_source"`
	InitializationMode          string                     `json:"initialization_mode"`
	SubagentSource              *string                    `json:"subagent_source"`
	ParentThreadID              *string                    `json:"parent_thread_id"`
	Model                       *string                    `json:"model"`
	ModelProvider               string                     `json:"model_provider"`
	SandboxPolicy               *string                    `json:"sandbox_policy"`
	ReasoningEffort             *string                    `json:"reasoning_effort"`
	ReasoningSummary            *string                    `json:"reasoning_summary"`
	ServiceTier                 string                     `json:"service_tier"`
	ApprovalPolicy              string                     `json:"approval_policy"`
	ApprovalsReviewer           string                     `json:"approvals_reviewer"`
	GuardianV2Enabled           bool                       `json:"guardian_v2_enabled"`
	MultiAgentVersion           string                     `json:"multi_agent_version"`
	SandboxNetworkAccess        bool                       `json:"sandbox_network_access"`
	CollaborationMode           *string                    `json:"collaboration_mode"`
	Personality                 *string                    `json:"personality"`
	WorkspaceKind               *string                    `json:"workspace_kind"`
	NumInputImages              int                        `json:"num_input_images"`
	ImagePreparations           []ImagePreparationMetadata `json:"image_preparations"`
	IsFirstTurn                 bool                       `json:"is_first_turn"`
	Status                      *string                    `json:"status"`
	ExplicitClientInterruptAtMs *uint64                    `json:"explicit_client_interrupt_requested_at_ms"`
	TurnError                   any                        `json:"turn_error"`
	CodexErrorKind              *string                    `json:"codex_error_kind"`
	CodexErrorSubreason         *string                    `json:"codex_error_subreason"`
	CodexErrorHTTPStatusCode    *int                       `json:"codex_error_http_status_code"`
	UsageLimitWindowMinutes     *int                       `json:"usage_limit_window_minutes"`
	SteerCount                  *int                       `json:"steer_count"`
	UsedDictation               *bool                      `json:"used_dictation,omitempty"`

	// 8 tool call count fields
	TotalToolCallCount    *int `json:"total_tool_call_count"`
	ShellCommandCount     *int `json:"shell_command_count"`
	FileChangeCount       *int `json:"file_change_count"`
	MCPToolCallCount      *int `json:"mcp_tool_call_count"`
	DynamicToolCallCount  *int `json:"dynamic_tool_call_count"`
	SubagentToolCallCount *int `json:"subagent_tool_call_count"`
	WebSearchCount        *int `json:"web_search_count"`
	ImageGenerationCount  *int `json:"image_generation_count"`

	// 6 token count fields
	InputTokens           *int64 `json:"input_tokens"`
	CachedInputTokens     *int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens *int64 `json:"cache_write_input_tokens"`
	OutputTokens          *int64 `json:"output_tokens"`
	ReasoningOutputTokens *int64 `json:"reasoning_output_tokens"`
	TotalTokens           *int64 `json:"total_tokens"`

	// Sampling & turn timing fields (started_at / completed_at are Unix seconds)
	BeforeFirstSamplingMs     uint64  `json:"before_first_sampling_ms"`
	SamplingMs                uint64  `json:"sampling_ms"`
	CompactionMs              uint64  `json:"compaction_ms"`
	BetweenSamplingOverheadMs uint64  `json:"between_sampling_overhead_ms"`
	ToolBlockingMs            uint64  `json:"tool_blocking_ms"`
	AfterLastSamplingMs       uint64  `json:"after_last_sampling_ms"`
	SamplingRequestCount      uint32  `json:"sampling_request_count"`
	SamplingRetryCount        uint32  `json:"sampling_retry_count"`
	ToolsChangeCount          uint32  `json:"tools_change_count"`
	DurationMs                *uint64 `json:"duration_ms"`
	StartedAt                 *uint64 `json:"started_at"`
	CompletedAt               *uint64 `json:"completed_at"`
}

// CodexToolItemEventBase matches the 28-field flattened base struct in
// codex-rs/analytics/src/events.rs:745-781 (started_at_ms / completed_at_ms in ms).
type CodexToolItemEventBase struct {
	TurnTrigger                    *string                 `json:"turn_trigger,omitempty"`
	ThreadID                       string                  `json:"thread_id"`
	SessionID                      string                  `json:"session_id"`
	TurnID                         string                  `json:"turn_id"`
	RootTurnID                     *string                 `json:"root_turn_id"`
	ItemID                         string                  `json:"item_id"`
	CellID                         *string                 `json:"cell_id"`
	ParentCallID                   *string                 `json:"parent_call_id"`
	OriginatingResponseID          *string                 `json:"originating_response_id"`
	SubsequentResponseID           *string                 `json:"subsequent_response_id"`
	AppServerClient                AppServerClientMetadata `json:"app_server_client"`
	Runtime                        RuntimeMetadata         `json:"runtime"`
	ThreadSource                   *string                 `json:"thread_source"`
	SubagentSource                 *string                 `json:"subagent_source"`
	ParentThreadID                 *string                 `json:"parent_thread_id"`
	ToolName                       string                  `json:"tool_name"`
	ToolEventType                  *string                 `json:"tool_event_type"`
	StartedAtMs                    uint64                  `json:"started_at_ms"`
	CompletedAtMs                  uint64                  `json:"completed_at_ms"`
	DurationMs                     *uint64                 `json:"duration_ms"`
	ExecutionDurationMs            *uint64                 `json:"execution_duration_ms"`
	ReviewCount                    uint64                  `json:"review_count"`
	GuardianReviewCount            uint64                  `json:"guardian_review_count"`
	UserReviewCount                uint64                  `json:"user_review_count"`
	FinalApprovalOutcome           string                  `json:"final_approval_outcome"`
	TerminalStatus                 string                  `json:"terminal_status"`
	FailureKind                    *string                 `json:"failure_kind"`
	RequestedAdditionalPermissions bool                    `json:"requested_additional_permissions"`
	RequestedNetworkAccess         bool                    `json:"requested_network_access"`
}

// CodexWebSearchEventParams matches codex-rs/analytics/src/events.rs:1037-1043.
type CodexWebSearchEventParams struct {
	CodexToolItemEventBase
	WebSearchAction *string `json:"web_search_action"`
	QueryPresent    bool    `json:"query_present"`
	QueryCount      *uint64 `json:"query_count"`
}

// CodexImageGenerationEventParams matches codex-rs/analytics/src/events.rs:1052-1060.
type CodexImageGenerationEventParams struct {
	CodexToolItemEventBase
	RevisedPromptPresent  bool    `json:"revised_prompt_present"`
	SavedPathPresent      bool    `json:"saved_path_present"`
	TransparentBackground *bool   `json:"transparent_background"`
	ImagegenRequestID     *string `json:"imagegen_request_id"`
	GenerationID          *string `json:"generation_id"`
}

// CodexCompactionEventParams matches codex-rs/analytics/src/events.rs:1123-1151
// (started_at / completed_at are Unix seconds).
type CodexCompactionEventParams struct {
	ThreadID                  string                  `json:"thread_id"`
	SessionID                 string                  `json:"session_id"`
	TurnID                    string                  `json:"turn_id"`
	AppServerClient           AppServerClientMetadata `json:"app_server_client"`
	Runtime                   RuntimeMetadata         `json:"runtime"`
	ThreadSource              *string                 `json:"thread_source"`
	SubagentSource            *string                 `json:"subagent_source"`
	ParentThreadID            *string                 `json:"parent_thread_id"`
	Trigger                   string                  `json:"trigger"`
	Reason                    string                  `json:"reason"`
	Implementation            string                  `json:"implementation"`
	Phase                     string                  `json:"phase"`
	Strategy                  string                  `json:"strategy"`
	Status                    string                  `json:"status"`
	VoiceSessionID            *string                 `json:"voice_session_id"`
	CodexErrorKind            *string                 `json:"codex_error_kind"`
	CodexErrorHTTPStatusCode  *int                    `json:"codex_error_http_status_code"`
	UsageLimitWindowMinutes   *int                    `json:"usage_limit_window_minutes"`
	ActiveContextTokensBefore int64                   `json:"active_context_tokens_before"`
	ActiveContextTokensAfter  int64                   `json:"active_context_tokens_after"`
	RetainedImageCount        *int                    `json:"retained_image_count"`
	CompactionSummaryTokens   *int64                  `json:"compaction_summary_tokens"`
	CachedInputTokens         *int64                  `json:"cached_input_tokens"`
	CacheWriteInputTokens     *int64                  `json:"cache_write_input_tokens"`
	StartedAt                 uint64                  `json:"started_at"`   // Unix seconds
	CompletedAt               uint64                  `json:"completed_at"` // Unix seconds
	DurationMs                *uint64                 `json:"duration_ms"`
}

func buildAppServerClientMeta(p Persona, omitExperimental bool) AppServerClientMetadata {
	orig := cmp.Or(p.Originator, DefaultOriginator)
	clientName := cmp.Or(p.ClientName, orig)
	clientVer := cmp.Or(p.ClientVersion, p.AppVersion, DefaultOfficialVersion)
	rpcTransport := cmp.Or(p.RPCTransport, resolveRPCTransport(orig, clientName))
	var expPtr *bool
	if omitExperimental {
		// Subagent thread startup (`subagent_thread_started_event_request` in
		// codex-rs/analytics/src/events.rs:1666-1673) always runs in-process.
		rpcTransport = "in_process"
	} else {
		exp := true
		expPtr = &exp
	}
	return AppServerClientMetadata{
		ProductClientID:        orig,
		ClientName:             &clientName,
		ClientVersion:          &clientVer,
		RPCTransport:           rpcTransport,
		ExperimentalAPIEnabled: expPtr,
	}
}

func buildRuntimeMeta(p Persona) RuntimeMetadata {
	return RuntimeMetadata{
		CodexRsVersion:   cmp.Or(p.AppVersion, DefaultOfficialVersion),
		RuntimeOS:        cmp.Or(p.RuntimeOS, "linux"),
		RuntimeOSVersion: cmp.Or(p.OSVersion, "Unknown"),
		RuntimeArch:      p.RuntimeArch(),
	}
}

func subagentAnalyticsSourceName(subagent string) string {
	s := strings.ToLower(strings.TrimSpace(subagent))
	switch s {
	case "", "collab_spawn", "thread_spawn":
		return "thread_spawn"
	case "review", "compact", "memory_consolidation", "guardian":
		return s
	default:
		return s
	}
}

func normalizeThreadSource(raw, subagent string, isSubagent bool) (threadSource *string, subagentSource *string) {
	ts := strings.ToLower(strings.TrimSpace(raw))
	sub := strings.ToLower(strings.TrimSpace(subagent))
	if sub == "guardian" && (ts == "" || ts == "user" || ts == "subagent") {
		ts = "guardian_review"
	} else if sub == "memory_consolidation" && (ts == "" || ts == "user") {
		ts = "memory_consolidation"
	} else if ts == "" {
		if isSubagent || sub != "" {
			ts = "subagent"
		} else {
			ts = "user"
		}
	}
	threadSource = &ts
	if isSubagent || sub != "" || ts == "subagent" || ts == "guardian_review" {
		if ts == "memory_consolidation" && !isSubagent {
			return threadSource, nil
		}
		mapped := subagentAnalyticsSourceName(sub)
		subagentSource = &mapped
	}
	return threadSource, subagentSource
}

// BuildThreadInitializedPayload serializes a single codex_thread_initialized TrackEventsRequest.
func BuildThreadInitializedPayload(
	p Persona,
	threadID, sessionID, model, rawThreadSource, parentThreadID, subagent string,
	isSubagent bool,
	createdAtSec uint64,
) ([]byte, error) {
	effSub := isSubagent || strings.TrimSpace(subagent) != ""
	threadSrc, subSrc := normalizeThreadSource(rawThreadSource, subagent, effSub)
	var isWorktreePtr *bool
	if !effSub {
		isWorktree := false
		isWorktreePtr = &isWorktree
	}
	var parentPtr *string
	if pt := strings.TrimSpace(parentThreadID); pt != "" {
		parentPtr = &pt
	}
	ev := TrackEventEnvelope{
		EventType: EventThreadInitialized,
		EventParams: ThreadInitializedEventParams{
			ThreadID:           threadID,
			SessionID:          cmp.Or(sessionID, threadID),
			AppServerClient:    buildAppServerClientMeta(p, effSub),
			Runtime:            buildRuntimeMeta(p),
			Model:              cmp.Or(strings.TrimSpace(model), "gpt-5"),
			Ephemeral:          false,
			IsWorktree:         isWorktreePtr,
			ThreadSource:       threadSrc,
			InitializationMode: "new",
			SubagentSource:     subSrc,
			ParentThreadID:     parentPtr,
			ForkedFromThreadID: nil,
			CreatedAt:          createdAtSec,
		},
	}
	return json.Marshal(TrackEventsRequest{Events: []TrackEventEnvelope{ev}})
}

type turnAnalyticsContext struct {
	Persona              Persona
	ThreadID             string
	SessionID            string
	TurnID               string
	RootTurnID           string
	ParentThreadID       string
	Model                string
	ServiceTier          string
	Effort               string
	Summary              string
	ThreadSource         string
	RequestKind          string
	Subagent             string
	IsSubagent           bool
	IsFirstTurn          bool
	StartedAtMs          int64 // optional multi-step turn start ms (0 = completedAtMs - durMs)
	CompletedAtMs        int64
	SamplingRequestCount uint32 // optional multi-step sampling request count (0 = 1)
	SamplingMs           uint64 // optional accumulated sampling ms (0 = computed from obs)
	CompactionMs         uint64 // optional accumulated compaction ms
	OverheadMs           uint64 // optional accumulated overhead ms
	ToolBlockingMs       uint64 // optional accumulated client tool execution blocking ms
}

// BuildTurnEventsPayload builds the TrackEventsRequest for a completed non-prewarm turn,
// including codex_turn_event and any conditional codex_web_search_event,
// codex_image_generation_event, or codex_compaction_event.
func BuildTurnEventsPayload(tc turnAnalyticsContext, obs BridgeWireObservation) ([]byte, error) {
	effSub := tc.IsSubagent || strings.TrimSpace(tc.Subagent) != ""
	appClient := buildAppServerClientMeta(tc.Persona, false)
	rtMeta := buildRuntimeMeta(tc.Persona)
	threadSrc, subSrc := normalizeThreadSource(tc.ThreadSource, tc.Subagent, effSub)

	var parentPtr *string
	if pt := strings.TrimSpace(tc.ParentThreadID); pt != "" {
		parentPtr = &pt
	}
	rootTurn := cmp.Or(strings.TrimSpace(tc.RootTurnID), tc.TurnID)
	var rootPtr *string
	if rootTurn != "" {
		rootPtr = &rootTurn
	}
	var modelPtr *string
	if m := strings.TrimSpace(tc.Model); m != "" {
		modelPtr = &m
	}
	var effortPtr *string
	if ef := strings.TrimSpace(tc.Effort); ef != "" && ef != "none" {
		effortPtr = &ef
	}
	var summaryPtr *string
	if sm := strings.TrimSpace(tc.Summary); sm != "" && sm != "none" {
		summaryPtr = &sm
	}

	completedAtMs := tc.CompletedAtMs
	var durMs uint64
	var durPtr *uint64
	if tc.StartedAtMs > 0 && completedAtMs >= tc.StartedAtMs {
		durMs = uint64(completedAtMs - tc.StartedAtMs)
		durPtr = &durMs
	} else if obs.DurationMs != nil && *obs.DurationMs >= 0 {
		durMs = uint64(*obs.DurationMs)
		durPtr = &durMs
	}
	startedAtMs := tc.StartedAtMs
	if startedAtMs <= 0 {
		startedAtMs = completedAtMs - int64(durMs)
	}
	if startedAtMs < 0 {
		startedAtMs = completedAtMs
	}
	startedSec := uint64(max(startedAtMs/1000, 0))
	completedSec := uint64(max(completedAtMs/1000, 0))

	statusStr := resolveAnalyticsTurnStatus(obs)
	var httpStatusPtr *int
	var errKindPtr *string
	if obs.IsUpstreamFailure() {
		if obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus > 0 {
			code := *obs.HTTPErrorStatus
			httpStatusPtr = &code
		} else if obs.Status >= 400 {
			code := obs.Status
			httpStatusPtr = &code
		}
		errKind := classifyAnalyticsErrorKind(obs, httpStatusPtr)
		errKindPtr = &errKind
	}

	var ttftPtr, genPtr *uint64
	if obs.TTFTMs != nil && *obs.TTFTMs >= 0 {
		v := uint64(*obs.TTFTMs)
		ttftPtr = &v
		if durMs >= v {
			g := durMs - v
			genPtr = &g
		}
	}
	if obs.WSTiming != nil && obs.WSTiming.EngineServiceTTFTMs != nil && *obs.WSTiming.EngineServiceTTFTMs >= 0 {
		v := uint64(*obs.WSTiming.EngineServiceTTFTMs)
		ttftPtr = &v
		if durMs >= v {
			g := durMs - v
			genPtr = &g
		}
	}

	isCompaction := obs.CompactionCompleted || strings.EqualFold(obs.RequestKind, "compaction") || strings.EqualFold(obs.RequestKind, "compact")
	samplingReqCnt := cmp.Or(tc.SamplingRequestCount, uint32(1))
	toolBlockingMs := tc.ToolBlockingMs
	samplingMs := tc.SamplingMs
	compactionMs := tc.CompactionMs
	overheadMs := tc.OverheadMs
	if samplingMs == 0 && compactionMs == 0 {
		stepDur := durMs
		if obs.DurationMs != nil && *obs.DurationMs >= 0 {
			stepDur = uint64(*obs.DurationMs)
		}
		samplingMs = stepDur
		if obs.WSTiming != nil && obs.WSTiming.OverheadMs != nil && *obs.WSTiming.OverheadMs >= 0 {
			overheadMs = uint64(*obs.WSTiming.OverheadMs)
			if samplingMs > overheadMs {
				samplingMs -= overheadMs
			}
		}
		if isCompaction && !obs.CompactionCompleted {
			compactionMs = samplingMs
			samplingMs = 0
		}
	}

	cpStatus := "disabled"
	var cpDur, cpInf, cpSamp, cpComp, cpRev, cpWait, cpTools, cpOver, cpUnk *uint64
	if durPtr != nil {
		cpStatus = "complete"
		zero := uint64(0)
		inf := samplingMs + compactionMs
		toolsVal := toolBlockingMs
		cpDur = durPtr
		cpInf = &inf
		cpSamp = &samplingMs
		cpComp = &compactionMs
		cpRev = &zero
		cpWait = &zero
		cpTools = &toolsVal
		cpOver = &overheadMs
		cpUnk = &zero
	}

	var totalTools, shellCnt, fileCnt, mcpCnt, dynCnt, subCnt, webCnt, imgCnt int
	if obs.Tools != nil {
		totalTools = obs.Tools.Total
		shellCnt = obs.Tools.ShellCommand
		fileCnt = obs.Tools.FileChange
		mcpCnt = obs.Tools.MCPTool
		dynCnt = obs.Tools.DynamicTool
		subCnt = obs.Tools.SubagentTool
		webCnt = obs.Tools.WebSearch
		imgCnt = obs.Tools.ImageGeneration
	}

	var inTok, cachedTok, writeTok, outTok, rsTok, totTok *int64
	if obs.Usage != nil {
		u := *obs.Usage
		inTok = &u.InputTokens
		cachedTok = &u.CachedInputTokens
		writeTok = &u.CacheWriteInputTokens
		outTok = &u.OutputTokens
		rsTok = &u.ReasoningOutputTokens
		totTok = &u.TotalTokens
	}

	trigger := "user"
	turnSrc := "composer"
	sandboxPolicy := "workspace_write"
	collabMode := "default"
	var workspaceKindPtr *string
	if !tc.IsSubagent && !strings.EqualFold(tc.RequestKind, "thread_title") {
		wk := "projectless"
		workspaceKindPtr = &wk
	}
	multiAgentVer := multiAgentVersionForModel(tc.Model)
	steerZero := 0
	emptyPlugins := []string{}

	turnParams := CodexTurnEventParams{
		CriticalPathStatus:                     cpStatus,
		CriticalPathDurationMs:                 cpDur,
		CriticalPathInferenceMs:                cpInf,
		CriticalPathSamplingMs:                 cpSamp,
		CriticalPathSamplingEngineTTFTMs:       ttftPtr,
		CriticalPathSamplingEngineGenerationMs: genPtr,
		CriticalPathCompactionMs:               cpComp,
		CriticalPathAutoReviewMs:               cpRev,
		CriticalPathAutoReviewOverheadMs:       nil,
		CriticalPathUserWaitMs:                 cpWait,
		CriticalPathToolsMs:                    cpTools,
		CriticalPathOverheadMs:                 cpOver,
		CriticalPathUnknownMs:                  cpUnk,

		ThreadID:                    tc.ThreadID,
		SessionID:                   cmp.Or(tc.SessionID, tc.ThreadID),
		TurnID:                      tc.TurnID,
		ActivePluginIDsAtTurnStart:  &emptyPlugins,
		VoiceSessionID:              nil,
		RootTurnID:                  rootPtr,
		TurnTrigger:                 &trigger,
		CodexTurnSource:             &turnSrc,
		SubmissionType:              nil,
		AppServerClient:             appClient,
		Runtime:                     rtMeta,
		Ephemeral:                   false,
		ThreadSource:                threadSrc,
		InitializationMode:          "new",
		SubagentSource:              subSrc,
		ParentThreadID:              parentPtr,
		Model:                       modelPtr,
		ModelProvider:               "openai",
		SandboxPolicy:               &sandboxPolicy,
		ReasoningEffort:             effortPtr,
		ReasoningSummary:            summaryPtr,
		ServiceTier:                 cmp.Or(strings.TrimSpace(tc.ServiceTier), "default"),
		ApprovalPolicy:              "on-request",
		ApprovalsReviewer:           "user",
		GuardianV2Enabled:           false,
		MultiAgentVersion:           multiAgentVer,
		SandboxNetworkAccess:        false,
		CollaborationMode:           &collabMode,
		Personality:                 nil,
		WorkspaceKind:               workspaceKindPtr,
		NumInputImages:              0,
		ImagePreparations:           []ImagePreparationMetadata{},
		IsFirstTurn:                 tc.IsFirstTurn,
		Status:                      &statusStr,
		ExplicitClientInterruptAtMs: nil,
		TurnError:                   nil,
		CodexErrorKind:              errKindPtr,
		CodexErrorSubreason:         nil,
		CodexErrorHTTPStatusCode:    httpStatusPtr,
		UsageLimitWindowMinutes:     nil,
		SteerCount:                  &steerZero,

		TotalToolCallCount:    &totalTools,
		ShellCommandCount:     &shellCnt,
		FileChangeCount:       &fileCnt,
		MCPToolCallCount:      &mcpCnt,
		DynamicToolCallCount:  &dynCnt,
		SubagentToolCallCount: &subCnt,
		WebSearchCount:        &webCnt,
		ImageGenerationCount:  &imgCnt,

		InputTokens:           inTok,
		CachedInputTokens:     cachedTok,
		CacheWriteInputTokens: writeTok,
		OutputTokens:          outTok,
		ReasoningOutputTokens: rsTok,
		TotalTokens:           totTok,

		BeforeFirstSamplingMs:     0,
		SamplingMs:                samplingMs,
		CompactionMs:              compactionMs,
		BetweenSamplingOverheadMs: overheadMs,
		ToolBlockingMs:            toolBlockingMs,
		AfterLastSamplingMs:       0,
		SamplingRequestCount:      samplingReqCnt,
		SamplingRetryCount:        0,
		ToolsChangeCount:          0,
		DurationMs:                durPtr,
		StartedAt:                 &startedSec,
		CompletedAt:               &completedSec,
	}

	events := make([]TrackEventEnvelope, 0, 3)
	events = append(events, TrackEventEnvelope{
		EventType:   EventTurn,
		EventParams: turnParams,
	})

	var origRespPtr *string
	if rid := strings.TrimSpace(obs.ResponseID); rid != "" {
		origRespPtr = &rid
	}
	modelToolType := "model_tool_call"
	termStatus := "completed"
	var failKind *string
	if statusStr == "failed" {
		termStatus = "failed"
		fk := "tool_error"
		failKind = &fk
	}

	if obs.Tools != nil && obs.Tools.WebSearch > 0 {
		wsIDs := obs.WebSearchIDs
		if len(wsIDs) == 0 {
			wsIDs = []string{"ws_" + tc.TurnID}
		}
		action := "search"
		qCount := uint64(0)
		if obs.Tools.WebSearchQueryPresent {
			qCount = 1
		}
		for _, wsID := range wsIDs {
			events = append(events, TrackEventEnvelope{
				EventType: EventWebSearch,
				EventParams: CodexWebSearchEventParams{
					CodexToolItemEventBase: CodexToolItemEventBase{
						TurnTrigger:                    &trigger,
						ThreadID:                       tc.ThreadID,
						SessionID:                      cmp.Or(tc.SessionID, tc.ThreadID),
						TurnID:                         tc.TurnID,
						RootTurnID:                     rootPtr,
						ItemID:                         wsID,
						OriginatingResponseID:          origRespPtr,
						AppServerClient:                appClient,
						Runtime:                        rtMeta,
						ThreadSource:                   threadSrc,
						SubagentSource:                 subSrc,
						ParentThreadID:                 parentPtr,
						ToolName:                       "web_search",
						ToolEventType:                  &modelToolType,
						StartedAtMs:                    uint64(max(startedAtMs, 0)),
						CompletedAtMs:                  uint64(max(completedAtMs, 0)),
						DurationMs:                     durPtr,
						FinalApprovalOutcome:           "unknown",
						TerminalStatus:                 "completed",
						FailureKind:                    nil,
						RequestedAdditionalPermissions: false,
						RequestedNetworkAccess:         false,
					},
					WebSearchAction: &action,
					QueryPresent:    obs.Tools.WebSearchQueryPresent,
					QueryCount:      &qCount,
				},
			})
		}
	}

	if obs.Tools != nil && obs.Tools.ImageGeneration > 0 {
		igIDs := obs.ImageGenerationIDs
		if len(igIDs) == 0 {
			igIDs = []string{"ig_" + tc.TurnID}
		}
		for _, igID := range igIDs {
			events = append(events, TrackEventEnvelope{
				EventType: EventImageGeneration,
				EventParams: CodexImageGenerationEventParams{
					CodexToolItemEventBase: CodexToolItemEventBase{
						TurnTrigger:                    &trigger,
						ThreadID:                       tc.ThreadID,
						SessionID:                      cmp.Or(tc.SessionID, tc.ThreadID),
						TurnID:                         tc.TurnID,
						RootTurnID:                     rootPtr,
						ItemID:                         igID,
						OriginatingResponseID:          origRespPtr,
						AppServerClient:                appClient,
						Runtime:                        rtMeta,
						ThreadSource:                   threadSrc,
						SubagentSource:                 subSrc,
						ParentThreadID:                 parentPtr,
						ToolName:                       "image_generation",
						ToolEventType:                  &modelToolType,
						StartedAtMs:                    uint64(max(startedAtMs, 0)),
						CompletedAtMs:                  uint64(max(completedAtMs, 0)),
						DurationMs:                     durPtr,
						FinalApprovalOutcome:           "unknown",
						TerminalStatus:                 termStatus,
						FailureKind:                    failKind,
						RequestedAdditionalPermissions: false,
						RequestedNetworkAccess:         false,
					},
					RevisedPromptPresent: obs.Tools.ImageRevisedPromptPresent,
					SavedPathPresent:     false,
				},
			})
		}
	}

	if isCompaction {
		compStatus := "completed"
		if statusStr == "failed" {
			compStatus = "failed"
		}
		var beforeTok, afterTok int64
		if obs.Usage != nil {
			beforeTok = obs.Usage.InputTokens
			afterTok = obs.Usage.OutputTokens
		}
		events = append(events, TrackEventEnvelope{
			EventType: EventCompaction,
			EventParams: CodexCompactionEventParams{
				ThreadID:                  tc.ThreadID,
				SessionID:                 cmp.Or(tc.SessionID, tc.ThreadID),
				TurnID:                    tc.TurnID,
				AppServerClient:           appClient,
				Runtime:                   rtMeta,
				ThreadSource:              threadSrc,
				SubagentSource:            subSrc,
				ParentThreadID:            parentPtr,
				Trigger:                   "auto",
				Reason:                    "context_limit",
				Implementation:            "responses_compaction_v2",
				Phase:                     "mid_turn",
				Strategy:                  "memento",
				Status:                    compStatus,
				CodexErrorKind:            errKindPtr,
				CodexErrorHTTPStatusCode:  httpStatusPtr,
				ActiveContextTokensBefore: beforeTok,
				ActiveContextTokensAfter:  afterTok,
				CachedInputTokens:         cachedTok,
				CacheWriteInputTokens:     writeTok,
				StartedAt:                 startedSec,
				CompletedAt:               completedSec,
				DurationMs:                durPtr,
			},
		})
	}

	return json.Marshal(TrackEventsRequest{Events: events})
}

func multiAgentVersionForModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "gpt-5-codex" || m == "gpt-5.1-codex" || m == "gpt-5.1-codex-mini" || m == "codex-1p" {
		return "v1"
	}
	return "v2"
}

func resolveAnalyticsTurnStatus(obs BridgeWireObservation) string {
	switch strings.ToLower(strings.TrimSpace(obs.CompletedStatus)) {
	case "interrupted", "cancelled", "canceled":
		return "interrupted"
	case "failed":
		return "failed"
	}
	if obs.IsUpstreamFailure() {
		return "failed"
	}
	return "completed"
}

func classifyAnalyticsErrorKind(obs BridgeWireObservation, httpStatus *int) string {
	code := strings.ToLower(strings.TrimSpace(obs.ErrorCode))
	switch {
	case strings.Contains(code, "usage_limit") || strings.Contains(code, "quota"):
		return "usage_limit_reached"
	case httpStatus != nil && *httpStatus == 429:
		return "usage_limit_reached"
	case httpStatus != nil && (*httpStatus == 529 || *httpStatus >= 500):
		return "server_overloaded"
	case httpStatus != nil && (*httpStatus == 401 || *httpStatus == 403):
		return "unauthorized"
	default:
		return "unexpected_status"
	}
}
