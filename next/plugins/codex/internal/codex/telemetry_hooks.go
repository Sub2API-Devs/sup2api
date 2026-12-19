package codex

import (
	"cmp"
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// ObsCtxHeader carries per-request telemetry correlation metadata across the
	// local bridge (`sub2api-codex-cli` reads and strips all `x-sub2api-*` headers).
	ObsCtxHeader = "x-sub2api-codex-obs-ctx"
	// WSObsCtxMetadataKey carries per-turn telemetry correlation metadata inside
	// WebSocket `response.create` `client_metadata` (`sub2api-codex-cli` strips it
	// before forwarding upstream).
	WSObsCtxMetadataKey = "__sub2api_obs_ctx"
	// CookieHeader is the outbound Cookie header name for ChatGPT endpoints.
	CookieHeader = "cookie"
)

// TurnLineage captures the logical and outbound session, thread, window, and
// turn identifiers of one Codex `/responses` request.
type TurnLineage struct {
	LogicalThreadID string
	ThreadID        string
	SessionID       string
	HeaderSessionID string
	PromptCacheKey  string
	WindowNumber    int
	WindowID        string
	ContextWindowID string
	TurnID          string
	RootTurnID      string
	ParentThreadID  string
	ParentTurnID    string
	Subagent        string
	TurnIDMap       map[string]string
	TurnHistory     []string
}

// AccountClientIdentity holds the resolved fixed client persona and auth claims
// of one ChatGPT (Codex) account.
type AccountClientIdentity struct {
	AccountID          int64
	AccountType        string
	AccessToken        string
	ChatGPTAccountID   string
	PlanType           string
	IsFedRAMP          bool
	InstallationID     string
	UserAgent          string
	Originator         string
	AppServerUserAgent string
	Sandbox            string
}

// UpstreamHookInput describes an inbound `BuildUpstream` request before wire
// normalization.
type UpstreamHookInput struct {
	Request              *pluginv1.ExecuteRequest
	Account              *pluginv1.Account
	Identity             AccountClientIdentity
	InboundHeaders       map[string]string
	ApiKeyID             int64
	ClientProtocol       string
	WebSocket            bool
	Prewarm              bool
	Now                  time.Time
	Settings             Settings
	Model                string
	PreviousResponseID   string
	HasActiveUserMessage bool
	RawThreadID          string
	RawSessionID         string
	RawTurnID            string
	RawRootTurnID        string
	RawParentThreadID    string
	RawParentTurnID      string
}

// UpstreamPrePlan carries pre-derivation decisions from the telemetry engine.
type UpstreamPrePlan struct {
	// ForceSalted forces per-account salted UUIDv7 derivation when cross-account
	// failover is detected on a client-supplied UUIDv7 thread.
	ForceSalted bool
	// Restored optionally restores the parent turn's lineage on WebSocket
	// incremental continuations (`previous_response_id` without a `user` item).
	Restored *TurnLineage
}

// UpstreamDecoration carries session-pool overrides, cookies, turn-state,
// reasoning ciphertext backfill, and bridge observation correlation tokens.
type UpstreamDecoration struct {
	// OverrideLineage optionally overrides outbound session/thread/turn IDs
	// (e.g. from SessionSlotPool / RootTurnPool convergence). Non-empty fields
	// replace the corresponding derived fields.
	OverrideLineage *TurnLineage
	// CookieHeader injects `cookie` on outbound HTTP /responses and WS handshakes.
	CookieHeader string
	// ReplayTurnState supplies a cross-node cached `x-codex-turn-state` on HTTP
	// continuation turns when inbound headers omitted `x-codex-turn-state`.
	ReplayTurnState string
	// BackfillReasoning optionally returns a cached OpenAI Fernet `encrypted_content`
	// (`gAAAA...`) for a replayed `reasoning` item lacking one.
	BackfillReasoning func(item gjson.Result, idx int) string
	// TransformRawBody optionally preprocesses `rawBody` before `codexBodyMode`
	// (e.g. splicing missing cached `reasoning` items into `input[]` for
	// stateless `/v1/chat/completions` multi-turn tool loops).
	TransformRawBody func(rawBody []byte) []byte
	// ObsCtxHeader injects `x-sub2api-codex-obs-ctx` on HTTP requests and WS handshakes.
	ObsCtxHeader string
	// WSObsCtxMeta injects `client_metadata["__sub2api_obs_ctx"]` on WS `response.create` frames.
	WSObsCtxMeta string
}

// FinalUpstreamSummary reports the finalized outbound identifiers and headers
// produced by `BuildUpstream`.
type FinalUpstreamSummary struct {
	Lineage          TurnLineage
	Model            string
	ServiceTier      string
	ReasoningEffort  string
	ReasoningSummary string
	RequestKind      string
	ResponsesLite    bool
	MemgenRequest    bool
	TurnState        string
	Headers          map[string]string
}

// AuxRequestKind identifies non-`BuildUpstream` ChatGPT requests built or sent
// by the plugin.
type AuxRequestKind string

const (
	AuxRequestTest         AuxRequestKind = "test"
	AuxRequestQuota        AuxRequestKind = "quota"
	AuxRequestResetList    AuxRequestKind = "reset_list"
	AuxRequestResetConsume AuxRequestKind = "reset_consume"
)

// AuxRequestContext describes an auxiliary ChatGPT request (`BuildTestRequest`,
// `BuildQuotaRequest`, or `resetcredits` `sendBackend`).
type AuxRequestContext struct {
	Kind     AuxRequestKind
	Account  *pluginv1.Account
	Identity AccountClientIdentity
	Method   string
	URL      string
	Model    string
	Now      time.Time
	Settings Settings
}

// AuxRequestDecoration carries optional `Cookie` and `x-sub2api-codex-obs-ctx`
// headers for auxiliary ChatGPT requests.
type AuxRequestDecoration struct {
	CookieHeader string
	ObsCtxHeader string
}

// TelemetryHooks is the optional zero-coupling extension point allowing a
// multi-node telemetry and state-sync engine to attach to `Plugin`.
type TelemetryHooks struct {
	OnInit           func(ctx context.Context, host pluginsdk.Host) error
	OnConfigure      func(ctx context.Context, settings Settings)
	OnStdoutLine     func(line []byte)
	OnBroadcast      func(ctx context.Context, topic string, payload []byte, sourceNodeID string) error
	OnShutdown       func(ctx context.Context) error
	BeforeUpstream   func(ctx context.Context, in UpstreamHookInput) (UpstreamPrePlan, error)
	DecorateUpstream func(ctx context.Context, in UpstreamHookInput, derived TurnLineage) UpstreamDecoration
	AfterUpstream    func(ctx context.Context, in UpstreamHookInput, out FinalUpstreamSummary)
	DecorateAux      func(ctx context.Context, in AuxRequestContext) AuxRequestDecoration
}

var _ pluginsdk.BroadcastHandler = (*Plugin)(nil)

// SetTelemetryHooks installs (or clears when nil) the optional telemetry hooks.
func (p *Plugin) SetTelemetryHooks(h *TelemetryHooks) {
	p.telemetry.Store(h)
}

// TelemetryHooks returns the currently installed telemetry hooks, or nil.
func (p *Plugin) TelemetryHooks() *TelemetryHooks {
	return p.telemetry.Load()
}

// Host returns the plugin host handle initialized in `Init`.
func (p *Plugin) Host() pluginsdk.Host { return p.host }

// Endpoints returns the configured Auth and ChatGPT base URLs.
func (p *Plugin) Endpoints() Endpoints { return p.ep }

// SettingsSnapshot returns a value copy of the active plugin settings.
func (p *Plugin) SettingsSnapshot() Settings {
	if s := p.settings.Load(); s != nil {
		return *s
	}
	return *defaultSettings()
}

// TelemetryEnabled reports whether client telemetry emulation is enabled.
func (p *Plugin) TelemetryEnabled() bool {
	return p.settings.Load().telemetryEnabled()
}

// Now returns the plugin's current clock time (honoring fixed test clocks).
func (p *Plugin) Now() time.Time { return p.currentTime() }

// Logger returns the plugin's logger.
func (p *Plugin) Logger() *slog.Logger { return p.log }

// ResolveAccountIdentity resolves the fixed client persona (`User-Agent`,
// `originator`, `installation_id`, `sandbox`) and identity claims of `acc`.
func (p *Plugin) ResolveAccountIdentity(acc *pluginv1.Account) (AccountClientIdentity, error) {
	c, err := accountCredentials(acc)
	if err != nil {
		return AccountClientIdentity{}, err
	}
	return p.accountIdentityFromCreds(acc, c), nil
}

func (p *Plugin) accountIdentityFromCreds(acc *pluginv1.Account, c credentials) AccountClientIdentity {
	id := acc.GetId()
	a := p.agent(c)
	_, instID := accountFixedSalt(id, c.InstallationID)
	sb, _ := sandboxForUserAgent(a.UserAgent)
	plan := c.PlanType
	acctClaim := c.ChatGPTAccountID
	if plan == "" || acctClaim == "" {
		parsed := parseIdentity(c.IDToken, c.AccessToken)
		plan = cmp.Or(plan, parsed.PlanType)
		acctClaim = cmp.Or(acctClaim, parsed.AccountID)
	}
	return AccountClientIdentity{
		AccountID:          id,
		AccountType:        acc.GetType(),
		AccessToken:        c.AccessToken,
		ChatGPTAccountID:   acctClaim,
		PlanType:           plan,
		IsFedRAMP:          isFedRAMP(c.IDToken),
		InstallationID:     instID,
		UserAgent:          a.UserAgent,
		Originator:         a.Originator,
		AppServerUserAgent: appServerUserAgent(a.UserAgent),
		Sandbox:            sb,
	}
}

// OnBroadcast implements `pluginsdk.BroadcastHandler` (`app.broadcast.v1`).
func (p *Plugin) OnBroadcast(ctx context.Context, in *pluginv1.OnBroadcastRequest) (*pluginv1.OnBroadcastResponse, error) {
	if h := p.telemetry.Load(); h != nil && h.OnBroadcast != nil {
		if err := h.OnBroadcast(ctx, in.GetTopic(), in.GetPayload(), in.GetSourceNodeId()); err != nil {
			return nil, err
		}
	}
	return &pluginv1.OnBroadcastResponse{}, nil
}

func (p *Plugin) onBridgeStdoutLine(line []byte) {
	if h := p.telemetry.Load(); h != nil && h.OnStdoutLine != nil {
		h.OnStdoutLine(line)
	}
}

func (p *Plugin) decorateAuxHeaders(
	ctx context.Context,
	kind AuxRequestKind,
	acc *pluginv1.Account,
	c credentials,
	method, urlStr, model string,
	headers map[string]string,
) {
	h := p.telemetry.Load()
	if h == nil || h.DecorateAux == nil || headers == nil {
		return
	}
	dec := h.DecorateAux(ctx, AuxRequestContext{
		Kind:     kind,
		Account:  acc,
		Identity: p.accountIdentityFromCreds(acc, c),
		Method:   method,
		URL:      urlStr,
		Model:    model,
		Now:      p.currentTime(),
		Settings: p.SettingsSnapshot(),
	})
	setValidHeader(headers, CookieHeader, strings.TrimSpace(dec.CookieHeader))
	setValidHeader(headers, ObsCtxHeader, strings.TrimSpace(dec.ObsCtxHeader))
}

func lineageFromIdentity(ids turnIdentity) TurnLineage {
	logical := ids.LogicalThreadID
	if logical == "" {
		logical = ids.ThreadID
	}
	return TurnLineage{
		LogicalThreadID: logical,
		ThreadID:        ids.ThreadID,
		SessionID:       ids.SessionID,
		HeaderSessionID: ids.HeaderSessionID,
		PromptCacheKey:  ids.PromptCacheKey,
		WindowNumber:    ids.WindowNumber,
		WindowID:        ids.WindowID,
		ContextWindowID: ids.ContextWindowID,
		TurnID:          ids.TurnID,
		RootTurnID:      ids.SaltedRootTurn,
		ParentThreadID:  ids.SaltedParentThread,
		ParentTurnID:    ids.SaltedParentTurn,
		Subagent:        ids.Subagent,
		TurnIDMap:       ids.TurnIDMap,
		TurnHistory:     ids.TurnHistory,
	}
}

func applyLineageOverride(ids *turnIdentity, ov *TurnLineage) {
	if ids == nil || ov == nil {
		return
	}
	if ids.LogicalThreadID == "" {
		ids.LogicalThreadID = ids.ThreadID
	}
	if s := strings.TrimSpace(ov.LogicalThreadID); s != "" {
		ids.LogicalThreadID = s
	}
	prevSessionID := ids.SessionID
	prevHeaderSessionID := ids.HeaderSessionID
	threadChanged := false
	if s := strings.TrimSpace(ov.ThreadID); s != "" && s != ids.ThreadID {
		ids.ThreadID = s
		threadChanged = true
	}
	if s := strings.TrimSpace(ov.SessionID); s != "" {
		ids.SessionID = s
	}
	if s := strings.TrimSpace(ov.Subagent); s != "" {
		ids.Subagent = s
	}
	if s := strings.TrimSpace(ov.HeaderSessionID); s != "" {
		if ids.Subagent != "" && !ids.ExplicitPrefixedSession {
			bare, _ := splitPooledSessionID(s)
			ids.HeaderSessionID = bare
		} else {
			ids.HeaderSessionID = s
		}
	} else if s := strings.TrimSpace(ov.SessionID); s != "" {
		if ids.SessionPrefix != "" && (ids.Subagent == "" || ids.ExplicitPrefixedSession) {
			ids.HeaderSessionID = ids.SessionPrefix + ":" + s
		} else {
			ids.HeaderSessionID = s
		}
	}
	if s := strings.TrimSpace(ov.PromptCacheKey); s != "" {
		ids.PromptCacheKey = s
	} else if ids.SessionID != prevSessionID || ids.HeaderSessionID != prevHeaderSessionID {
		if ids.PromptCacheKey == prevHeaderSessionID && ids.HeaderSessionID != "" {
			ids.PromptCacheKey = ids.HeaderSessionID
		} else if ids.SessionPrefix != "" && ids.PromptCacheKey == ids.SessionPrefix+":"+prevSessionID {
			ids.PromptCacheKey = ids.SessionPrefix + ":" + ids.SessionID
		} else if ids.PromptCacheKey == prevSessionID {
			ids.PromptCacheKey = ids.SessionID
		}
	}
	if s := strings.TrimSpace(ov.WindowID); s != "" {
		ids.WindowID = s
	} else if threadChanged {
		ids.WindowID = ids.ThreadID + ":" + itoaWindow(ids.WindowNumber)
	}
	if s := strings.TrimSpace(ov.TurnID); s != "" {
		ids.TurnID = s
		if parsed, ver, ok := parseUUIDBytes(s); ok && ver == 7 {
			ids.TurnTimestampMs = extractUUIDv7TimestampMs(parsed)
		}
	}
	if s := strings.TrimSpace(ov.ContextWindowID); s != "" {
		ids.ContextWindowID = s
	} else if threadChanged || !isUUIDv7AtLeastThread(ids.ContextWindowID, ids.ThreadID) {
		ids.ContextWindowID = recomputeContextWindowID(*ids)
	}
	if s := strings.TrimSpace(ov.RootTurnID); s != "" {
		ids.SaltedRootTurn = s
	}
	if s := strings.TrimSpace(ov.ParentThreadID); s != "" {
		ids.SaltedParentThread = s
	}
	if s := strings.TrimSpace(ov.ParentTurnID); s != "" {
		ids.SaltedParentTurn = s
	}
	if len(ov.TurnIDMap) > 0 {
		ids.TurnIDMap = ov.TurnIDMap
	}
	if len(ov.TurnHistory) > 0 {
		ids.TurnHistory = ov.TurnHistory
	}
}

func isUUIDv7AtLeastThread(candidate, threadID string) bool {
	pThr, vThr, okThr := parseUUIDBytes(threadID)
	if !okThr || vThr != 7 {
		return true
	}
	pCand, vCand, okCand := parseUUIDBytes(candidate)
	if !okCand || vCand != 7 {
		return false
	}
	return extractUUIDv7TimestampMs(pCand) >= extractUUIDv7TimestampMs(pThr)
}

func recomputeContextWindowID(ids turnIdentity) string {
	winID := ids.WindowID
	if winID == "" {
		winID = ids.ThreadID + ":" + itoaWindow(ids.WindowNumber)
	}
	var ctxTs int64
	if pThr, ver, ok := parseUUIDBytes(ids.ThreadID); ok && ver == 7 {
		thrTs := extractUUIDv7TimestampMs(pThr)
		if thrTs >= minPlausibleUUIDv7Ms {
			ctxTs = thrTs + int64(ids.WindowNumber)*1000
			if ids.TurnTimestampMs > thrTs && ctxTs >= ids.TurnTimestampMs {
				ctxTs = thrTs
			}
		}
	}
	return saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "ctxwin:"+winID, ctxTs, ids.NowMs)
}

func itoaWindow(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	v := n
	if v < 0 {
		v = 0
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
