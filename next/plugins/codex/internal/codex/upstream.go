package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// unsupportedFields are top-level request fields absent from `ResponsesApiRequest`
// (`codex-rs/codex-api/src/common.rs`) that the ChatGPT Codex backend rejects.
var unsupportedFields = []string{
	"max_output_tokens",
	"max_completion_tokens",
	"temperature",
	"top_p",
	"frequency_penalty",
	"presence_penalty",
	"user",
	"metadata",
	"safety_identifier",
	"truncation",
	"prompt_cache_retention",
	"stop_sequences",
	"chat_template_kwargs",
	"max_tool_calls",
	"background",
	"modalities",
	"audio",
	"prediction",
	"logprobs",
	"top_logprobs",
	"n",
	"response_format",
	"seed",
	"web_search_options",
	"conversation",
	"conversation_id",
	"moderation",
	"context_management",
	"previous_response_id",
	"generate",
	"reasoning_effort",
	"type",
}

// wsKeptFields are the unsupportedFields a WebSocket `response.create`
// keeps: `ResponseCreateWsRequest` carries them (codex-rs
// codex-api/src/common.rs), unlike the HTTP `ResponsesApiRequest`.
// `type` is the message tag WebSocket sets to "response.create".
var wsKeptFields = map[string]bool{"previous_response_id": true, "generate": true, "type": true}

// touchedTopLevelKeys are every top-level JSON member `codexBodyMode` can ever
// set, replace, or delete in `jsonedit.Doc`; large untouched top-level members
// outside this set are spliced zero-copy during `fieldOrder.apply` so multi-MiB
// extra fields are not copied twice.
var touchedTopLevelKeys = func() map[string]bool {
	m := make(map[string]bool, len(unsupportedFields)+20)
	for _, k := range unsupportedFields {
		m[k] = true
	}
	for _, k := range []string{
		"service_tier", "request_country", "tools", "parallel_tool_calls",
		"reasoning", "text", "type", "previous_response_id", "generate",
		"stream_options", "instructions", "input", "store", "stream",
		"tool_choice", "include", "prompt_cache_key", "client_metadata",
	} {
		m[k] = true
	}
	return m
}()

// PassHeaders matches `manifest.json` `passHeaders` on both Codex account
// types. Every header listed here is either populated with its salted/validated
// official value or explicitly cleared via `Upstream.RemoveHeader` so operator
// passthrough never leaks raw client headers.
var PassHeaders = []string{
	"session-id",
	"thread-id",
	"x-codex-window-id",
	"x-codex-turn-metadata",
	"x-codex-turn-state",
	"x-codex-parent-thread-id",
	"x-openai-subagent",
	"x-openai-memgen-request",
	"x-openai-internal-codex-responses-lite",
	// Read only to keep raw client values out (both are regenerated:
	// x-client-request-id is the salted thread id, x-codex-routing-hint
	// follows the mapped model).
	"x-client-request-id",
	"x-codex-routing-hint",
}

// baseAuthHeaders returns the base authorization and client-identity headers
// shared across Codex backend endpoints (used directly by `/wham/*` reset
// routes and extended by `/backend-api/codex/responses`).
func (p *Plugin) baseAuthHeaders(c credentials) map[string]string {
	a := p.agent(c)
	h := map[string]string{
		"authorization": "Bearer " + c.AccessToken,
		"originator":    a.Originator,
		"user-agent":    a.UserAgent,
	}
	if c.ChatGPTAccountID != "" {
		h["chatgpt-account-id"] = c.ChatGPTAccountID
	}
	if isFedRAMP(c.IDToken) {
		h[fedRAMPHeader] = "true"
	}
	return h
}

// Internal bridge header passed across the loopback bridge to
// `sub2api-codex-cli`, which reads and strips all `x-sub2api-*` headers before
// sending upstream.
const (
	// wsMaxConnsHeader caps the account's concurrent upstream WebSocket
	// connections (setting ws_max_connections); only on handshakes.
	wsMaxConnsHeader = "x-sub2api-codex-ws-max-conns"
)

// fedRAMPHeader marks the request of a FedRAMP ChatGPT account, as the Codex
// CLI does (codex-rs model-provider/src/bearer_auth_provider.rs).
const fedRAMPHeader = "x-openai-fedramp"

func setValidHeader(h map[string]string, key, val string) {
	if val != "" && paramoverride.ValidHeaderValue(val) {
		h[key] = val
	}
}

// responsesHeaders constructs the full header map of an official `codex-rs`
// `0.179.0` HTTP POST `/backend-api/codex/responses` request.
func (p *Plugin) responsesHeaders(c credentials, ids turnIdentity, info bodyInfo) map[string]string {
	headerSessionID := ids.HeaderSessionID
	if headerSessionID == "" {
		headerSessionID = ids.SessionID
	}
	h := p.baseAuthHeaders(c)
	h["version"] = OfficialVersion
	h["accept"] = "text/event-stream"
	h["content-type"] = "application/json"
	h["session-id"] = headerSessionID
	h["thread-id"] = ids.ThreadID
	h["x-client-request-id"] = ids.ThreadID
	h["x-codex-window-id"] = ids.WindowID
	h["x-codex-turn-metadata"] = info.turnMeta
	h["x-codex-beta-features"] = OfficialBetaFeatures
	h["x-codex-exclude"] = OfficialExclude
	h["x-codex-exclude-stream-fields"] = OfficialExcludeStreamFields
	setValidHeader(h, "x-codex-installation-id", ids.InstallationID)
	if !info.isGuardian {
		setValidHeader(h, "x-codex-routing-hint", routingHint(info.model, info.serviceTier))
	}
	setValidHeader(h, "x-openai-subagent", info.subagent)
	setValidHeader(h, "x-codex-parent-thread-id", info.parentThreadID)
	setValidHeader(h, "x-codex-turn-state", info.turnState)
	if info.memgenRequest {
		h["x-openai-memgen-request"] = "true"
	}
	if info.responsesLite {
		h["x-openai-internal-codex-responses-lite"] = "true"
	}
	setValidHeader(h, CookieHeader, info.cookieHeader)
	setValidHeader(h, ObsCtxHeader, info.obsCtxHeader)
	return h
}

// wsHandshakeHeaders are the values of the official WebSocket handshake
// (codex-rs core/src/client.rs build_websocket_headers + connect_websocket):
// the HTTP request's minus the body framing (accept, content-type), with no
// x-codex-turn-state (the helper owns it per connection, in
// client_metadata) and no responses-lite header (a client_metadata key on
// WebSocket), plus openai-beta. The helper decides the headers' order and
// presence on the wire; the plugin only gives the values.
func (p *Plugin) wsHandshakeHeaders(c credentials, ids turnIdentity, info bodyInfo) map[string]string {
	h := p.responsesHeaders(c, ids, info)
	for _, k := range []string{"accept", "content-type", "x-codex-turn-state", "x-openai-internal-codex-responses-lite"} {
		delete(h, k)
	}
	h["openai-beta"] = WebSocketBeta
	h[wsMaxConnsHeader] = strconv.Itoa(p.settings.Load().wsMaxConnections())
	return h
}

func (p *Plugin) responsesURL() string { return p.ep.ChatGPT + "/backend-api/codex/responses" }

func accountCredentials(acc *pluginv1.Account) (credentials, error) {
	if typ := acc.GetType(); !knownType(typ) {
		return credentials{}, status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), typ)
	}
	c, err := parseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return c, status.Errorf(codes.InvalidArgument, "account %d: parse credentials: %v", acc.GetId(), err)
	}
	if c.AccessToken == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no access_token; authorize it again / 账号没有 access_token，请重新授权", acc.GetId())
	}
	return c, nil
}

type messageContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type messageItem struct {
	ID          string           `json:"id,omitempty"`
	Type        string           `json:"type"`
	Role        string           `json:"role"`
	Content     []messageContent `json:"content"`
	Passthrough json.RawMessage  `json:"internal_chat_message_metadata_passthrough,omitempty"`
}

func roleMessageItem(role, text string) []byte {
	return roleMessageItemWithID(role, text, "")
}

func roleMessageItemWithID(role, text, itemID string) []byte {
	return roleMessageItemWithPassthrough(role, text, itemID, nil)
}

func roleMessageItemWithPassthrough(role, text, itemID string, passthrough []byte) []byte {
	return marshalJSONNoEscape(messageItem{
		ID:          itemID,
		Type:        "message",
		Role:        role,
		Content:     []messageContent{{Type: "input_text", Text: text}},
		Passthrough: passthrough,
	})
}

func userMessage(text string) []byte {
	item := roleMessageItem("user", text)
	out := make([]byte, 0, len(item)+2)
	out = append(out, '[')
	out = append(out, item...)
	out = append(out, ']')
	return out
}

// BuildUpstream implements pluginsdk.UpstreamBuilder.
//
// Every header of the plugin (responsesHeaders) is authoritative, written
// after the operator's header settings. Client Codex headers declared in
// PassHeaders are salted/validated into responsesHeaders or cleared via
// RemoveHeader when inactive; x-codex-turn-state is also listed in manifest
// accountBoundHeaders so the core drops it on failover to another account
// (CONTRACTS §141.4).
func (p *Plugin) BuildUpstream(ctx context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	c, err := accountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	var u *pluginsdk.Upstream
	ws := false
	switch proto := in.GetMeta().GetProtocol(); proto {
	case ProtocolResponses:
		u = pluginsdk.NewUpstream(http.MethodPost, p.responsesURL())
	case ProtocolResponsesWS:
		ws = true
		u = pluginsdk.NewUpstream(http.MethodGet, pluginsdk.WebSocketURL(p.responsesURL()))
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", proto)
	}
	// Every client goes through the same normalization (design D2), WebSocket
	// with the same salts and identity mapping as HTTP (D3).
	headers, body, err := p.buildPayloadWithContext(
		ctx,
		in,
		c,
		in.GetAccount(),
		in.GetAccount().GetId(),
		in.GetMeta().GetApiKeyId(),
		in.GetMeta().GetClientProtocol(),
		in.GetInboundHeaders(),
		in.GetBody(),
		true,
		ws,
		false,
	)
	if err != nil {
		return nil, err
	}
	u.HeaderMap(headers)
	for _, name := range PassHeaders {
		if headers[name] == "" {
			u.RemoveHeader(name)
		}
	}
	return u.Body(body).Model(upstreamModel(in)).Build()
}

func (p *Plugin) buildResponsesPayload(
	c credentials,
	accountID, apiKeyID int64,
	rawBody []byte,
) (map[string]string, []byte, error) {
	return p.buildResponsesPayloadWithHeaders(c, accountID, apiKeyID, nil, rawBody)
}

func (p *Plugin) buildResponsesPayloadWithHeaders(
	c credentials,
	accountID, apiKeyID int64,
	inboundHeaders map[string]string,
	rawBody []byte,
) (map[string]string, []byte, error) {
	return p.buildResponsesPayloadForClient(c, accountID, apiKeyID, "", inboundHeaders, rawBody, true)
}

func (p *Plugin) buildResponsesPayloadForClient(
	c credentials,
	accountID, apiKeyID int64,
	clientProtocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
	emulateClient bool,
) (map[string]string, []byte, error) {
	return p.buildPayload(c, accountID, apiKeyID, clientProtocol, inboundHeaders, rawBody, emulateClient, false)
}

// buildPayload builds the headers and body of one /responses request: the
// HTTP POST, or with ws the WebSocket handshake's header values and the
// turn's `response.create` message. Both share one identity derivation and
// one normalization.
func (p *Plugin) buildPayload(
	c credentials,
	accountID, apiKeyID int64,
	clientProtocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
	emulateClient, ws bool,
) (map[string]string, []byte, error) {
	return p.buildPayloadWithContext(context.Background(), nil, c, nil, accountID, apiKeyID, clientProtocol, inboundHeaders, rawBody, emulateClient, ws, false)
}

func (p *Plugin) buildPayloadWithForceSalted(
	c credentials,
	accountID, apiKeyID int64,
	clientProtocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
	emulateClient, ws, forceSalted bool,
) (map[string]string, []byte, error) {
	return p.buildPayloadWithContext(context.Background(), nil, c, nil, accountID, apiKeyID, clientProtocol, inboundHeaders, rawBody, emulateClient, ws, forceSalted)
}

// sanitizeStaleWSInboundHeaders drops stale HTTP-Upgrade `x-codex-turn-metadata`
// and `x-codex-turn-state` headers on subsequent WebSocket `response.create` frames
// (a frame continuing a previously recorded `previous_response_id`) so frozen
// handshake headers never leak prewarm/Turn-1 metadata onto later turns, while
// preserving a prewarm-opened socket's handshake metadata on the initial upgrade
// (`codex-rs` PR #67074).
func sanitizeStaleWSInboundHeaders(inboundHeaders map[string]string, ws bool, rawBody []byte, hasKnownPrevResp bool) map[string]string {
	if !ws || !hasKnownPrevResp || len(rawBody) == 0 || len(inboundHeaders) == 0 {
		return inboundHeaders
	}
	out := make(map[string]string, len(inboundHeaders))
	for k, v := range inboundHeaders {
		if strings.EqualFold(k, "x-codex-turn-metadata") || strings.EqualFold(k, "x-codex-turn-state") {
			continue
		}
		out[k] = v
	}
	return out
}

func (p *Plugin) buildPayloadWithContext(
	ctx context.Context,
	execReq *pluginv1.ExecuteRequest,
	c credentials,
	acc *pluginv1.Account,
	accountID, apiKeyID int64,
	clientProtocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
	emulateClient, ws, forceSalted bool,
) (map[string]string, []byte, error) {
	now := p.currentTime()
	nowMs := now.UnixMilli()
	s := p.settings.Load()
	a := p.agent(c)
	salt, baseInstID := accountFixedSalt(accountID, c.InstallationID)
	var sessFP string
	if execReq != nil && execReq.GetMeta() != nil {
		sessFP = execReq.GetMeta().GetSessionFingerprint()
	}
	rawIn := extractRawTurnInputsAt(rawBody, inboundHeaders, sessFP, nowMs)

	th := p.telemetry.Load()
	var (
		hookIn   UpstreamHookInput
		restored *TurnLineage
		dec      UpstreamDecoration
	)
	if th != nil {
		root := parseBytesReadOnly(rawBody)
		prevRespID := ""
		prewarm := false
		if ws {
			if pr := root.Get("previous_response_id"); pr.Type == gjson.String {
				prevRespID = strings.TrimSpace(pr.Str)
			}
			prewarm = root.Get("generate").Type == gjson.False
		}
		_, activeSeed := deriveActiveUserTurnSeed(rawBody, root)
		ident := p.accountIdentityFromCreds(acc, c)
		ident.AccountID = accountID
		ident.InstallationID = baseInstID
		hookIn = UpstreamHookInput{
			Request:              execReq,
			Account:              acc,
			Identity:             ident,
			InboundHeaders:       inboundHeaders,
			ApiKeyID:             apiKeyID,
			ClientProtocol:       clientProtocol,
			WebSocket:            ws,
			Prewarm:              prewarm,
			Now:                  now,
			Settings:             p.SettingsSnapshot(),
			Model:                cmp.Or(upstreamModel(execReq), strings.TrimSpace(root.Get("model").Str)),
			PreviousResponseID:   prevRespID,
			HasActiveUserMessage: activeSeed != "",
			RawThreadID:          rawIn.clientThr,
			RawSessionID:         rawIn.clientSess,
			RawTurnID:            rawIn.clientTurn,
			RawRootTurnID:        rawIn.rawRootTurn,
			RawParentThreadID:    rawIn.rawParentThread,
			RawParentTurnID:      rawIn.rawParentTurn,
		}
		if th.BeforeUpstream != nil {
			plan, err := th.BeforeUpstream(ctx, hookIn)
			if err != nil {
				return nil, nil, err
			}
			if plan.ForceSalted {
				forceSalted = true
			}
			restored = plan.Restored
			if ws && restored != nil && restored.ThreadID != "" {
				cleanedHdrs := sanitizeStaleWSInboundHeaders(inboundHeaders, ws, rawBody, true)
				if len(cleanedHdrs) != len(inboundHeaders) {
					inboundHeaders = cleanedHdrs
					hookIn.InboundHeaders = cleanedHdrs
					rawIn = extractRawTurnInputsAt(rawBody, inboundHeaders, sessFP, nowMs)
					hookIn.RawThreadID = rawIn.clientThr
					hookIn.RawSessionID = rawIn.clientSess
					hookIn.RawTurnID = rawIn.clientTurn
					hookIn.RawRootTurnID = rawIn.rawRootTurn
					hookIn.RawParentThreadID = rawIn.rawParentThread
					hookIn.RawParentTurnID = rawIn.rawParentTurn
				}
			}
		}
	}

	ids := deriveTurnIdentityFromInputs(salt, baseInstID, apiKeyID, rawIn, rawBody, nowMs, forceSalted, restored)
	ids.Originator = a.Originator
	ids.Sandbox, ids.ExplicitSandbox = sandboxForUserAgent(a.UserAgent)
	ids.TelemetryDisabled = !s.telemetryEnabled()

	effectiveBody := rawBody
	if th != nil && th.DecorateUpstream != nil {
		dec = th.DecorateUpstream(ctx, hookIn, lineageFromIdentity(ids))
		applyLineageOverride(&ids, dec.OverrideLineage)
		ids.ReplayTurnState = dec.ReplayTurnState
		ids.WSObsCtx = dec.WSObsCtxMeta
		ids.BackfillReasoning = dec.BackfillReasoning
		if dec.TransformRawBody != nil {
			effectiveBody = dec.TransformRawBody(rawBody)
		}
	}

	body, info, err := codexBodyMode(effectiveBody, inboundHeaders, clientProtocol, ids, nowMs, emulateClient, ws)
	if err != nil {
		return nil, nil, err
	}
	info.cookieHeader = strings.TrimSpace(dec.CookieHeader)
	info.obsCtxHeader = strings.TrimSpace(dec.ObsCtxHeader)

	var headers map[string]string
	if ws {
		headers = p.wsHandshakeHeaders(c, ids, info)
	} else {
		headers = p.responsesHeaders(c, ids, info)
	}
	if th != nil && th.AfterUpstream != nil {
		th.AfterUpstream(ctx, hookIn, FinalUpstreamSummary{
			Lineage:          lineageFromIdentity(ids),
			Model:            info.model,
			ServiceTier:      info.serviceTier,
			ReasoningEffort:  info.reasoningEffort,
			ReasoningSummary: info.reasoningSummary,
			RequestKind:      info.requestKind,
			ResponsesLite:    info.responsesLite,
			MemgenRequest:    info.memgenRequest,
			TurnState:        info.turnState,
			Headers:          headers,
		})
	}
	return headers, body, nil
}

func upstreamModel(in *pluginv1.ExecuteRequest) string {
	if in.GetMeta().GetClientProtocol() == ProtocolImages {
		return ""
	}
	return pluginsdk.RequestModel(in)
}

type bodyInfo struct {
	model            string
	serviceTier      string
	reasoningEffort  string
	reasoningSummary string
	turnMeta         string
	requestKind      string
	subagent         string
	parentThreadID   string
	turnState        string
	responsesLite    bool
	memgenRequest    bool
	isGuardian       bool
	cookieHeader     string
	obsCtxHeader     string
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// normalizeRequestCountry preserves top-level `request_country` when the
// inbound payload specified `null` or a two-letter ASCII ISO country code,
// normalizing `"XX"` to `null` (`codex-rs` `0.179.0` `protocol/src/request_country.rs`).
func normalizeRequestCountry(d *jsonedit.Doc, rc gjson.Result) {
	if !rc.Exists() || rc.Type == gjson.Null {
		return
	}
	if rc.Type == gjson.String {
		trimmed := strings.TrimSpace(rc.Str)
		if len(trimmed) == 2 && isASCIIAlpha(trimmed[0]) && isASCIIAlpha(trimmed[1]) {
			upper := strings.ToUpper(trimmed)
			if upper == "XX" {
				d.Replace(rc, []byte("null"))
				return
			}
			if rc.Str != upper {
				d.Replace(rc, []byte(strconv.Quote(upper)))
			}
			return
		}
	}
	d.Delete("request_country")
}

func normalizeServiceTier(d *jsonedit.Doc, st gjson.Result) string {
	if !st.Exists() {
		return ""
	}
	if st.Type != gjson.String {
		d.Delete("service_tier")
		return ""
	}
	switch t := strings.ToLower(strings.TrimSpace(st.Str)); t {
	case "fast", "priority":
		if st.Str != "priority" {
			d.Set("service_tier", []byte(`"priority"`))
		}
		return "priority"
	case "auto", "default", "flex":
		if st.Str != t {
			d.Set("service_tier", []byte(strconv.Quote(t)))
		}
		return t
	default:
		d.Delete("service_tier")
		return ""
	}
}

// codexBody rewrites a Responses JSON payload into the exact official
// `codex-rs` `0.179.0` `ResponsesApiRequest` HTTP shape in a single `jsonedit` pass.
func codexBody(body []byte) ([]byte, error) {
	ids := deriveTurnIdentity(0, 0, body)
	out, _, err := codexBodyWithIdentity(body, ids)
	return out, err
}

func codexBodyWithIdentity(body []byte, ids turnIdentity) ([]byte, bodyInfo, error) {
	return codexBodyWithIdentityAt(body, ids, 0)
}

func codexBodyWithIdentityAt(body []byte, ids turnIdentity, nowMs int64) ([]byte, bodyInfo, error) {
	return codexBodyWithIdentityAndHeadersAt(body, nil, ids, nowMs)
}

func codexBodyWithIdentityAndHeadersAt(
	body []byte,
	inboundHeaders map[string]string,
	ids turnIdentity,
	nowMs int64,
) ([]byte, bodyInfo, error) {
	return codexBodyFull(body, inboundHeaders, "", ids, nowMs, false)
}

func codexBodyFull(
	body []byte,
	inboundHeaders map[string]string,
	clientProtocol string,
	ids turnIdentity,
	nowMs int64,
	emulateClient bool,
) ([]byte, bodyInfo, error) {
	return codexBodyMode(body, inboundHeaders, clientProtocol, ids, nowMs, emulateClient, false)
}

// codexBodyMode is codexBodyFull for HTTP (`ResponsesApiRequest`) or, with
// ws, for a WebSocket turn: the official `ResponseCreateWsRequest` message
// (`{"type":"response.create",...}` in its field order, keeping
// previous_response_id and generate, the WebSocket client_metadata keys).
func codexBodyMode(
	body []byte,
	inboundHeaders map[string]string,
	clientProtocol string,
	ids turnIdentity,
	nowMs int64,
	emulateClient, ws bool,
) ([]byte, bodyInfo, error) {
	d, err := jsonedit.Parse(body)
	if err != nil || !d.Root().IsObject() {
		return nil, bodyInfo{}, status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	root := d.Root()

	model := strings.TrimSpace(root.Get("model").Str)
	profile := modelProfileFor(model)
	serviceTier := normalizeServiceTier(d, root.Get("service_tier"))
	normalizeRequestCountry(d, root.Get("request_country"))
	if toolsField := root.Get("tools"); toolsField.Exists() && !toolsField.IsArray() {
		d.Delete("tools")
	}
	if pco := root.Get("prompt_cache_options"); pco.Exists() && !pco.IsObject() {
		d.Delete("prompt_cache_options")
	}
	if ap := root.Get("access_programs"); ap.Exists() && ap.Type != gjson.Null && !ap.IsObject() {
		d.Delete("access_programs")
	}

	hasCodexTurnMeta := strings.TrimSpace(root.Get("client_metadata.x-codex-turn-metadata").Str) != "" ||
		inboundHeader(inboundHeaders, "x-codex-turn-metadata") != ""
	explicitLiteOff := explicitResponsesLiteDisabled(root, inboundHeaders)
	inferredLite := !explicitLiteOff && ((root.Get("reasoning").IsObject() && strings.EqualFold(strings.TrimSpace(root.Get("reasoning.context").Str), "all_turns")) ||
		inputHasAdditionalTools(root.Get("input")))

	var (
		atItem   []byte
		useRLite bool
	)
	populateDefaults := emulateClient && shouldCompleteConversationalDefaults(root, inboundHeaders, clientProtocol)
	if populateDefaults {
		if !explicitLiteOff {
			if inputHasAdditionalTools(root.Get("input")) {
				useRLite = true
				d.Delete("tools")
			} else if canAutoEnableResponsesLite(root, profile) {
				if builtAT, ok := buildRLiteAdditionalTools(root.Get("tools"), ids.ThreadID); ok {
					atItem = builtAT
					d.Delete("tools")
					useRLite = true
				}
			}
		}
		if useRLite {
			d.Set("parallel_tool_calls", []byte("false"))
		}
	}
	reasoningEffort, reasoningSummary := sanitizeAndApplyReasoningAndText(
		d, root, profile, populateDefaults, useRLite, inferredLite, hasCodexTurnMeta,
	)

	prewarm := ws && root.Get("generate").Type == gjson.False
	hasPrevResp := false
	if ws {
		if pr := root.Get("previous_response_id"); pr.Type == gjson.String && strings.TrimSpace(pr.Str) != "" {
			hasPrevResp = true
		}
	}
	mergedMeta := mergeClientMetadata(root.Get("client_metadata"), inboundHeaders, ids, model, reasoningEffort, inferredLite || useRLite, nowMs, ws, prewarm, hasPrevResp)
	if mergedMeta.IsGuardian {
		d.Delete("service_tier")
		serviceTier = ""
	}

	for _, f := range unsupportedFields {
		if !ws || !wsKeptFields[f] {
			d.Delete(f)
		}
	}
	if ws {
		d.Set("type", []byte(`"response.create"`))
		if v := root.Get("previous_response_id"); v.Exists() && (v.Type != gjson.String || strings.TrimSpace(v.Str) == "") {
			d.Delete("previous_response_id")
		}
		if v := root.Get("generate"); v.Exists() && v.Type != gjson.True && v.Type != gjson.False {
			d.Delete("generate")
		}
	}

	// In `codex-rs`, `StreamOptions` only carries `reasoning_summary_delivery: "sequential_cutoff"`
	// when `reasoning.summary` is active (`core/src/client.rs:1453-1458`); strip any other value or extra keys.
	if so := root.Get("stream_options"); so.Exists() {
		rsd := so.Get("reasoning_summary_delivery")
		omitForEmptySummary := (emulateClient || root.Get("reasoning").Exists()) && reasoningSummary == ""
		if !omitForEmptySummary && so.IsObject() && rsd.Type == gjson.String && strings.EqualFold(strings.TrimSpace(rsd.Str), "sequential_cutoff") {
			d.Replace(so, []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
		} else {
			d.Delete("stream_options")
		}
	}

	// Top-level `instructions` does not exist on `ResponsesApiRequest`:
	// non-empty `instructions` becomes a `developer` `ResponseItem::Message`
	// in `input` with deterministic UUIDv5 ID (`core/src/client.rs:1416-1424`),
	// and `instructions` is deleted.
	firstTurnID, perElemTurnID := planInputTurnIDs(body, root.Get("input"), ids, prewarm)
	var devPrefix []byte
	if instr := root.Get("instructions"); instr.Exists() {
		if instr.Type == gjson.String && instr.Str != "" {
			msgID := "msg_" + threadContentUUIDv5(ids.ThreadID, []byte(instr.Str))
			ptRaw := buildDeveloperTextPassthroughJSON(instr.Str, firstTurnID, threadPrefixTimestampMs(ids), mergedMeta.ResponsesLite)
			devPrefix = roleMessageItemWithPassthrough("developer", instr.Str, msgID, ptRaw)
		}
		d.Delete("instructions")
	}

	finalInput := buildRewrittenInput(body, root.Get("input"), atItem, devPrefix, ids, firstTurnID, perElemTurnID, mergedMeta.ResponsesLite)
	if inField := root.Get("input"); inField.Exists() {
		d.Replace(inField, []byte("null"))
	} else {
		d.Set("input", []byte("null"))
	}

	d.Set("store", []byte("false"))
	d.Set("stream", []byte("true"))

	normalizeToolChoice(d, root.Get("tool_choice"))
	if useRLite || mergedMeta.ResponsesLite {
		d.Set("parallel_tool_calls", []byte("false"))
	} else if ptc := root.Get("parallel_tool_calls"); ptc.Type != gjson.True && ptc.Type != gjson.False {
		d.Set("parallel_tool_calls", []byte("false"))
	}

	rewriteInclude(d, root.Get("include"))

	// Uses account-salted `PromptCacheKey` (`SessionID` by default, or salted custom key).
	d.Set("prompt_cache_key", []byte(strconv.Quote(ids.PromptCacheKey)))
	d.Set("client_metadata", mergedMeta.ClientMetaJSON)

	order := &httpFieldOrder
	if ws {
		order = &wsFieldOrder
	}
	// Strip any unknown third-party top-level JSON fields outside the official
	// HTTP `ResponsesApiRequest` / WS `ResponseCreateWsRequest` schema.
	var unknownTopKeys []string
	root.ForEach(func(k, _ gjson.Result) bool {
		if _, ok := order.rank[k.Str]; !ok && !touchedTopLevelKeys[k.Str] {
			unknownTopKeys = append(unknownTopKeys, k.Str)
		}
		return true
	})
	for _, uk := range unknownTopKeys {
		d.Delete(uk)
	}

	var stashed map[string][]byte
	if len(body) > 65536 {
		var keyCounts map[string]int
		root.ForEach(func(k, v gjson.Result) bool {
			if _, allowed := order.rank[k.Str]; allowed && len(v.Raw) > 4096 && !touchedTopLevelKeys[k.Str] {
				if keyCounts == nil {
					keyCounts = make(map[string]int, 4)
				}
				keyCounts[k.Str]++
			}
			return true
		})
		if len(keyCounts) > 0 {
			stashed = make(map[string][]byte, len(keyCounts))
			root.ForEach(func(k, v gjson.Result) bool {
				if keyCounts[k.Str] == 1 && len(v.Raw) > 4096 && !touchedTopLevelKeys[k.Str] {
					stashed[k.Str] = sliceOfResult(body, v)
					d.Replace(v, []byte("null"))
				}
				return true
			})
		}
	}

	metaOut, err := d.Bytes()
	if err != nil {
		return nil, bodyInfo{}, status.Error(codes.InvalidArgument, err.Error())
	}
	out := order.applyWithStashed(metaOut, finalInput, stashed)
	return out, bodyInfo{
		model:            model,
		serviceTier:      serviceTier,
		reasoningEffort:  reasoningEffort,
		reasoningSummary: reasoningSummary,
		turnMeta:         mergedMeta.HeaderTurnMeta,
		requestKind:      mergedMeta.RequestKind,
		subagent:         mergedMeta.Subagent,
		parentThreadID:   mergedMeta.ParentThreadID,
		turnState:        mergedMeta.TurnState,
		responsesLite:    mergedMeta.ResponsesLite,
		memgenRequest:    mergedMeta.MemgenRequest,
		isGuardian:       mergedMeta.IsGuardian,
	}, nil
}

func normalizeToolChoice(d *jsonedit.Doc, tc gjson.Result) {
	if !tc.Exists() || tc.Type == gjson.Null {
		d.Set("tool_choice", []byte(`"auto"`))
		return
	}
	if tc.Type == gjson.String {
		switch norm := strings.ToLower(strings.TrimSpace(tc.Str)); norm {
		case "auto", "none", "required":
			if tc.Str != norm {
				d.Replace(tc, []byte(strconv.Quote(norm)))
			}
			return
		}
	} else if tc.IsObject() && strings.TrimSpace(tc.Get("type").Str) != "" {
		return
	}
	d.Set("tool_choice", []byte(`"auto"`))
}

func isValidEncryptedContentIncludeItem(s string) bool {
	prefix, ok := strings.CutSuffix(s, ".encrypted_content")
	if !ok || len(prefix) == 0 || prefix[0] == '.' || prefix[len(prefix)-1] == '.' {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.') {
			return false
		}
		if c == '.' && i > 0 && prefix[i-1] == '.' {
			return false
		}
	}
	return true
}

func rewriteInclude(d *jsonedit.Doc, inc gjson.Result) {
	const reqItem = "reasoning.encrypted_content"
	if !inc.IsArray() {
		d.Set("include", []byte(`["reasoning.encrypted_content"]`))
		return
	}
	var items []string
	hasEncrypted := false
	changed := false
	inc.ForEach(func(_, v gjson.Result) bool {
		if v.Type != gjson.String {
			changed = true
			return true
		}
		trimmed := strings.TrimSpace(v.Str)
		if trimmed != v.Str {
			changed = true
		}
		if !isValidEncryptedContentIncludeItem(trimmed) {
			changed = true
			return true
		}
		if slices.Contains(items, trimmed) {
			changed = true
			return true
		}
		if trimmed == reqItem {
			hasEncrypted = true
		}
		items = append(items, trimmed)
		return true
	})
	if !hasEncrypted {
		items = append(items, reqItem)
		changed = true
	}
	if !changed {
		return
	}
	raw, _ := json.Marshal(items)
	d.Replace(inc, raw)
}

func threadBaseTimestampID(ids turnIdentity) string {
	return cmp.Or(ids.ThreadID, ids.LogicalThreadID)
}

func threadPrefixTimestampMs(ids turnIdentity) int64 {
	if parsed, ver, ok := parseUUIDBytes(threadBaseTimestampID(ids)); ok && ver == 7 {
		if thrTs := extractUUIDv7TimestampMs(parsed); thrTs >= minPlausibleUUIDv7Ms {
			ts := thrTs + 1
			if ids.TurnTimestampMs >= thrTs && ts > ids.TurnTimestampMs {
				ts = thrTs
			}
			return ts
		}
	}
	return ids.TurnTimestampMs
}

func threadItemTimestampMs(ids turnIdentity, idx int) int64 {
	if parsed, ver, ok := parseUUIDBytes(threadBaseTimestampID(ids)); ok && ver == 7 {
		if thrTs := extractUUIDv7TimestampMs(parsed); thrTs >= minPlausibleUUIDv7Ms {
			ts := thrTs + 2 + int64(idx)
			if ids.TurnTimestampMs >= thrTs && ts > ids.TurnTimestampMs {
				ts = ids.TurnTimestampMs
			}
			return ts
		}
	}
	return ids.TurnTimestampMs
}

func statelessHistoricalUserTurnID(ids turnIdentity, uIdx int, src []byte, userItem gjson.Result) string {
	logicalThr := cmp.Or(ids.LogicalThreadID, ids.ThreadID)
	seed := "uturn:" + strconv.Itoa(uIdx) + ":" + userTurnItemDigest(src, userItem)
	turnExplicitTs := ids.StatelessTurnTs
	if !ids.HasClientTurnStartMs {
		if parsedThr, ver, ok := parseUUIDBytes(logicalThr); ok && ver == 7 {
			if thrTs := extractUUIDv7TimestampMs(parsedThr); thrTs >= minPlausibleUUIDv7Ms {
				turnExplicitTs = thrTs + int64(ids.WindowNumber)*1000 + 100 + int64(uIdx)*1000
			}
		}
	}
	cand := saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "turn:"+logicalThr+":"+seed, turnExplicitTs, ids.NowMs)
	if len(ids.TurnIDMap) > 0 {
		if mapped, ok := ids.TurnIDMap[strings.ToLower(cand)]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
	}
	return clampItemUUIDv7ToThread(cand, ids)
}

// planInputTurnIDs computes per-element turn IDs for missing-passthrough items
// so historical messages in multi-turn conversations keep the `turn_id` of the
// turn that created them (preserving byte-for-byte prefix cache stability).
func planInputTurnIDs(src []byte, input gjson.Result, ids turnIdentity, prewarm bool) (firstTurnID string, perElemTurnID []string) {
	if prewarm {
		return "", nil
	}
	if !input.IsArray() {
		return ids.TurnID, nil
	}
	type userTurnMark struct {
		idx  int
		item gjson.Result
	}
	var marks []userTurnMark
	total := 0
	input.ForEach(func(_, item gjson.Result) bool {
		if isActiveUserTurnItem(src, item) {
			marks = append(marks, userTurnMark{idx: total, item: item})
		}
		total++
		return true
	})
	if len(marks) <= 1 {
		return ids.TurnID, nil
	}
	turnIDs := make([]string, len(marks))
	for k := 0; k < len(marks)-1; k++ {
		if k < len(ids.TurnHistory) && strings.TrimSpace(ids.TurnHistory[k]) != "" {
			turnIDs[k] = strings.TrimSpace(ids.TurnHistory[k])
		} else {
			turnIDs[k] = statelessHistoricalUserTurnID(ids, k, src, marks[k].item)
		}
	}
	turnIDs[len(marks)-1] = ids.TurnID

	perElemTurnID = make([]string, total)
	curTurn := turnIDs[0]
	nextMark := 1
	for i := 0; i < total; i++ {
		if nextMark < len(marks) && i == marks[nextMark].idx {
			curTurn = turnIDs[nextMark]
			nextMark++
		}
		perElemTurnID[i] = curTurn
	}
	return turnIDs[0], perElemTurnID
}

func buildRewrittenInput(
	src []byte,
	input gjson.Result,
	atItem []byte,
	devPrefix []byte,
	ids turnIdentity,
	firstTurnID string,
	perElemTurnID []string,
	responsesLite bool,
) []byte {
	leadDevs := collectNonEmptyItems(atItem, devPrefix)

	switch {
	case !input.Exists() || input.Type == gjson.Null:
		return joinJSONArray(leadDevs)

	case input.Type == gjson.String:
		rawStrLiteral := sliceOfResult(src, input)
		if len(rawStrLiteral) <= 1024 && strings.TrimSpace(input.Str) == "" {
			return joinJSONArray(leadDevs)
		}
		itemTsMs := threadItemTimestampMs(ids, 0)
		userID := "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "msg_input:0:"+bodyDigestSeed(rawStrLiteral), itemTsMs, ids.NowMs)
		userItem := rawTextMessageItemWithID("user", rawStrLiteral, input.Str, userID, firstTurnID, itemTsMs, responsesLite)
		items := collectNonEmptyItems(append(slices.Clone(leadDevs), userItem)...)
		return joinJSONArray(items)

	case input.IsObject():
		objSlice := sliceOfResult(src, input)
		editedObj, err := jsonedit.Edit(objSlice, func(sub *jsonedit.Doc) {
			rewriteInputElement(sub, objSlice, sub.Root(), 0, firstTurnID, ids, responsesLite)
		})
		if err != nil {
			editedObj = objSlice
		}
		items := collectNonEmptyItems(append(slices.Clone(leadDevs), editedObj)...)
		return joinJSONArray(items)

	case input.IsArray():
		arrSlice := sliceOfResult(src, input)
		editedArr, err := jsonedit.Edit(arrSlice, func(sub *jsonedit.Doc) {
			idx := 0
			jsonedit.EachElement(sub.Root(), func(item gjson.Result) {
				elemTurn := firstTurnID
				if idx < len(perElemTurnID) {
					elemTurn = perElemTurnID[idx]
				}
				rewriteInputElement(sub, arrSlice, item, idx, elemTurn, ids, responsesLite)
				idx++
			})
		})
		if err != nil {
			editedArr = arrSlice
		}
		return prependItemsToJSONArray(leadDevs, editedArr)

	default:
		return sliceOfResult(src, input)
	}
}

// parseBytesReadOnly parses `b` with gjson without copying `b` into a heap string.
// Callers must not mutate `b` while inspecting the returned `gjson.Result`.
func parseBytesReadOnly(b []byte) gjson.Result {
	if len(b) == 0 {
		return gjson.Result{}
	}
	return gjson.Parse(unsafe.String(unsafe.SliceData(b), len(b)))
}

func rawTextMessageItemWithID(
	role string,
	rawJSONString []byte,
	decodedText, itemID, effTurnID string,
	itemTsMs int64,
	responsesLite bool,
) []byte {
	var ptRaw []byte
	if role == "developer" || role == "system" {
		ptRaw = buildDeveloperTextPassthroughJSON(decodedText, effTurnID, itemTsMs, responsesLite)
	} else {
		k, m := classifyUserTextKindAndMeta(decodedText)
		var metas []json.RawMessage
		if responsesLite {
			metas = []json.RawMessage{m}
		}
		ptRaw = marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, []string{k}, metas, responsesLite)
	}
	prefix := `{"id":` + strconv.Quote(itemID) + `,"type":"message","role":` + strconv.Quote(role) + `,"content":[{"type":"input_text","text":`
	const mid = `}],"internal_chat_message_metadata_passthrough":`
	out := make([]byte, 0, len(prefix)+len(rawJSONString)+len(mid)+len(ptRaw)+1)
	out = append(out, prefix...)
	out = append(out, rawJSONString...)
	out = append(out, mid...)
	out = append(out, ptRaw...)
	out = append(out, '}')
	return out
}

func offsetInBytes(src []byte, raw string) (int, bool) {
	if len(raw) == 0 || len(src) == 0 {
		return 0, false
	}
	off := int(uintptr(unsafe.Pointer(unsafe.StringData(raw))) - uintptr(unsafe.Pointer(unsafe.SliceData(src))))
	return off, off >= 0 && off <= len(src)-len(raw)
}

func sliceOfResult(src []byte, r gjson.Result) []byte {
	if off, ok := offsetInBytes(src, r.Raw); ok {
		return src[off : off+len(r.Raw)]
	}
	if r.Index > 0 && r.Index+len(r.Raw) <= len(src) {
		return src[r.Index : r.Index+len(r.Raw)]
	}
	return []byte(r.Raw)
}

func rewriteInputElement(
	d *jsonedit.Doc,
	src []byte,
	item gjson.Result,
	idx int,
	effTurnID string,
	ids turnIdentity,
	responsesLite bool,
) {
	if role, ok := systemRole(item); ok {
		d.Replace(role, []byte(`"developer"`))
	}
	finalID := rewriteInputItemID(d, src, item, idx, ids)
	rewriteInputPassthrough(d, item, idx, finalID, effTurnID, ids, responsesLite)
}

func toolOutputItemPrefix(itemType string) string {
	switch itemType {
	case "function_call_output":
		return "fco_"
	case "custom_tool_call_output":
		return "ctco_"
	case "mcp_tool_call_output":
		return "mtco_"
	case "local_shell_call_output":
		return "lsco_"
	case "tool_search_output":
		return "tso_"
	default:
		return ""
	}
}

func splitClientItemID(raw string) (prefix, uuidPart string, ok bool) {
	for _, p := range []string{"msg_input_", "msg_", "at_", "cu_", "ctco_", "mtco_", "lsco_", "fco_", "tso_"} {
		if strings.HasPrefix(raw, p) {
			return p, raw[len(p):], true
		}
	}
	return "", "", false
}

func defaultClientItemID(src []byte, item gjson.Result, idx int, ids turnIdentity) string {
	typ := item.Get("type").Str
	if pfx := toolOutputItemPrefix(typ); pfx != "" {
		seed := pfx + strconv.Itoa(idx) + ":" + item.Get("call_id").Str + ":" + bodyDigestSeed(sliceOfResult(src, item))
		return pfx + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, seed, threadItemTimestampMs(ids, idx), ids.NowMs)
	}
	switch typ {
	case "additional_tools":
		toolsRaw := compactOrRawJSON([]byte(item.Get("tools").Raw))
		return "at_" + threadContentUUIDv5(ids.ThreadID, toolsRaw)
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			content := item.Get("content")
			if content.Type == gjson.String && len(content.Raw) <= bodyHashSampleBytes {
				return "msg_" + threadContentUUIDv5(ids.ThreadID, []byte(content.Str))
			}
			if content.IsArray() && len(content.Raw) <= bodyHashSampleBytes {
				return "msg_" + threadContentUUIDv5(ids.ThreadID, []byte(extractMessageInputText(content)))
			}
			return "msg_" + threadContentUUIDv5(ids.ThreadID, []byte(bodyDigestSeed(sliceOfResult(src, item))))
		case "user":
			seed := "msg_input:" + strconv.Itoa(idx) + ":" + bodyDigestSeed(sliceOfResult(src, item))
			return "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, seed, threadItemTimestampMs(ids, idx), ids.NowMs)
		}
	}
	return ""
}

func compactOrRawJSON(raw []byte) []byte {
	var buf bytes.Buffer
	if len(raw) > 0 && json.Compact(&buf, raw) == nil {
		return buf.Bytes()
	}
	return raw
}

func isClientAllocatedInputItem(item gjson.Result) bool {
	if enc := item.Get("encrypted_content"); enc.Exists() && enc.Type != gjson.Null {
		return false
	}
	if encArgs := item.Get("encrypted_function_args"); encArgs.Exists() && encArgs.Type != gjson.Null {
		return false
	}
	typ := item.Get("type").Str
	if toolOutputItemPrefix(typ) != "" {
		return true
	}
	switch typ {
	case "additional_tools", "configuration_update":
		return true
	case "", "message":
		switch item.Get("role").Str {
		case "user", "developer", "system":
			return true
		}
	}
	return false
}

func recomputeClientItemUUIDv5(prefix, uuidPart string, item gjson.Result, ids turnIdentity) string {
	switch prefix {
	case "msg_":
		txt := extractMessageInputText(item.Get("content"))
		if ids.RawClientThreadID != "" && strings.EqualFold(uuidPart, threadContentUUIDv5(ids.RawClientThreadID, []byte(txt))) {
			return threadContentUUIDv5(ids.ThreadID, []byte(txt))
		}
		if txt != "" {
			return threadContentUUIDv5(ids.ThreadID, []byte(txt))
		}
	case "at_":
		if toolsRes := item.Get("tools"); toolsRes.Exists() {
			raw := []byte(toolsRes.Raw)
			if ids.RawClientThreadID != "" && strings.EqualFold(uuidPart, threadContentUUIDv5(ids.RawClientThreadID, raw)) {
				return threadContentUUIDv5(ids.ThreadID, raw)
			}
			compacted := compactOrRawJSON(raw)
			return threadContentUUIDv5(ids.ThreadID, compacted)
		}
	}
	return saltedUUIDv5(ids.Salt, ids.ApiKeyID, uuidPart)
}

func extractMessageInputText(content gjson.Result) string {
	if content.Type == gjson.String {
		return content.Str
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	content.ForEach(func(_, part gjson.Result) bool {
		if t := part.Get("text"); t.Type == gjson.String {
			sb.WriteString(t.Str)
		}
		return true
	})
	return sb.String()
}

func collectNonEmptyItems(items ...[]byte) [][]byte {
	var out [][]byte
	for _, it := range items {
		if len(it) > 0 {
			out = append(out, it)
		}
	}
	return out
}

func joinJSONArray(items [][]byte) []byte {
	if len(items) == 0 {
		return []byte("[]")
	}
	total := 2 + len(items) - 1
	for _, it := range items {
		total += len(it)
	}
	out := make([]byte, 0, total)
	out = append(out, '[')
	for i, it := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, it...)
	}
	out = append(out, ']')
	return out
}

func prependItemsToJSONArray(items [][]byte, arr []byte) []byte {
	if len(items) == 0 {
		return arr
	}
	trimmed := bytes.TrimSpace(arr)
	inner := bytes.TrimSpace(trimmed[1 : len(trimmed)-1])
	if len(inner) == 0 {
		return joinJSONArray(items)
	}
	total := 2 + len(inner)
	for _, it := range items {
		total += len(it) + 1
	}
	out := make([]byte, 0, total)
	out = append(out, '[')
	for _, it := range items {
		out = append(out, it...)
		out = append(out, ',')
	}
	out = append(out, inner...)
	out = append(out, ']')
	return out
}

func systemRole(item gjson.Result) (gjson.Result, bool) {
	role := item.Get("role")
	return role, role.Type == gjson.String && role.Str == "system"
}

// BuildTestRequest implements pluginsdk.Platform using the exact same official
// `codex-rs` `0.179.0` payload and header construction as live `BuildUpstream`
// traffic, routed through `sub2api-codex-cli` (with HTTP zstd compression).
func (p *Plugin) BuildTestRequest(ctx context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	c, err := accountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(in.GetModel())
	if model == "" {
		model = DefaultTestModel
	}
	seed := map[string]any{
		"model": model,
		"input": json.RawMessage(userMessage("ping")),
	}
	protocols := in.GetProtocols()
	i := slices.IndexFunc(protocols, func(p string) bool {
		return p == ProtocolResponses || p == ProtocolChat || p == ProtocolImages
	})
	switch {
	case len(protocols) == 0:
	case i < 0:
		return nil, status.Errorf(codes.FailedPrecondition, "no test request for protocols %v", protocols)
	case protocols[i] == ProtocolImages:
		seed["model"] = ImageChatModel
		seed["input"] = json.RawMessage(userMessage("a small white dot"))
		seed["tools"] = []map[string]any{{"type": "image_generation", "model": model, "output_format": "png", "quality": "low"}}
		seed["tool_choice"] = map[string]string{"type": "image_generation"}
	}
	rawSeed, _ := json.Marshal(seed)
	urlStr := p.responsesURL()
	headers, body, err := p.buildResponsesPayloadForClient(c, in.GetAccount().GetId(), 0, "", nil, rawSeed, false)
	if err != nil {
		return nil, err
	}
	p.decorateAuxHeaders(ctx, AuxRequestTest, in.GetAccount(), c, http.MethodPost, urlStr, model, headers)
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           urlStr,
		Headers:       headers,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: ProtocolResponses,
	}, nil
}
