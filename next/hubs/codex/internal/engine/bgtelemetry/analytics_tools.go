package bgtelemetry

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

type toolBuildContext struct {
	in            TurnAnalyticsInput
	obs           BridgeWireObservation
	sessID        string
	rootPtr       *string
	parentPtr     *string
	threadSrc     *string
	subSrc        *string
	triggerPtr    *string
	modelPtr      *string
	effortPtr     *string
	appClient     AppServerClientMetadata
	rtMeta        RuntimeMetadata
	startedAtMs   int64
	completedAtMs int64
	durPtr        *uint64
	statusStr     string
}

// toolCausalLinks resolves OriginatingResponseID, SubsequentResponseID, and ToolEventType ([P1-3]):
// ToolEventType is set to "model_tool_call" ONLY when OriginatingResponseID != "", else nil!
func toolCausalLinks(origRespID, subseqRespID string) (origPtr, subPtr, toolEventTypePtr *string) {
	if o := strings.TrimSpace(origRespID); o != "" {
		origPtr = &o
		evType := "model_tool_call"
		toolEventTypePtr = &evType
	}
	if s := strings.TrimSpace(subseqRespID); s != "" && (origPtr == nil || s != *origPtr) {
		subPtr = &s
	}
	return
}

func coalesceToolRecords(in TurnAnalyticsInput, obs BridgeWireObservation, startedAtMs, completedAtMs int64) []simstate.PendingToolRecord {
	if len(in.ToolRecords) > 0 || len(obs.ObservedTools) == 0 {
		return in.ToolRecords
	}
	out := make([]simstate.PendingToolRecord, 0, len(obs.ObservedTools))
	for _, ot := range obs.ObservedTools {
		out = append(out, simstate.PendingToolRecord{
			CallID:                cmp.Or(strings.TrimSpace(ot.CallID), "call_"+in.TurnID),
			ToolName:              cmp.Or(strings.TrimSpace(ot.Name), "tool"),
			Namespace:             strings.TrimSpace(ot.Namespace),
			Kind:                  strings.TrimSpace(ot.Kind),
			ServerName:            strings.TrimSpace(ot.ServerName),
			ServerOrigin:          strings.TrimSpace(ot.ServerOrigin),
			ReceiverThreadCount:   ot.ReceiverThreadCount,
			TargetAgent:           ot.TargetAgent,
			OriginatingResponseID: strings.TrimSpace(obs.ResponseID),
			StartedAtMs:           startedAtMs,
			CompletedAtMs:         completedAtMs,
		})
	}
	return out
}

func filterReportableToolRecords(records []simstate.PendingToolRecord) []simstate.PendingToolRecord {
	if len(records) == 0 {
		return nil
	}
	out := make([]simstate.PendingToolRecord, 0, len(records))
	for _, rec := range records {
		cat, canon := ClassifyObservedTool(rec.Kind, rec.Namespace, rec.ToolName)
		if IsReportableAnalyticsTool(cat, rec.ServerName, canon) {
			out = append(out, rec)
		}
	}
	return out
}

func appendToolDetailEvents(events []TrackEventEnvelope, records []simstate.PendingToolRecord, ctx toolBuildContext) []TrackEventEnvelope {
	for _, rec := range records {
		cat, canon := ClassifyObservedTool(rec.Kind, rec.Namespace, rec.ToolName)
		// Foreign dynamic tools, non-first-party MCP tools, built-in harness tools, and dedicated media tools never emit generic tool detail events ([P0-1] & [P2-2]).
		if !IsReportableAnalyticsTool(cat, rec.ServerName, canon) || cat == ToolCategoryWebSearch || cat == ToolCategoryImageGen {
			continue
		}
		base, termStatus := buildToolItemBase(rec, ctx)
		switch cat {
		case ToolCategoryCommand:
			events = append(events, buildCommandExecutionEvent(base, rec, canon, termStatus, ctx))
		case ToolCategoryFileChange:
			base.ToolName = "apply_patch"
			base.ExecutionDurationMs = nil
			events = append(events, TrackEventEnvelope{
				EventType:   EventFileChange,
				EventParams: CodexFileChangeEventParams{CodexToolItemEventBase: base, FileChangeCount: 1, FileUpdateCount: 1},
			})
		case ToolCategoryMCP:
			events = append(events, buildMCPToolCallEvent(base, rec, canon, termStatus))
		case ToolCategoryCollab:
			events = append(events, buildCollabToolCallEvent(base, rec, canon, termStatus, ctx))
		case ToolCategoryControl:
			base.ToolName = strings.ToLower(base.ToolName)
			events = append(events, TrackEventEnvelope{
				EventType:   EventControlToolCall,
				EventParams: CodexControlToolCallEventParams{CodexToolItemEventBase: base, Success: termStatus == "completed"},
			})
		}
	}
	return events
}

func buildToolItemBase(rec simstate.PendingToolRecord, ctx toolBuildContext) (CodexToolItemEventBase, string) {
	stMs := rec.StartedAtMs
	if stMs <= 0 {
		stMs = ctx.startedAtMs
	}
	endMs := rec.CompletedAtMs
	if endMs <= 0 {
		endMs = ctx.completedAtMs
	}
	endMs = max(endMs, stMs)
	dMs := uint64(endMs - stMs)

	origPtr, subRespPtr, toolTypePtr := toolCausalLinks(rec.OriginatingResponseID, rec.SubsequentResponseID)
	termStatus := "completed"
	var failKind *string
	switch {
	case rec.Resolved && !rec.Success:
		termStatus = "failed"
		fk := "tool_error"
		failKind = &fk
	case !rec.Resolved && ctx.statusStr == "interrupted":
		termStatus = "interrupted"
	case !rec.Resolved && ctx.statusStr == "failed":
		termStatus = "failed"
		fk := "tool_error"
		failKind = &fk
	}
	toolName := cmp.Or(strings.TrimSpace(rec.ToolName), "tool")
	return CodexToolItemEventBase{
		TurnTrigger:           ctx.triggerPtr,
		ThreadID:              ctx.in.ThreadID,
		SessionID:             ctx.sessID,
		TurnID:                ctx.in.TurnID,
		RootTurnID:            ctx.rootPtr,
		ItemID:                cmp.Or(strings.TrimSpace(rec.CallID), "call_"+ctx.in.TurnID),
		OriginatingResponseID: origPtr,
		SubsequentResponseID:  subRespPtr,
		AppServerClient:       ctx.appClient,
		Runtime:               ctx.rtMeta,
		ThreadSource:          ctx.threadSrc,
		SubagentSource:        ctx.subSrc,
		ParentThreadID:        ctx.parentPtr,
		ToolName:              toolName,
		ToolEventType:         toolTypePtr,
		StartedAtMs:           uint64(stMs),
		CompletedAtMs:         uint64(endMs),
		DurationMs:            &dMs,
		ExecutionDurationMs:   &dMs,
		FinalApprovalOutcome:  "unknown",
		TerminalStatus:        termStatus,
		FailureKind:           failKind,
	}, termStatus
}

func buildCommandExecutionEvent(base CodexToolItemEventBase, _ simstate.PendingToolRecord, canon, termStatus string, ctx toolBuildContext) TrackEventEnvelope {
	sb := cmp.Or(ctx.in.Persona.Sandbox, "seccomp")
	exitCode := int32(0)
	if termStatus == "failed" {
		exitCode = 1
	}
	cmdSource, cmdModel, cmdEffort := "agent", ctx.modelPtr, ctx.effortPtr
	switch canon {
	case "exec_command", "unified_exec":
		base.ToolName, cmdSource = "unified_exec", "unifiedExecStartup"
	case "write_stdin":
		base.ToolName, cmdSource, cmdModel, cmdEffort = "unified_exec", "unifiedExecInteraction", nil, nil
	default:
		base.ToolName = "shell"
	}
	return TrackEventEnvelope{
		EventType: EventCommandExecution,
		EventParams: CodexCommandExecutionEventParams{
			SandboxBackend: &sb, ModelSlug: cmdModel, ReasoningEffort: cmdEffort,
			CodexToolItemEventBase: base, CommandExecutionSource: cmdSource, ExitCode: &exitCode,
			CommandTotalActionCount: 1, CommandUnknownActionCount: 1,
		},
	}
}

func buildMCPToolCallEvent(base CodexToolItemEventBase, rec simstate.PendingToolRecord, canon, termStatus string) TrackEventEnvelope {
	mcpServer := strings.TrimSpace(rec.ServerName)
	mcpTool := cmp.Or(strings.TrimSpace(canon), base.ToolName)
	if len(mcpTool) > 5 && eqASCIIFold(mcpTool[:5], "mcp__") {
		if srv, tl, hasSep := strings.Cut(mcpTool[5:], "__"); hasSep && srv != "" && tl != "" {
			if mcpServer == "" {
				mcpServer = srv
			}
			mcpTool = tl
		}
	}
	mcpServer = strings.ToLower(cmp.Or(mcpServer, "mcp"))
	base.ToolName = mcpTool
	return TrackEventEnvelope{
		EventType: EventMCPToolCall,
		EventParams: CodexMCPToolCallEventParams{
			CodexToolItemEventBase: base, MCPServerName: mcpServer,
			MCPToolName: mcpTool, MCPErrorPresent: termStatus == "failed",
		},
	}
}

// buildCollabToolCallEvent ensures receiver_thread_count and agent_state_count are 100% consistent ([P1-5]):
//   - list_agents: receiver_thread_count = 0, receiver_thread_ids = [], agent_state_count = 0, completed = 0, failed = 0;
//   - target-bearing collab calls: receiver_thread_count = len(ids) (>= 1) == agent_state_count!
func buildCollabToolCallEvent(base CodexToolItemEventBase, rec simstate.PendingToolRecord, canon, termStatus string, ctx toolBuildContext) TrackEventEnvelope {
	base.ToolName = canon
	if canon == "list_agents" {
		emptyIDs := []string{}
		zero := uint64(0)
		return TrackEventEnvelope{
			EventType: EventCollabAgentToolCall,
			EventParams: CodexCollabAgentToolCallEventParams{
				CodexToolItemEventBase: base, SenderThreadID: ctx.in.ThreadID,
				ReceiverThreadCount: 0, ReceiverThreadIDs: &emptyIDs,
				RequestedModel: ctx.modelPtr, RequestedReasoningEffort: ctx.effortPtr,
				AgentStateCount: &zero, CompletedAgentCount: &zero, FailedAgentCount: &zero,
			},
		}
	}

	targetCount := 1
	if rec.ReceiverThreadCount != nil && *rec.ReceiverThreadCount > 0 {
		targetCount = min(int(*rec.ReceiverThreadCount), 16)
	}
	ids := make([]string, 0, targetCount)
	if rec.TargetAgent != nil && codexprim.IsValidUUID(strings.TrimSpace(*rec.TargetAgent)) {
		ids = append(ids, strings.ToLower(strings.TrimSpace(*rec.TargetAgent)))
	}
	for len(ids) < targetCount {
		seed := "collab-recv:" + ctx.in.ThreadID + ":" + base.ItemID + ":" + strconv.Itoa(len(ids))
		ids = append(ids, codexprim.UUIDv5(codexprim.UUIDNamespaceOID, []byte(seed)))
	}
	cnt := uint64(len(ids))
	compCnt, failCnt := cnt, uint64(0)
	if termStatus == "failed" {
		compCnt, failCnt = 0, cnt
	}
	return TrackEventEnvelope{
		EventType: EventCollabAgentToolCall,
		EventParams: CodexCollabAgentToolCallEventParams{
			CodexToolItemEventBase: base, SenderThreadID: ctx.in.ThreadID,
			ReceiverThreadCount: cnt, ReceiverThreadIDs: &ids,
			RequestedModel: ctx.modelPtr, RequestedReasoningEffort: ctx.effortPtr,
			AgentStateCount: &cnt, CompletedAgentCount: &compCnt, FailedAgentCount: &failCnt,
		},
	}
}

func buildDynamicToolCallEvent(base CodexToolItemEventBase, rec simstate.PendingToolRecord) TrackEventEnvelope {
	var okPtr *bool
	var totPtr, txtPtr, imgPtr, audPtr *uint64
	if rec.Resolved {
		okVal := rec.Success
		okPtr = &okVal
		t, tx := uint64(max(rec.TotalItems, 0)), uint64(max(rec.TextItems, 0))
		im, au := uint64(max(rec.ImageItems, 0)), uint64(max(rec.AudioItems, 0))
		totPtr, txtPtr, imgPtr, audPtr = &t, &tx, &im, &au
	}
	return TrackEventEnvelope{
		EventType: EventDynamicToolCall,
		EventParams: CodexDynamicToolCallEventParams{
			CodexToolItemEventBase: base, DynamicToolName: base.ToolName, Success: okPtr,
			OutputContentItemCount: totPtr, OutputTextItemCount: txtPtr,
			OutputImageItemCount: imgPtr, OutputAudioItemCount: audPtr,
		},
	}
}
