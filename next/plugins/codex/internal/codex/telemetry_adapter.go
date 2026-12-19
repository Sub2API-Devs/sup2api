package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/telemetry"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type defaultTelemetryBinding struct {
	engine atomic.Pointer[telemetry.Engine]
}

// TelemetryEngine returns the active multi-node telemetry and state engine
// attached to p, or nil before Init.
func (p *Plugin) TelemetryEngine() *telemetry.Engine {
	b := p.defaultEngine.Load()
	if b == nil {
		return nil
	}
	return b.engine.Load()
}

func (p *Plugin) installDefaultTelemetryHooks() {
	binding := &defaultTelemetryBinding{}
	p.defaultEngine.Store(binding)

	p.SetTelemetryHooks(&TelemetryHooks{
		OnInit: func(ctx context.Context, host pluginsdk.Host) error {
			eng := telemetry.NewEngine(telemetry.EngineConfig{
				Host:            host,
				Endpoints:       telemetryEndpointsFor(p.ep),
				OfficialVersion: OfficialVersion,
				Clock:           p.currentTime,
			})
			if prev := binding.engine.Swap(eng); prev != nil {
				_ = prev.Shutdown(ctx)
			}
			return nil
		},
		OnConfigure: func(ctx context.Context, settings Settings) {
			if !settings.telemetryEnabled() {
				if eng := binding.engine.Load(); eng != nil {
					eng.StopAllOwners(ctx)
				}
			}
		},
		OnStdoutLine: func(line []byte) {
			if eng := binding.engine.Load(); eng != nil {
				eng.OnStdoutLine(line)
			}
		},
		OnBroadcast: func(ctx context.Context, topic string, payload []byte, _ string) error {
			if eng := binding.engine.Load(); eng != nil {
				return eng.HandleBroadcast(ctx, topic, payload)
			}
			return nil
		},
		OnShutdown: func(ctx context.Context) error {
			if eng := binding.engine.Swap(nil); eng != nil {
				return eng.Shutdown(ctx)
			}
			return nil
		},
		BeforeUpstream: func(ctx context.Context, in UpstreamHookInput) (UpstreamPrePlan, error) {
			eng := binding.engine.Load()
			if eng == nil || p.host == nil || in.Request == nil || in.Identity.AccountID <= 0 {
				return UpstreamPrePlan{}, nil
			}
			rawClientThr := extractRawClientThreadUUID(in)
			prevResp := ""
			if in.WebSocket {
				prevResp = strings.TrimSpace(in.PreviousResponseID)
			}
			failover, prevLin := eng.PrecheckRequest(ctx, in.Identity.AccountID, rawClientThr, prevResp)
			var restored *TurnLineage
			if prevLin != nil && prevLin.ThreadID != "" {
				bareSess, hdrSess := splitPooledSessionID(cmp.Or(prevLin.SessionID, prevLin.ThreadID))
				restored = &TurnLineage{
					LogicalThreadID: prevLin.LogicalThreadID,
					ThreadID:        prevLin.ThreadID,
					SessionID:       bareSess,
					HeaderSessionID: hdrSess,
				}
				if !in.HasActiveUserMessage && !prevLin.IsPrewarm && prevLin.TurnID != "" && strings.TrimSpace(in.RawTurnID) == "" {
					restored.TurnID = prevLin.TurnID
					restored.RootTurnID = prevLin.RootTurnID
					restored.ParentTurnID = prevLin.ParentTurnID
				}
			}
			return UpstreamPrePlan{
				ForceSalted: failover,
				Restored:    restored,
			}, nil
		},
		DecorateUpstream: func(ctx context.Context, in UpstreamHookInput, derived TurnLineage) UpstreamDecoration {
			eng := binding.engine.Load()
			if eng == nil || p.host == nil || in.Request == nil || in.Identity.AccountID <= 0 {
				return UpstreamDecoration{}
			}
			rawBody := in.Request.GetBody()
			inboundHeaders := in.InboundHeaders
			if inboundHeaders == nil {
				inboundHeaders = in.Request.GetInboundHeaders()
			}
			proxyURL := formatAccountProxyURL(in.Account)
			traits := extractUpstreamTelemetryTraits(
				rawBody,
				inboundHeaders,
				in.WebSocket,
				in.Prewarm,
				in.HasActiveUserMessage,
				in.Model,
				derived.Subagent,
				derived.ParentThreadID,
			)
			sSize, sTTL := in.Settings.sessionPoolValues()
			tSize, tTTL := in.Settings.turnPoolValues()

			targetURL := p.responsesURL()
			if in.WebSocket {
				targetURL = pluginsdk.WebSocketURL(targetURL)
			}

			rawClientThr := extractRawClientThreadUUID(in)
			_, hasRawClientTurnV7 := canonicalUUIDv7At(in.RawTurnID, in.Now.UnixMilli())
			threadOnlyPrev := in.WebSocket && in.HasActiveUserMessage && !traits.isToolContinuation && traits.prevResponseID != ""
			preferBorrow := isAuxiliaryHelperCall(in.ClientProtocol, rawBody, inboundHeaders, traits.requestKind, traits.threadSource)
			logicalThr := cmp.Or(derived.LogicalThreadID, derived.ThreadID)
			userTurnDigests := extractUserTurnDigests(rawBody)

			host := p.host
			accountID := in.Identity.AccountID
			prep, err := eng.PrepareRequest(ctx, telemetry.PrepareInput{
				AccountID:             accountID,
				AccountType:           in.Identity.AccountType,
				AccessToken:           in.Identity.AccessToken,
				ChatGPTAccountID:      in.Identity.ChatGPTAccountID,
				InstallationID:        in.Identity.InstallationID,
				PlanType:              in.Identity.PlanType,
				FedRAMP:               in.Identity.IsFedRAMP,
				ProxyURL:              proxyURL,
				UserAgent:             in.Identity.UserAgent,
				Originator:            in.Identity.Originator,
				TelemetryEnabled:      in.Settings.telemetryEnabled(),
				SessionPoolSize:       sSize,
				SessionTTLMinutes:     sTTL,
				TurnPoolSize:          tSize,
				TurnTTLMinutes:        tTTL,
				SynthesizedThreadUUID: rawClientThr == "",
				SynthesizedTurnUUID:   !hasRawClientTurnV7,
				PreferBorrow:          preferBorrow,
				ThreadOnlyPrev:        threadOnlyPrev,
				LogicalThreadID:       logicalThr,
				LogicalSessionID:      cmp.Or(derived.HeaderSessionID, derived.SessionID),
				RawClientThreadUUID:   rawClientThr,
				RawClientTurnID:       strings.TrimSpace(in.RawTurnID),
				TurnID:                derived.TurnID,
				RootTurnID:            derived.RootTurnID,
				ParentThreadID:        derived.ParentThreadID,
				ParentTurnID:          derived.ParentTurnID,
				ActiveTurnAnchor:      traits.activeTurnAnchor,
				IsToolContinuation:    traits.isToolContinuation,
				IsSubagent:            derived.Subagent != "" || derived.ParentThreadID != "" || derived.ParentTurnID != "",
				IsPrewarm:             in.Prewarm,
				WebSocket:             in.WebSocket,
				RequestKind:           traits.requestKind,
				PreviousResponseID:    traits.prevResponseID,
				Model:                 in.Model,
				ReasoningEffort:       traits.reasoningEffort,
				ReasoningSummary:      traits.reasoningSummary,
				ServiceTier:           traits.serviceTier,
				ThreadSource:          traits.threadSource,
				Subagent:              derived.Subagent,
				UserTurnDigests:       userTurnDigests,
				TargetURL:             targetURL,
				ExistingCookie:        inboundHeader(inboundHeaders, CookieHeader),
				Fetch: func(fctx context.Context, req *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
					return pluginsdk.SendAccountRequest(fctx, host, &pluginv1.SendAccountRequestRequest{
						AccountId:  accountID,
						Method:     req.GetMethod(),
						Url:        req.GetUrl(),
						Headers:    req.GetHeaders(),
						Body:       req.GetBody(),
						Background: true,
					})
				},
			})
			if err != nil {
				return UpstreamDecoration{}
			}

			bareSess, hdrSess := splitPooledSessionID(prep.PoolDecision.SessionID)
			finalThreadID := cmp.Or(prep.PoolDecision.ThreadID, derived.ThreadID)
			finalTurnID := prep.PoolDecision.TurnID
			if !in.Prewarm && finalTurnID == "" {
				finalTurnID = derived.TurnID
			}

			var obsHeader, wsObsMeta string
			if p.bridge != nil {
				obsHeader = (telemetry.ObsContext{
					ProxyFP:         telemetry.ProxyFingerprint(proxyURL),
					ThreadID:        finalThreadID,
					LogicalThreadID: logicalThr,
					TurnID:          finalTurnID,
					RequestKind:     traits.requestKind,
				}).Encode()
				if in.WebSocket {
					wsObsMeta = (telemetry.ObsContext{
						ThreadID:        finalThreadID,
						LogicalThreadID: logicalThr,
						TurnID:          finalTurnID,
						RequestKind:     traits.requestKind,
					}).Encode()
				}
			}

			return UpstreamDecoration{
				OverrideLineage: &TurnLineage{
					LogicalThreadID: logicalThr,
					ThreadID:        prep.PoolDecision.ThreadID,
					SessionID:       bareSess,
					HeaderSessionID: hdrSess,
					TurnID:          prep.PoolDecision.TurnID,
					RootTurnID:      prep.PoolDecision.RootTurnID,
					ParentThreadID:  prep.PoolDecision.ParentThreadID,
					ParentTurnID:    prep.PoolDecision.ParentTurnID,
					Subagent:        cmp.Or(prep.PoolDecision.BorrowedSubagent, derived.Subagent),
					TurnIDMap:       prep.PoolDecision.TurnIDMap,
					TurnHistory:     prep.TurnHistory,
				},
				CookieHeader:    prep.CookieHeader,
				ReplayTurnState: prep.ReplayTurnState,
				TransformRawBody: func(raw []byte) []byte {
					return eng.BackfillReasoning(raw, accountID, logicalThr)
				},
				ObsCtxHeader: obsHeader,
				WSObsCtxMeta: wsObsMeta,
			}
		},
		AfterUpstream: func(_ context.Context, in UpstreamHookInput, final FinalUpstreamSummary) {
			if eng := binding.engine.Load(); eng != nil && in.Identity.AccountID > 0 {
				eng.SyncActiveTurn(
					in.Identity.AccountID,
					cmp.Or(final.Lineage.LogicalThreadID, final.Lineage.ThreadID),
					final.Lineage.ThreadID,
					final.Lineage.TurnID,
					final.Model,
					final.ServiceTier,
					final.ReasoningEffort,
					final.ReasoningSummary,
					final.RequestKind,
				)
			}
		},
		DecorateAux: func(ctx context.Context, in AuxRequestContext) AuxRequestDecoration {
			eng := binding.engine.Load()
			if eng == nil || p.host == nil || in.Identity.AccountID <= 0 {
				return AuxRequestDecoration{}
			}
			proxyURL := formatAccountProxyURL(in.Account)
			cookieHdr, _ := eng.CookieHeaderForAccount(ctx, in.Identity.AccountID, proxyURL, in.URL)
			var obsHdr string
			if p.bridge != nil {
				obsHdr = (telemetry.ObsContext{
					AccountID:   in.Identity.AccountID,
					ProxyFP:     telemetry.ProxyFingerprint(proxyURL),
					RequestKind: string(in.Kind),
				}).Encode()
			}
			return AuxRequestDecoration{
				CookieHeader: cookieHdr,
				ObsCtxHeader: obsHdr,
			}
		},
	})
}

func telemetryEndpointsFor(ep Endpoints) telemetry.Endpoints {
	chat := strings.TrimRight(strings.TrimSpace(ep.ChatGPT), "/")
	if chat == "" || strings.EqualFold(chat, DefaultChatGPTBase) {
		return telemetry.Endpoints{ChatGPT: DefaultChatGPTBase}
	}
	return telemetry.Endpoints{
		ChatGPT:     chat,
		StatsigOTLP: chat + "/otlp/v1/metrics",
		StatsigAPI:  chat + "/v1/rgstr",
	}
}

func formatAccountProxyURL(acc *pluginv1.Account) string {
	p := pluginsdk.AccountProxyOf(acc)
	if p == nil || strings.TrimSpace(p.Host) == "" || p.Port <= 0 {
		return ""
	}
	scheme := cmp.Or(strings.TrimSpace(p.Protocol), "http")
	u := &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(strings.TrimSpace(p.Host), strconv.Itoa(p.Port)),
	}
	if p.Username != "" || p.Password != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u.String()
}

func splitPooledSessionID(raw string) (bareUUID, headerVal string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if pfx, rhs, ok := splitPrefixedSessionKey(trimmed); ok {
		return rhs, pfx + ":" + rhs
	}
	return trimmed, trimmed
}

func extractRawClientThreadUUID(in UpstreamHookInput) string {
	nowMs := in.Now.UnixMilli()
	if u, ok := canonicalUUIDv7At(in.RawThreadID, nowMs); ok {
		return u
	}
	if _, _, isPrefixed := splitPrefixedSessionKey(in.RawSessionID); !isPrefixed {
		if u, ok := canonicalUUIDv7At(in.RawSessionID, nowMs); ok {
			return u
		}
	}
	if in.Request != nil {
		pck := strings.TrimSpace(parseBytesReadOnly(in.Request.GetBody()).Get("prompt_cache_key").Str)
		if u, ok := canonicalUUIDv7At(pck, nowMs); ok {
			return u
		}
	}
	return ""
}

func extractUserTurnDigests(rawBody []byte) []string {
	if len(rawBody) == 0 {
		return nil
	}
	root := parseBytesReadOnly(rawBody)
	in := root.Get("input")
	shortHex := func(h string) string {
		if len(h) > 16 {
			return h[:16]
		}
		return h
	}
	switch {
	case in.Type == gjson.String:
		raw := sliceOfResult(rawBody, in)
		if (len(raw) <= 1024 && strings.TrimSpace(in.Str) == "") || isSyntheticUserContextText(in.Str) {
			return nil
		}
		cleaned := strings.TrimSpace(stripAllSyntheticContextSpans(in.Str))
		if len(cleaned) > maxPromptScanItemSample {
			cleaned = cleaned[:maxPromptScanItemSample]
		}
		if cleaned != "" {
			return []string{shortHex(bodyDigestSeed([]byte(cleaned)))}
		}
		return []string{shortHex(bodyDigestSeed(raw))}
	case in.IsObject():
		if isActiveUserTurnItem(rawBody, in) {
			return []string{shortHex(userTurnItemDigest(rawBody, in))}
		}
		return nil
	case in.IsArray():
		var digests []string
		in.ForEach(func(_, item gjson.Result) bool {
			if isActiveUserTurnItem(rawBody, item) {
				digests = append(digests, shortHex(userTurnItemDigest(rawBody, item)))
			}
			return true
		})
		return digests
	default:
		return nil
	}
}

type upstreamTelemetryTraits struct {
	activeTurnAnchor   string
	isToolContinuation bool
	prevResponseID     string
	requestKind        string
	threadSource       string
	reasoningEffort    string
	reasoningSummary   string
	serviceTier        string
}

func extractUpstreamTelemetryTraits(
	rawBody []byte,
	inboundHeaders map[string]string,
	ws, prewarm, hasActiveUser bool,
	model, subagent, parentThreadID string,
) upstreamTelemetryTraits {
	root := parseBytesReadOnly(rawBody)
	_, activeSeed := deriveActiveUserTurnSeed(rawBody, root)

	var prevResp string
	if ws {
		prevResp = strings.TrimSpace(root.Get("previous_response_id").Str)
	}
	isToolCont := inputEndsWithToolOutput(rawBody, root.Get("input"))

	fromHeader := false
	var tmMap map[string]any
	if rawTM := root.Get("client_metadata.x-codex-turn-metadata"); rawTM.Type == gjson.String && gjson.Valid(rawTM.Str) {
		_ = json.Unmarshal([]byte(rawTM.Str), &tmMap)
	} else if hdrTM := inboundHeader(inboundHeaders, "x-codex-turn-metadata"); hdrTM != "" && gjson.Valid(hdrTM) {
		_ = json.Unmarshal([]byte(hdrTM), &tmMap)
		fromHeader = true
	}
	if fromHeader && !prewarm && tmMap != nil {
		if rk, _ := tmMap["request_kind"].(string); strings.EqualFold(strings.TrimSpace(rk), "prewarm") {
			delete(tmMap, "request_kind")
		}
	}

	reqKind := "turn"
	if prewarm {
		reqKind = "prewarm"
	} else if isMemgenTurnRequest(root, inboundHeaders) {
		reqKind = "memory"
	} else if tmMap != nil {
		if rk, ok := tmMap["request_kind"].(string); ok {
			reqKind = normalizeTurnRequestKind(rk)
		}
	}

	threadSrc := ""
	if tmMap != nil {
		if ts, ok := tmMap["thread_source"].(string); ok {
			threadSrc = strings.TrimSpace(ts)
		}
	}
	if threadSrc == "" {
		if subagent != "" || parentThreadID != "" {
			threadSrc = "subagent"
		} else {
			threadSrc = "user"
		}
	}

	profile := modelProfileFor(model)
	effort := ""
	if re := root.Get("reasoning.effort"); re.Type == gjson.String {
		effort = normalizeReasoningEffort(re.Str, profile)
	} else if topRE := root.Get("reasoning_effort"); topRE.Type == gjson.String {
		effort = normalizeReasoningEffort(topRE.Str, profile)
	}
	if effort == "" {
		effort = profile.defaultReasoningEffort
	}

	summary := strings.TrimSpace(root.Get("reasoning.summary").Str)
	hasCodexTurnMeta := tmMap != nil
	if summary == "" && !(hasCodexTurnMeta && root.Get("reasoning").IsObject() && !root.Get("reasoning.summary").Exists()) {
		summary = "auto"
	}

	tier := ""
	if st := root.Get("service_tier"); st.Type == gjson.String {
		switch t := strings.ToLower(strings.TrimSpace(st.Str)); t {
		case "fast", "priority":
			tier = "priority"
		case "auto", "default", "flex":
			tier = t
		}
	}

	return upstreamTelemetryTraits{
		activeTurnAnchor:   activeSeed,
		isToolContinuation: isToolCont,
		prevResponseID:     prevResp,
		requestKind:        reqKind,
		threadSource:       threadSrc,
		reasoningEffort:    effort,
		reasoningSummary:   summary,
		serviceTier:        tier,
	}
}

// isAuxiliaryHelperCall detects single-shot background classifier / title / topic
// helper calls (such as Claude Code's tool-less Haiku conversation-title / topic
// classifier / filepath extractor calls or explicit `thread_title` requests) so
// they borrow an existing live RootTurnSlot instead of consuming the 5-slot/10m
// user-turn quota, WITHOUT false-positiving on normal tool-less user chats.
func isAuxiliaryHelperCall(clientProtocol string, rawBody []byte, inboundHeaders map[string]string, reqKind, threadSrc string) bool {
	if strings.EqualFold(reqKind, "thread_title") || strings.EqualFold(threadSrc, "thread_title") {
		return true
	}
	switch strings.ToLower(inboundHeader(inboundHeaders, "x-claude-code-request-class")) {
	case "background", "helper", "title":
		return true
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(clientProtocol)), "anthropic.") {
		return false
	}
	root := parseBytesReadOnly(rawBody)
	if tools := root.Get("tools"); tools.IsArray() && len(tools.Array()) > 0 {
		return false
	}
	in := root.Get("input")
	if in.IsArray() && len(in.Array()) > 2 {
		return false
	}
	return looksLikeAuxiliaryClassifierPrompt(root.Get("instructions").Str, in)
}

func looksLikeAuxiliaryClassifierPrompt(instructions string, input gjson.Result) bool {
	var sb strings.Builder
	if instructions != "" {
		sb.WriteString(strings.ToLower(instructions))
		sb.WriteByte('\n')
	}
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			if role := item.Get("role").Str; role == "developer" || role == "system" {
				sb.WriteString(strings.ToLower(sampleMessageText(item.Get("content"))))
				sb.WriteByte('\n')
			}
			return true
		})
	}
	sys := sb.String()
	if strings.TrimSpace(sys) == "" {
		return false
	}
	for _, sig := range []string{
		"is_new_topic",
		"generate a title",
		"concise title",
		"conversation title",
		"extract any file paths",
		"command prefix",
	} {
		if strings.Contains(sys, sig) {
			return true
		}
	}
	if strings.Contains(sys, "summarize") &&
		(strings.Contains(sys, "topic") || strings.Contains(sys, "title") || strings.Contains(sys, "words") || strings.Contains(sys, "50 characters")) {
		return true
	}
	return false
}

func isTurnContinuationItemType(typ string) bool {
	return toolOutputItemPrefix(typ) != "" ||
		typ == "mcp_approval_response" ||
		typ == "compaction" ||
		typ == "compaction_summary"
}

func inputEndsWithToolOutput(rawBody []byte, input gjson.Result) bool {
	if !input.Exists() {
		return false
	}
	if input.IsObject() {
		return isTurnContinuationItemType(strings.TrimSpace(input.Get("type").Str))
	}
	if !input.IsArray() {
		return false
	}
	arr := input.Array()
	for i := len(arr) - 1; i >= 0; i-- {
		it := arr[i]
		if !it.IsObject() {
			continue
		}
		typ := strings.TrimSpace(it.Get("type").Str)
		if typ == "additional_tools" || typ == "configuration_update" {
			continue
		}
		if typ == "" || typ == "message" {
			switch it.Get("role").Str {
			case "developer", "system":
				continue
			case "user":
				// Skip synthetic trailing context reminders (e.g. Claude Code's `<system-reminder>`
				// appended after `tool_result` in the same user turn) so tool-call continuation
				// and `x-codex-turn-state` replay remain unbroken!
				if extractCleanUserContent(rawBody, it.Get("content")) == "" {
					continue
				}
			}
		}
		return isTurnContinuationItemType(typ)
	}
	return false
}
