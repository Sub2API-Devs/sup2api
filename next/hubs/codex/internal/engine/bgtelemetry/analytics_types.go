package bgtelemetry

const (
	EventThreadInitialized   = "codex_thread_initialized"
	EventTurn                = "codex_turn_event"
	EventDynamicToolCall     = "codex_dynamic_tool_call_event"
	EventControlToolCall     = "codex_control_tool_call_event"
	EventMCPToolCall         = "codex_mcp_tool_call_event"
	EventCommandExecution    = "codex_command_execution_event"
	EventFileChange          = "codex_file_change_event"
	EventCollabAgentToolCall = "codex_collab_agent_tool_call_event"
	EventWebSearch           = "codex_web_search_event"
	EventImageGeneration     = "codex_image_generation_event"
	EventCompaction          = "codex_compaction_event"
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

// ThreadInitializedEventParams matches ThreadInitializedEventParams in codex-rs 0.180.0.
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
	CreatedAt          uint64                  `json:"created_at"`
}

// TurnCriticalPathParams holds the 14 flattened critical_path_* fields of CodexTurnEventParams.
type TurnCriticalPathParams struct {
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
}

// TurnIdentityParams holds session, thread, client, runtime, and lineage fields of CodexTurnEventParams.
type TurnIdentityParams struct {
	ThreadID                   string                  `json:"thread_id"`
	SessionID                  string                  `json:"session_id"`
	TurnID                     string                  `json:"turn_id"`
	ActivePluginIDsAtTurnStart *[]string               `json:"active_plugin_ids_at_turn_start"`
	VoiceSessionID             *string                 `json:"voice_session_id"`
	RootTurnID                 *string                 `json:"root_turn_id"`
	TurnTrigger                *string                 `json:"turn_trigger"`
	CodexTurnSource            *string                 `json:"codex_turn_source"`
	SubmissionType             *string                 `json:"submission_type"`
	AppServerClient            AppServerClientMetadata `json:"app_server_client"`
	Runtime                    RuntimeMetadata         `json:"runtime"`
	Ephemeral                  bool                    `json:"ephemeral"`
	ThreadSource               *string                 `json:"thread_source"`
	InitializationMode         string                  `json:"initialization_mode"`
	SubagentSource             *string                 `json:"subagent_source"`
	ParentThreadID             *string                 `json:"parent_thread_id"`
}

// GranularApprovalConfig matches GranularApprovalConfig in codex-rs/protocol/src/protocol.rs:1193-1208.
type GranularApprovalConfig struct {
	SandboxApproval    bool `json:"sandbox_approval"`
	Rules              bool `json:"rules"`
	SkillApproval      bool `json:"skill_approval"`
	RequestPermissions bool `json:"request_permissions"`
	MCPElicitations    bool `json:"mcp_elicitations"`
}

// TurnConfigParams holds model, sandbox, approval, and input configuration fields of CodexTurnEventParams.
type TurnConfigParams struct {
	Model                  *string                    `json:"model"`
	ModelProvider          string                     `json:"model_provider"`
	SandboxPolicy          *string                    `json:"sandbox_policy"`
	ReasoningEffort        *string                    `json:"reasoning_effort"`
	ReasoningSummary       *string                    `json:"reasoning_summary"`
	ServiceTier            string                     `json:"service_tier"`
	ApprovalPolicy         string                     `json:"approval_policy"`
	GranularApprovalConfig *GranularApprovalConfig    `json:"granular_approval_config,omitempty"`
	ApprovalsReviewer      string                     `json:"approvals_reviewer"`
	GuardianV2Enabled      bool                       `json:"guardian_v2_enabled"`
	MultiAgentVersion      string                     `json:"multi_agent_version"`
	SandboxNetworkAccess   bool                       `json:"sandbox_network_access"`
	WindowsMXCOptOut       bool                       `json:"windows_mxc_opt_out"`
	CollaborationMode      *string                    `json:"collaboration_mode"`
	Personality            *string                    `json:"personality"`
	WorkspaceKind          *string                    `json:"workspace_kind"`
	NumInputImages         int                        `json:"num_input_images"`
	ImagePreparations      []ImagePreparationMetadata `json:"image_preparations"`
	IsFirstTurn            bool                       `json:"is_first_turn"`
}

// TurnOutcomeParams holds status, error, and steer/dictation fields of CodexTurnEventParams.
type TurnOutcomeParams struct {
	Status                      *string `json:"status"`
	ExplicitClientInterruptAtMs *uint64 `json:"explicit_client_interrupt_requested_at_ms"`
	TurnError                   any     `json:"turn_error"`
	CodexErrorKind              *string `json:"codex_error_kind"`
	CodexErrorSubreason         *string `json:"codex_error_subreason"`
	CodexErrorHTTPStatusCode    *int    `json:"codex_error_http_status_code"`
	UsageLimitWindowMinutes     *int    `json:"usage_limit_window_minutes"`
	SteerCount                  *int    `json:"steer_count"`
	UsedDictation               *bool   `json:"used_dictation,omitempty"`
}

// TurnToolCountsParams holds the 8 tool call count fields of CodexTurnEventParams.
type TurnToolCountsParams struct {
	TotalToolCallCount    *int `json:"total_tool_call_count"`
	ShellCommandCount     *int `json:"shell_command_count"`
	FileChangeCount       *int `json:"file_change_count"`
	MCPToolCallCount      *int `json:"mcp_tool_call_count"`
	DynamicToolCallCount  *int `json:"dynamic_tool_call_count"`
	SubagentToolCallCount *int `json:"subagent_tool_call_count"`
	WebSearchCount        *int `json:"web_search_count"`
	ImageGenerationCount  *int `json:"image_generation_count"`
}

// TurnTokenUsageParams holds the 6 token count fields of CodexTurnEventParams.
type TurnTokenUsageParams struct {
	InputTokens           *int64 `json:"input_tokens"`
	CachedInputTokens     *int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens *int64 `json:"cache_write_input_tokens"`
	OutputTokens          *int64 `json:"output_tokens"`
	ReasoningOutputTokens *int64 `json:"reasoning_output_tokens"`
	TotalTokens           *int64 `json:"total_tokens"`
}

// TurnTimingParams holds sampling, blocking, duration, and Unix-second timestamps of CodexTurnEventParams.
type TurnTimingParams struct {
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

// CodexTurnEventParams composes the 7 sub-structs above, serializing the exact 84 flat
// JSON keys of CodexTurnEventParams in codex-rs/analytics/src/events.rs (rust-v0.180.0).
type CodexTurnEventParams struct {
	TurnCriticalPathParams
	TurnIdentityParams
	TurnConfigParams
	TurnOutcomeParams
	TurnToolCountsParams
	TurnTokenUsageParams
	TurnTimingParams
}

// CodexToolItemEventBase matches the 29-field flattened base struct in codex-rs/analytics/src/events.rs:745-781.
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

type CodexDynamicToolCallEventParams struct {
	CodexToolItemEventBase
	DynamicToolName        string  `json:"dynamic_tool_name"`
	Success                *bool   `json:"success"`
	OutputContentItemCount *uint64 `json:"output_content_item_count"`
	OutputTextItemCount    *uint64 `json:"output_text_item_count"`
	OutputImageItemCount   *uint64 `json:"output_image_item_count"`
	OutputAudioItemCount   *uint64 `json:"output_audio_item_count"`
}

type CodexControlToolCallEventParams struct {
	CodexToolItemEventBase
	Success bool `json:"success"`
}

type CodexMCPToolCallEventParams struct {
	CodexToolItemEventBase
	MCPServerName   string  `json:"mcp_server_name"`
	MCPToolName     string  `json:"mcp_tool_name"`
	MCPErrorPresent bool    `json:"mcp_error_present"`
	PluginID        *string `json:"plugin_id"`
	ConnectorID     *string `json:"connector_id"`
	VoiceSessionID  *string `json:"voice_session_id"`
	ElicitationType *string `json:"elicitation_type"`
}

type CodexCommandExecutionEventParams struct {
	SandboxBackend        *string `json:"sandbox_backend"`
	ExecutorEnvironmentID *string `json:"executor_environment_id,omitempty"`
	ModelSlug             *string `json:"model_slug"`
	ReasoningEffort       *string `json:"reasoning_effort"`
	CodexToolItemEventBase
	PluginID                    *string `json:"plugin_id"`
	ScriptPath                  *string `json:"script_path"`
	CommandExecutionSource      string  `json:"command_execution_source"`
	ExitCode                    *int32  `json:"exit_code"`
	CommandTotalActionCount     uint64  `json:"command_total_action_count"`
	CommandReadActionCount      uint64  `json:"command_read_action_count"`
	CommandListFilesActionCount uint64  `json:"command_list_files_action_count"`
	CommandSearchActionCount    uint64  `json:"command_search_action_count"`
	CommandUnknownActionCount   uint64  `json:"command_unknown_action_count"`
}

type CodexFileChangeEventParams struct {
	CodexToolItemEventBase
	FileChangeCount uint64 `json:"file_change_count"`
	FileAddCount    uint64 `json:"file_add_count"`
	FileUpdateCount uint64 `json:"file_update_count"`
	FileDeleteCount uint64 `json:"file_delete_count"`
	FileMoveCount   uint64 `json:"file_move_count"`
}

type CodexCollabAgentToolCallEventParams struct {
	CodexToolItemEventBase
	SenderThreadID           string    `json:"sender_thread_id"`
	ReceiverThreadCount      uint64    `json:"receiver_thread_count"`
	ReceiverThreadIDs        *[]string `json:"receiver_thread_ids"`
	RequestedModel           *string   `json:"requested_model"`
	RequestedReasoningEffort *string   `json:"requested_reasoning_effort"`
	AgentStateCount          *uint64   `json:"agent_state_count"`
	CompletedAgentCount      *uint64   `json:"completed_agent_count"`
	FailedAgentCount         *uint64   `json:"failed_agent_count"`
}

type CodexWebSearchEventParams struct {
	CodexToolItemEventBase
	WebSearchAction *string `json:"web_search_action"`
	QueryPresent    bool    `json:"query_present"`
	QueryCount      *uint64 `json:"query_count"`
}

type CodexImageGenerationEventParams struct {
	CodexToolItemEventBase
	RevisedPromptPresent  bool    `json:"revised_prompt_present"`
	SavedPathPresent      bool    `json:"saved_path_present"`
	TransparentBackground *bool   `json:"transparent_background"`
	ImagegenRequestID     *string `json:"imagegen_request_id"`
	GenerationID          *string `json:"generation_id"`
}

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
	StartedAt                 uint64                  `json:"started_at"`
	CompletedAt               uint64                  `json:"completed_at"`
	DurationMs                *uint64                 `json:"duration_ms"`
}
