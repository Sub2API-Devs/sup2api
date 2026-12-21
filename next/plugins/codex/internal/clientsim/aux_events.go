package clientsim

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	// DefaultTestModel is used by SimulateTest when no model is supplied.
	DefaultTestModel = "gpt-6-luna"
	// ImageChatModel is the chat model driving the image_generation tool.
	ImageChatModel = "gpt-6-luna"
)

func buildTestTurnIdentity(accID int64, instID, originator, userAgent string, nowMs int64) wiredisguise.TurnIdentity {
	salt, baseInstID := wiredisguise.AccountFixedSalt(accID, instID)
	sb, expSB := wiredisguise.SandboxForUserAgent(userAgent)
	testThreadID := codexprim.NewUUIDv7At(nowMs - 9)
	testCtxWinID := codexprim.NewUUIDv7At(nowMs - 4)
	testTurnID := codexprim.NewUUIDv7At(nowMs)
	return wiredisguise.TurnIdentity{
		TurnSaltingSpec: wiredisguise.TurnSaltingSpec{
			Salt: salt, NowMs: nowMs, TurnTimestampMs: nowMs,
			HasExplicitClientTurn: true, TelemetryDisabled: true,
			Originator: originator, LogicalThreadID: testThreadID,
			Sandbox: sb, ExplicitSandbox: expSB,
		},
		TurnLineageSpec: wiredisguise.TurnLineageSpec{
			InstallationID: baseInstID, SessionID: testThreadID, HeaderSessionID: testThreadID,
			ThreadID: testThreadID, TurnID: testTurnID, SaltedRootTurn: testTurnID,
			WindowNumber: 0, WindowID: testThreadID + ":0",
			ContextWindowID: testCtxWinID, PromptCacheKey: testThreadID,
		},
	}
}

// SimulateTest constructs the official 0.179.0 ephemeral test request (ping or
// ImageChatModel + image_generation tool) and attaches auxiliary cookies/ObsCtx.
func (s *Simulator) SimulateTest(
	ctx context.Context,
	acc *pluginv1.Account,
	creds account.Credentials,
	model string,
	protocols []string,
) (*pluginv1.BuildTestRequestResponse, error) {
	model = cmp.Or(strings.TrimSpace(model), DefaultTestModel)
	seed := map[string]any{
		"model": model,
		"input": json.RawMessage(wiredisguise.UserMessageJSON("ping")),
	}
	i := slices.IndexFunc(protocols, func(p string) bool {
		return p == wiredisguise.ProtocolResponses || p == wiredisguise.ProtocolChat || p == wiredisguise.ProtocolImages
	})
	clientProto := wiredisguise.ProtocolResponses
	isImage := false
	switch {
	case len(protocols) == 0:
	case i < 0:
		return nil, status.Errorf(codes.FailedPrecondition, "no test request for protocols %v", protocols)
	case protocols[i] == wiredisguise.ProtocolImages:
		isImage = true
		clientProto = wiredisguise.ProtocolImages
		seed["model"] = ImageChatModel
		seed["input"] = json.RawMessage(wiredisguise.UserMessageJSON("a small white dot"))
		seed["tools"] = []map[string]any{{"type": "image_generation", "model": model, "output_format": "png", "quality": "low"}}
		seed["tool_choice"] = map[string]string{"type": "image_generation"}
	}
	rawSeed, _ := json.Marshal(seed)
	nowMs := s.now().UnixMilli()
	env, err := wiredisguise.InspectInbound(rawSeed, nil, wiredisguise.InspectOptions{
		ClientProtocol: clientProto,
		EmulateClient:  !isImage,
		NowMs:          nowMs,
	})
	if err != nil {
		return nil, err
	}

	agent := creds.ResolveAgent(s.settings())
	ids := buildTestTurnIdentity(acc.GetId(), creds.InstallationID, agent.Originator, agent.UserAgent, nowMs)
	var routingOverride string
	if svc := s.svc.Load(); svc != nil && acc.GetId() > 0 {
		routingOverride = svc.AccountRoutingOverride(acc.GetId())
	}
	shaped, err := wiredisguise.ShapeRequest(rawSeed, env, ids, agent, wiredisguise.ShapeOptions{
		Auth: wiredisguise.HeaderAuthInput{
			AccessToken:            creds.AccessToken,
			ChatGPTAccountID:       creds.ChatGPTAccountID,
			IsFedRAMP:              account.IsFedRAMP(creds.IDToken),
			AccountRoutingOverride: routingOverride,
		},
		NowMs: nowMs,
	})
	if err != nil {
		return nil, err
	}

	urlStr := s.responsesURL()
	s.DecorateAux(ctx, acc, creds, account.AuxKindTest, urlStr, shaped.Headers)
	s.wakeClientProcess(ctx, acc, acc.GetId(), creds)
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           urlStr,
		Headers:       shaped.Headers,
		BodyJson:      string(shaped.Body),
		Model:         model,
		UsageProtocol: wiredisguise.ProtocolResponses,
	}, nil
}

// DecorateAux attaches URL-scoped ChatGPT cookies and (when the local transport
// bridge is active) x-sub2api-codex-obs-ctx to auxiliary ChatGPT requests.
func (s *Simulator) DecorateAux(
	ctx context.Context,
	acc *pluginv1.Account,
	_ account.Credentials,
	kind, targetURL string,
	headers map[string]string,
) {
	svc := s.svc.Load()
	accountID := acc.GetId()
	if svc == nil || s.Host() == nil || accountID <= 0 || headers == nil {
		return
	}
	proxyURL := FormatAccountProxyURL(acc)
	cookieHdr, _ := svc.CookieHeaderForAccount(ctx, accountID, proxyURL, targetURL)
	if v := strings.TrimSpace(cookieHdr); v != "" && codexprim.IsValidHeaderValue(v) {
		headers[wiredisguise.CookieHeader] = v
	}
	if s.bridgeActive() {
		obs := (simstate.ObsContext{
			AccountID:   accountID,
			ProxyFP:     codexprim.ProxyFingerprint(proxyURL),
			RequestKind: strings.TrimSpace(kind),
		}).Encode()
		if obs != "" && codexprim.IsValidHeaderValue(obs) {
			headers[wiredisguise.ObsCtxHeader] = obs
		}
	}
}

// AuxDecorator adapts DecorateAux to account.AuxHeaderDecorator.
func (s *Simulator) AuxDecorator() account.AuxHeaderDecorator {
	return func(ctx context.Context, acc *pluginv1.Account, kind, targetURL string, h map[string]string) {
		s.DecorateAux(ctx, acc, account.Credentials{}, kind, targetURL, h)
	}
}

// ObserveBridgeLine routes one sub2api-codex-cli stdout NDJSON observation line
// to the 8-shard non-blocking ingestion pool.
func (s *Simulator) ObserveBridgeLine(line []byte) {
	if svc := s.svc.Load(); svc != nil {
		svc.OnStdoutLine(line)
	}
}

// HandleBroadcast processes cluster broadcast messages for shared state and owner sync.
func (s *Simulator) HandleBroadcast(ctx context.Context, topic string, payload []byte) error {
	if svc := s.svc.Load(); svc != nil {
		return svc.HandleBroadcast(ctx, topic, payload)
	}
	return nil
}

// HandleEvents processes core account lifecycle events (created, deleted, status_changed,
// updated); created and re-authorized accounts are armed for the initial cold boot.
func (s *Simulator) HandleEvents(ctx context.Context, events []*pluginv1.Event) error {
	svc := s.svc.Load()
	if svc == nil {
		return nil
	}
	arms := initialBootArms{}
	defer s.flushInitialBootArms(ctx, svc, arms)
	for _, ev := range events {
		if ev == nil {
			continue
		}
		payload := ev.GetPayloadJson()
		if pk := strings.TrimSpace(gjson.Get(payload, "plugin_key").String()); pk != "" && pk != "codex" {
			continue
		}
		accountID := gjson.Get(payload, "account_id").Int()
		if accountID <= 0 {
			continue
		}
		switch ev.GetType() {
		case "account.created":
			if accountEventSchedulable(payload) {
				arms.arm(accountID, ev.GetOccurredAtUnixMs())
			}
		case "account.deleted":
			svc.NotifyAccountChanged(ctx, accountID, true)
			arms.disarm(ctx, svc, accountID)
		case "account.status_changed":
			disabled := !accountEventSchedulable(payload)
			svc.NotifyAccountChanged(ctx, accountID, disabled)
			if disabled {
				arms.disarm(ctx, svc, accountID)
			}
		case "account.updated":
			reauth := accountUpdateInvalidatesAuth(payload)
			svc.NotifyAccountChanged(ctx, accountID, reauth)
			if reauth && accountEventSchedulable(payload) {
				arms.arm(accountID, ev.GetOccurredAtUnixMs())
			}
		}
	}
	return nil
}

// OnRefreshSynced synchronizes refreshed credentials (or purges permanently rejected auth)
// into active background client telemetry state.
func (s *Simulator) OnRefreshSynced(ctx context.Context, acc *pluginv1.Account, oldCreds account.Credentials, sync account.SyncInfo) {
	svc := s.svc.Load()
	accountID := acc.GetId()
	if svc == nil || accountID <= 0 {
		return
	}
	if sync.PermanentRejected {
		svc.NotifyAccountChanged(ctx, accountID, true)
		svc.ClearPendingInitialBoot(ctx, accountID)
		return
	}
	if sync.NewAccessToken == "" {
		return
	}
	updated := oldCreds
	updated.AccessToken = sync.NewAccessToken
	updated.IDToken = cmp.Or(sync.NewIDToken, oldCreds.IDToken)
	updated.PlanType = cmp.Or(sync.NewPlanType, oldCreds.PlanType)
	updated.ChatGPTAccountID = cmp.Or(sync.NewChatGPTAccountID, oldCreds.ChatGPTAccountID)
	updated.InstallationID = cmp.Or(sync.InstallationID, oldCreds.EffectiveInstallationID(accountID))
	acctClaim, plan := resolveClaimsWithJWTFallback(updated)
	agent := updated.ResolveAgent(s.settings())
	svc.SyncRefreshedAccountAuthWithPlan(
		ctx, accountID, sync.PreviousAccessToken, updated.AccessToken,
		acctClaim, updated.InstallationID, FormatAccountProxyURL(acc),
		agent.UserAgent, agent.Originator, account.IsFedRAMP(updated.IDToken), plan,
	)
}

// OnQuotaPlanObserved propagates a plan_type discovered on wham/usage into active client telemetry.
func (s *Simulator) OnQuotaPlanObserved(ctx context.Context, acc *pluginv1.Account, creds account.Credentials, planType string) {
	svc := s.svc.Load()
	accountID := acc.GetId()
	cleanPlan := codexprim.NormalizePlanType(planType)
	if svc == nil || accountID <= 0 || cleanPlan == "" || creds.AccessToken == "" {
		return
	}
	acctClaim, _ := resolveClaimsWithJWTFallback(creds)
	agent := creds.ResolveAgent(s.settings())
	svc.SyncRefreshedAccountAuthWithPlan(
		ctx, accountID, creds.AccessToken, creds.AccessToken,
		acctClaim, creds.EffectiveInstallationID(accountID), FormatAccountProxyURL(acc),
		agent.UserAgent, agent.Originator, account.IsFedRAMP(creds.IDToken), cleanPlan,
	)
}
