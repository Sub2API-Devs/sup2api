package clientsim

import (
	"cmp"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
)

func buildPrepareInput(
	req UpstreamInput,
	accountID int64,
	settings *persona.Settings,
	agent persona.Agent,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	logicalThr, wsPendingKey, targetURL string,
	inboundHeaders map[string]string,
	telemetryOn, forceSalted bool,
	nowMs int64,
) bgtelemetry.PrepareInput {
	sSize, sTTL := settings.SessionPoolValues()
	tSize, tTTL := settings.TurnPoolValues()
	rawClientThr, hasRawClientThrV7 := wiredisguise.CanonicalUUIDv7At(ids.RawClientThreadID, nowMs)
	if !hasRawClientThrV7 {
		rawClientThr = ""
	}
	_, hasRawClientTurnV7 := wiredisguise.CanonicalUUIDv7At(env.ClientTurn, nowMs)
	threadOnlyPrev := env.WebSocket && env.HasActiveUserTurn && !env.IsToolContinuation && env.PreviousResponseID != ""
	acctClaim, plan := resolveClaimsWithJWTFallback(req.Credentials)
	var acctType string
	if req.Account != nil {
		acctType = req.Account.GetType()
	}

	return bgtelemetry.PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             accountID,
			IsProbe:               env.IsProbe,
			SessionPoolSize:       sSize,
			TurnPoolSize:          tSize,
			TurnTTLMinutes:        tTTL,
			SynthesizedThreadUUID: !hasRawClientThrV7,
			SynthesizedTurnUUID:   !hasRawClientTurnV7,
			PreferBorrow:          !env.IsProbe && env.PreferBorrow,
			LogicalThreadID:       logicalThr,
			ClientOwnerKey:        env.ClientOwnerKey,
			RawClientThreadUUID:   rawClientThr,
			RawClientParentUUID:   env.RawClientParentUUID,
			RawClientForkedUUID:   env.RawClientForkedUUID,
			RawClientTurnID:       env.ClientTurn,
			TurnID:                ids.TurnID,
			RootTurnID:            ids.SaltedRootTurn,
			ParentThreadID:        ids.SaltedParentThread,
			ParentTurnID:          ids.SaltedParentTurn,
			ActiveTurnAnchor:      env.ActiveTurnSeed,
			IsToolContinuation:    env.IsToolContinuation,
			IsSubagent:            ids.Subagent != "" || ids.SaltedParentThread != "" || ids.SaltedParentTurn != "",
			WindowNumber:          ids.WindowNumber,
			RequestKind:           env.RequestKind,
			ThreadSource:          env.ThreadSource,
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL:                  FormatAccountProxyURL(req.Account),
				TelemetryEnabled:          telemetryOn,
				SessionTTLMinutes:         sTTL,
				ThreadOnlyPrev:            threadOnlyPrev,
				LogicalSessionID:          cmp.Or(ids.HeaderSessionID, ids.SessionID),
				IsPrewarm:                 env.IsPrewarm,
				WebSocket:                 env.WebSocket,
				WSPendingKey:              wsPendingKey,
				HistoryInit:               env.HistoryInit,
				ToolOutputs:               env.ToolOutputs,
				PreviousResponseID:        wsOnlyString(env.WebSocket, env.PreviousResponseID),
				Model:                     env.Model,
				ReasoningEffort:           env.ReasoningEffort,
				ReasoningSummary:          env.ReasoningSummary,
				ServiceTier:               env.ServiceTier,
				Subagent:                  ids.Subagent,
				UserTurnDigests:           env.UserTurnDigests,
				PresentReasoningEncHashes: env.PresentReasoningEncHashes,
				TargetURL:                 targetURL,
				ExistingCookie:            lookupHeaderCI(inboundHeaders, wiredisguise.CookieHeader),
				ForceSalted:               forceSalted,
				OwnerPrechecked:           true,
			},
		},
		TurnAuthInput: bgtelemetry.TurnAuthInput{
			AccountType:      acctType,
			AccessToken:      req.Credentials.AccessToken,
			ChatGPTAccountID: acctClaim,
			InstallationID:   ids.InstallationID,
			PlanType:         plan,
			FedRAMP:          account.IsFedRAMP(req.Credentials.IDToken),
			UserAgent:        agent.UserAgent,
			Originator:       agent.Originator,
		},
	}
}

func wsOnlyString(ws bool, v string) string {
	if !ws {
		return ""
	}
	return strings.TrimSpace(v)
}

func splitPooledSessionID(raw string) (bareUUID, headerVal string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if pfx, bare := codexprim.SplitPrefixedSessionKey(trimmed); pfx != "" {
		return bare, pfx + ":" + bare
	}
	return trimmed, trimmed
}

func lookupHeaderCI(headers map[string]string, name string) string {
	if len(headers) == 0 {
		return ""
	}
	if v, ok := headers[name]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func resolveClaimsWithJWTFallback(c account.Credentials) (chatGPTAccountID, planType string) {
	acctClaim := strings.TrimSpace(c.ChatGPTAccountID)
	plan := codexprim.NormalizePlanType(c.PlanType)
	if acctClaim == "" || plan == "" {
		parsed := account.ParseJWTIdentity(c.IDToken, c.AccessToken)
		acctClaim = cmp.Or(acctClaim, parsed.AccountID)
		plan = cmp.Or(plan, parsed.PlanType)
	}
	return acctClaim, plan
}

func accountUpdateInvalidatesAuth(payload string) bool {
	cf := gjson.Get(payload, "changed_fields")
	if !cf.IsArray() {
		return false
	}
	invalidates := false
	cf.ForEach(func(_, item gjson.Result) bool {
		f := strings.ToLower(strings.TrimSpace(item.String()))
		switch {
		case f == "credentials", f == "proxy_id", f == "proxy_url",
			f == "schedulable", f == "settings", f == "status":
			invalidates = true
			return false
		case strings.HasPrefix(f, "proxy.") && f != "proxy.real_ip":
			invalidates = true
			return false
		}
		return true
	})
	return invalidates
}
