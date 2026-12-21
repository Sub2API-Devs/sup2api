package bgtelemetry

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

// BuildWebSearchEvent constructs one CodexWebSearchEventParams with full causal attribution ([P1-3]).
func BuildWebSearchEvent(call simstate.ObservedWebSearchCall, ctx toolBuildContext) TrackEventEnvelope {
	actionVal := "search"
	if call.Action != nil && strings.TrimSpace(*call.Action) != "" {
		actionVal = strings.ToLower(strings.TrimSpace(*call.Action))
	}
	actionCopy := actionVal
	queryPresent := false
	var queryCountPtr *uint64
	if actionVal == "search" {
		if call.QueryCount != nil && *call.QueryCount > 0 {
			qc := *call.QueryCount
			queryPresent, queryCountPtr = true, &qc
		} else if ctx.obs.Tools != nil && ctx.obs.Tools.WebSearchQueryPresent {
			one := uint64(1)
			queryPresent, queryCountPtr = true, &one
		}
	}
	origPtr, subPtr, toolTypePtr := toolCausalLinks(call.OriginatingResponseID, call.SubsequentResponseID)
	return TrackEventEnvelope{
		EventType: EventWebSearch,
		EventParams: CodexWebSearchEventParams{
			CodexToolItemEventBase: CodexToolItemEventBase{
				TurnTrigger: ctx.triggerPtr, ThreadID: ctx.in.ThreadID, SessionID: ctx.sessID,
				TurnID: ctx.in.TurnID, RootTurnID: ctx.rootPtr,
				ItemID:                cmp.Or(strings.TrimSpace(call.ID), "ws_"+ctx.in.TurnID),
				OriginatingResponseID: origPtr, SubsequentResponseID: subPtr,
				AppServerClient: ctx.appClient, Runtime: ctx.rtMeta,
				ThreadSource: ctx.threadSrc, SubagentSource: ctx.subSrc, ParentThreadID: ctx.parentPtr,
				ToolName: "web_search", ToolEventType: toolTypePtr,
				StartedAtMs: uint64(ctx.startedAtMs), CompletedAtMs: uint64(ctx.completedAtMs),
				DurationMs: ctx.durPtr, FinalApprovalOutcome: "unknown", TerminalStatus: "completed",
			},
			WebSearchAction: &actionCopy, QueryPresent: queryPresent, QueryCount: queryCountPtr,
		},
	}
}

func appendWebSearchEvents(events []TrackEventEnvelope, ctx toolBuildContext) []TrackEventEnvelope {
	wsCalls := make([]simstate.ObservedWebSearchCall, 0, len(ctx.in.WebSearchCalls)+len(ctx.obs.WebSearchCalls))
	seen := make(map[string]bool)
	addCall := func(c simstate.ObservedWebSearchCall) {
		id := strings.TrimSpace(c.ID)
		if id != "" && seen[id] {
			return
		}
		if id != "" {
			seen[id] = true
		}
		wsCalls = append(wsCalls, c)
	}
	for _, c := range ctx.in.WebSearchCalls {
		addCall(c)
	}
	if len(wsCalls) == 0 {
		for _, c := range ctx.obs.WebSearchCalls {
			if c.OriginatingResponseID == "" {
				c.OriginatingResponseID = strings.TrimSpace(ctx.obs.ResponseID)
			}
			addCall(c)
		}
	}
	for _, rec := range coalesceToolRecords(ctx.in, ctx.obs, ctx.startedAtMs, ctx.completedAtMs) {
		if cat, _ := ClassifyObservedTool(rec.Kind, rec.Namespace, rec.ToolName); cat == ToolCategoryWebSearch {
			addCall(simstate.ObservedWebSearchCall{
				ID: rec.CallID, OriginatingResponseID: rec.OriginatingResponseID, SubsequentResponseID: rec.SubsequentResponseID,
			})
		}
	}
	if len(wsCalls) == 0 && ctx.obs.Tools != nil && ctx.obs.Tools.WebSearch > 0 {
		ids := ctx.obs.WebSearchIDs
		if len(ids) == 0 {
			ids = []string{"ws_" + ctx.in.TurnID}
		}
		defAction := "search"
		for _, id := range ids {
			addCall(simstate.ObservedWebSearchCall{
				ID: id, Action: &defAction, OriginatingResponseID: strings.TrimSpace(ctx.obs.ResponseID),
			})
		}
	}
	for _, call := range wsCalls {
		events = append(events, BuildWebSearchEvent(call, ctx))
	}
	return events
}

// BuildImageGenerationEvent constructs one CodexImageGenerationEventParams with full causal attribution ([P1-3]).
func BuildImageGenerationEvent(call simstate.ObservedImageGenCall, ctx toolBuildContext) TrackEventEnvelope {
	termStatus := "completed"
	var failKind *string
	st := strings.ToLower(strings.TrimSpace(call.Status))
	if st == "failed" || st == "error" || (st == "" && ctx.statusStr == "failed") {
		termStatus = "failed"
		fk := "tool_error"
		failKind = &fk
	}
	revised := call.RevisedPromptPresent || (ctx.obs.Tools != nil && ctx.obs.Tools.ImageRevisedPromptPresent)
	origPtr, subPtr, toolTypePtr := toolCausalLinks(call.OriginatingResponseID, call.SubsequentResponseID)
	return TrackEventEnvelope{
		EventType: EventImageGeneration,
		EventParams: CodexImageGenerationEventParams{
			CodexToolItemEventBase: CodexToolItemEventBase{
				TurnTrigger: ctx.triggerPtr, ThreadID: ctx.in.ThreadID, SessionID: ctx.sessID,
				TurnID: ctx.in.TurnID, RootTurnID: ctx.rootPtr,
				ItemID:                cmp.Or(strings.TrimSpace(call.CallID), "ig_"+ctx.in.TurnID),
				OriginatingResponseID: origPtr, SubsequentResponseID: subPtr,
				AppServerClient: ctx.appClient, Runtime: ctx.rtMeta,
				ThreadSource: ctx.threadSrc, SubagentSource: ctx.subSrc, ParentThreadID: ctx.parentPtr,
				ToolName: "image_generation", ToolEventType: toolTypePtr,
				StartedAtMs: uint64(ctx.startedAtMs), CompletedAtMs: uint64(ctx.completedAtMs),
				DurationMs: ctx.durPtr, FinalApprovalOutcome: "unknown",
				TerminalStatus: termStatus, FailureKind: failKind,
			},
			RevisedPromptPresent: revised, SavedPathPresent: false,
		},
	}
}

func appendImageGenerationEvents(events []TrackEventEnvelope, ctx toolBuildContext) []TrackEventEnvelope {
	igCalls := make([]simstate.ObservedImageGenCall, 0, len(ctx.in.ImageGenCalls)+len(ctx.obs.ImageGenCalls))
	seen := make(map[string]bool)
	addCall := func(c simstate.ObservedImageGenCall) {
		id := strings.TrimSpace(c.CallID)
		if id != "" && seen[id] {
			return
		}
		if id != "" {
			seen[id] = true
		}
		igCalls = append(igCalls, c)
	}
	for _, c := range ctx.in.ImageGenCalls {
		addCall(c)
	}
	if len(igCalls) == 0 {
		for _, c := range ctx.obs.ImageGenCalls {
			if c.OriginatingResponseID == "" {
				c.OriginatingResponseID = strings.TrimSpace(ctx.obs.ResponseID)
			}
			addCall(c)
		}
	}
	for _, rec := range coalesceToolRecords(ctx.in, ctx.obs, ctx.startedAtMs, ctx.completedAtMs) {
		if cat, _ := ClassifyObservedTool(rec.Kind, rec.Namespace, rec.ToolName); cat == ToolCategoryImageGen {
			st := "completed"
			if rec.Resolved && !rec.Success {
				st = "failed"
			}
			addCall(simstate.ObservedImageGenCall{
				CallID: rec.CallID, Status: st,
				OriginatingResponseID: rec.OriginatingResponseID, SubsequentResponseID: rec.SubsequentResponseID,
			})
		}
	}
	if len(igCalls) == 0 && (len(ctx.obs.ImageGenerationIDs) > 0 || (ctx.obs.Tools != nil && ctx.obs.Tools.ImageGeneration > 0)) {
		ids := ctx.obs.ImageGenerationIDs
		if len(ids) == 0 {
			ids = []string{"ig_" + ctx.in.TurnID}
		}
		for _, id := range ids {
			addCall(simstate.ObservedImageGenCall{
				CallID: id, OriginatingResponseID: strings.TrimSpace(ctx.obs.ResponseID),
			})
		}
	}
	for _, call := range igCalls {
		events = append(events, BuildImageGenerationEvent(call, ctx))
	}
	return events
}
