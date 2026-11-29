package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// unsupportedFields are top-level request fields absent from `ResponsesApiRequest`
// and `ResponseCreateWsRequest` (`codex-rs/codex-api/src/common.rs:407-504`) that
// the ChatGPT Codex backend rejects.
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
}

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
	"traceparent",
	"tracestate",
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
	return h
}

// responsesHeaders constructs the full header map of an official `codex-rs`
// `0.172.0` `/backend-api/codex/responses` request (HTTP POST or WebSocket
// handshake).
func (p *Plugin) responsesHeaders(
	c credentials,
	ids turnIdentity,
	info bodyInfo,
	ws bool,
) map[string]string {
	headerSessionID := ids.HeaderSessionID
	if headerSessionID == "" {
		headerSessionID = ids.SessionID
	}
	h := p.baseAuthHeaders(c)
	h["version"] = OfficialVersion
	h["session-id"] = headerSessionID
	h["thread-id"] = ids.ThreadID
	h["x-client-request-id"] = ids.ThreadID
	h["x-codex-window-id"] = ids.WindowID
	h["x-codex-turn-metadata"] = info.turnMeta
	h["x-codex-beta-features"] = OfficialBetaFeatures
	h["x-codex-exclude"] = OfficialExclude
	h["x-codex-exclude-stream-fields"] = OfficialExcludeStreamFields
	if hint := routingHint(info.model, info.serviceTier); hint != "" && paramoverride.ValidHeaderValue(hint) {
		h["x-codex-routing-hint"] = hint
	}
	if info.subagent != "" && paramoverride.ValidHeaderValue(info.subagent) {
		h["x-openai-subagent"] = info.subagent
	}
	if info.memgenRequest {
		h["x-openai-memgen-request"] = "true"
	}
	if info.parentThreadID != "" && paramoverride.ValidHeaderValue(info.parentThreadID) {
		h["x-codex-parent-thread-id"] = info.parentThreadID
	}
	if ws {
		h["openai-beta"] = WebSocketBeta
	} else {
		h["accept"] = "text/event-stream"
		h["content-type"] = "application/json"
		if info.traceparent != "" && paramoverride.ValidHeaderValue(info.traceparent) {
			h["traceparent"] = info.traceparent
		}
		if info.tracestate != "" && paramoverride.ValidHeaderValue(info.tracestate) {
			h["tracestate"] = info.tracestate
		}
		if info.turnState != "" && paramoverride.ValidHeaderValue(info.turnState) {
			h["x-codex-turn-state"] = info.turnState
		}
		if info.responsesLite {
			h["x-openai-internal-codex-responses-lite"] = "true"
		}
	}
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
	ID      string           `json:"id,omitempty"`
	Type    string           `json:"type"`
	Role    string           `json:"role"`
	Content []messageContent `json:"content"`
}

func roleMessageItem(role, text string) []byte {
	return roleMessageItemWithID(role, text, "")
}

func roleMessageItemWithID(role, text, itemID string) []byte {
	b, _ := json.Marshal(messageItem{
		ID:      itemID,
		Type:    "message",
		Role:    role,
		Content: []messageContent{{Type: "input_text", Text: text}},
	})
	return b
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
func (p *Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	c, err := accountCredentials(in.GetAccount())
	if err != nil {
		return nil, err
	}
	u, ws, err := p.transport(in.GetMeta().GetProtocol())
	if err != nil {
		return nil, err
	}
	headers, body, err := p.buildResponsesPayloadWithHeaders(
		c,
		in.GetAccount().GetId(),
		in.GetMeta().GetApiKeyId(),
		in.GetInboundHeaders(),
		in.GetMeta().GetSessionFingerprint(),
		in.GetBody(),
		ws,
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
	ws bool,
) (map[string]string, []byte, error) {
	return p.buildResponsesPayloadWithHeaders(c, accountID, apiKeyID, nil, "", rawBody, ws)
}

func (p *Plugin) buildResponsesPayloadWithHeaders(
	c credentials,
	accountID, apiKeyID int64,
	inboundHeaders map[string]string,
	sessionFP string,
	rawBody []byte,
	ws bool,
) (map[string]string, []byte, error) {
	nowMs := p.currentTime().UnixMilli()
	a := p.agent(c)
	ids := deriveTurnIdentityFull(accountID, apiKeyID, c.InstallationID, inboundHeaders, sessionFP, rawBody, ws, nowMs)
	ids.Sandbox, ids.ExplicitSandbox = sandboxForUserAgent(a.UserAgent)
	body, info, err := codexBodyWithIdentityAndHeadersAt(rawBody, inboundHeaders, ws, ids, nowMs)
	if err != nil {
		return nil, nil, err
	}
	headers := p.responsesHeaders(c, ids, info, ws)
	return headers, body, nil
}

func upstreamModel(in *pluginv1.ExecuteRequest) string {
	switch in.GetMeta().GetClientProtocol() {
	case ProtocolImages, ProtocolImagesEdit:
		return ""
	}
	return pluginsdk.RequestModel(in)
}

func (p *Plugin) transport(protocol string) (u *pluginsdk.Upstream, ws bool, err error) {
	switch protocol {
	case ProtocolResponses:
		return pluginsdk.NewUpstream(http.MethodPost, p.responsesURL()), false, nil
	case ProtocolResponsesWS:
		return pluginsdk.NewUpstream(http.MethodGet, pluginsdk.WebSocketURL(p.responsesURL())), true, nil
	default:
		return nil, false, status.Errorf(codes.InvalidArgument, "unsupported upstream protocol %q", protocol)
	}
}

type bodyInfo struct {
	model          string
	serviceTier    string
	turnMeta       string
	subagent       string
	parentThreadID string
	turnState      string
	responsesLite  bool
	memgenRequest  bool
	traceparent    string
	tracestate     string
}

// codexBody rewrites a Responses JSON payload into the exact official
// `codex-rs` `0.172.0` `ResponsesApiRequest` (HTTP) or `ResponseCreateWsRequest`
// (WebSocket) shape in a single `jsonedit` pass.
func codexBody(body []byte, ws bool) ([]byte, error) {
	ids := deriveTurnIdentity(0, 0, body)
	out, _, err := codexBodyWithIdentity(body, ws, ids)
	return out, err
}

func codexBodyWithIdentity(body []byte, ws bool, ids turnIdentity) ([]byte, bodyInfo, error) {
	return codexBodyWithIdentityAt(body, ws, ids, 0)
}

func codexBodyWithIdentityAt(body []byte, ws bool, ids turnIdentity, nowMs int64) ([]byte, bodyInfo, error) {
	return codexBodyWithIdentityAndHeadersAt(body, nil, ws, ids, nowMs)
}

func codexBodyWithIdentityAndHeadersAt(
	body []byte,
	inboundHeaders map[string]string,
	ws bool,
	ids turnIdentity,
	nowMs int64,
) ([]byte, bodyInfo, error) {
	d, err := jsonedit.Parse(body)
	if err != nil || !d.Root().IsObject() {
		return nil, bodyInfo{}, status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	root := d.Root()

	model := strings.TrimSpace(root.Get("model").Str)
	serviceTier := ""
	if st := root.Get("service_tier"); st.Exists() {
		if st.Type != gjson.String {
			d.Delete("service_tier")
		} else {
			switch t := strings.ToLower(strings.TrimSpace(st.Str)); t {
			case "fast", "priority":
				serviceTier = "priority"
				if st.Str != "priority" {
					d.Set("service_tier", []byte(`"priority"`))
				}
			case "auto", "default", "flex":
				serviceTier = t
				if st.Str != t {
					d.Set("service_tier", []byte(strconv.Quote(t)))
				}
			default:
				d.Delete("service_tier")
			}
		}
	}
	reasoningEffort := ""
	if re := root.Get("reasoning.effort"); re.Type == gjson.String {
		reasoningEffort = strings.TrimSpace(re.Str)
	}
	inferredLite := strings.EqualFold(strings.TrimSpace(root.Get("reasoning.context").Str), "all_turns")
	mergedMeta := mergeClientMetadata(root.Get("client_metadata"), inboundHeaders, ids, model, reasoningEffort, inferredLite, ws, nowMs)

	for _, f := range unsupportedFields {
		d.Delete(f)
	}
	if !ws {
		d.Delete("previous_response_id")
		d.Delete("generate")
	}

	// In `codex-rs`, `StreamOptions` only carries `reasoning_summary_delivery`.
	// Strip `include_usage` and any extra keys so mixed objects cannot fail upstream validation.
	if so := root.Get("stream_options"); so.Exists() {
		rsd := so.Get("reasoning_summary_delivery")
		if so.IsObject() && rsd.Type == gjson.String && strings.TrimSpace(rsd.Str) != "" {
			cleanSO := `{"reasoning_summary_delivery":` + strconv.Quote(strings.TrimSpace(rsd.Str)) + `}`
			d.Replace(so, []byte(cleanSO))
		} else {
			d.Delete("stream_options")
		}
	}

	// Top-level `instructions` does not exist on `ResponsesApiRequest` or
	// `ResponseCreateWsRequest`: non-empty `instructions` becomes the first
	// `developer` `ResponseItem::Message` in `input` with deterministic UUIDv5 ID
	// (`core/src/client.rs:1296-1304`), and `instructions` is deleted.
	var devPrefix []byte
	if instr := root.Get("instructions"); instr.Exists() {
		if instr.Type == gjson.String && instr.Str != "" {
			msgID := "msg_" + threadContentUUIDv5(ids.ThreadID, []byte(instr.Str))
			devPrefix = roleMessageItemWithID("developer", instr.Str, msgID)
		}
		d.Delete("instructions")
	}

	rewriteInput(d, body, root.Get("input"), devPrefix, ids)

	if ws && !root.Get("type").Exists() {
		d.Set("type", []byte(`"response.create"`))
	}
	d.Set("store", []byte("false"))
	d.Set("stream", []byte("true"))

	if tc := root.Get("tool_choice"); !tc.Exists() || tc.Type == gjson.Null {
		d.Set("tool_choice", []byte(`"auto"`))
	}
	if ptc := root.Get("parallel_tool_calls"); !ptc.Exists() || ptc.Type == gjson.Null {
		d.Set("parallel_tool_calls", []byte("false"))
	}

	rewriteInclude(d, root.Get("include"))

	// Uses account-salted `PromptCacheKey` (`SessionID` by default, or salted custom key).
	d.Set("prompt_cache_key", []byte(strconv.Quote(ids.PromptCacheKey)))
	d.Set("client_metadata", mergedMeta.ClientMetaJSON)

	out, err := d.Bytes()
	if err != nil {
		return nil, bodyInfo{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return out, bodyInfo{
		model:          model,
		serviceTier:    serviceTier,
		turnMeta:       mergedMeta.HeaderTurnMeta,
		subagent:       mergedMeta.Subagent,
		parentThreadID: mergedMeta.ParentThreadID,
		turnState:      mergedMeta.TurnState,
		responsesLite:  mergedMeta.ResponsesLite,
		memgenRequest:  mergedMeta.MemgenRequest,
		traceparent:    mergedMeta.Traceparent,
		tracestate:     mergedMeta.Tracestate,
	}, nil
}

func rewriteInclude(d *jsonedit.Doc, inc gjson.Result) {
	const reqItem = "reasoning.encrypted_content"
	if !inc.IsArray() {
		d.Set("include", []byte(`["reasoning.encrypted_content"]`))
		return
	}
	var items []string
	hasEncrypted := false
	inc.ForEach(func(_, v gjson.Result) bool {
		if v.Type == gjson.String {
			if v.Str == reqItem {
				hasEncrypted = true
			}
			items = append(items, v.Str)
		}
		return true
	})
	if hasEncrypted {
		return
	}
	items = append(items, reqItem)
	raw, _ := json.Marshal(items)
	d.Replace(inc, raw)
}

func rewriteInput(d *jsonedit.Doc, src []byte, input gjson.Result, devPrefix []byte, ids turnIdentity) {
	switch {
	case !input.Exists() || input.Type == gjson.Null:
		if devPrefix != nil {
			d.Set("input", wrapSingleArray(devPrefix))
			return
		}
		d.Set("input", []byte("[]"))

	case input.Type == gjson.String:
		if strings.TrimSpace(input.Str) == "" {
			if devPrefix != nil {
				d.Replace(input, wrapSingleArray(devPrefix))
				return
			}
			d.Replace(input, []byte("[]"))
			return
		}
		userID := "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, "msg_input:0:"+bodyDigestSeed([]byte(input.Str)), ids.TurnTimestampMs, ids.NowMs)
		userItem := roleMessageItemWithID("user", input.Str, userID)
		if devPrefix != nil {
			d.Replace(input, wrapTwoArray(devPrefix, userItem))
			return
		}
		d.Replace(input, wrapSingleArray(userItem))

	case input.IsObject():
		objSlice := sliceOfResult(src, input)
		editedObj, err := jsonedit.Edit(objSlice, func(sub *jsonedit.Doc) {
			rewriteInputElement(sub, objSlice, sub.Root(), 0, ids)
		})
		if err != nil {
			editedObj = objSlice
		}
		if devPrefix != nil {
			d.Replace(input, wrapTwoArray(devPrefix, editedObj))
			return
		}
		d.Replace(input, wrapSingleArray(editedObj))

	case input.IsArray():
		if devPrefix == nil {
			idx := 0
			jsonedit.EachElement(input, func(item gjson.Result) {
				rewriteInputElement(d, src, item, idx, ids)
				idx++
			})
			return
		}
		arrSlice := sliceOfResult(src, input)
		editedArr, err := jsonedit.Edit(arrSlice, func(sub *jsonedit.Doc) {
			idx := 0
			jsonedit.EachElement(sub.Root(), func(item gjson.Result) {
				rewriteInputElement(sub, arrSlice, item, idx, ids)
				idx++
			})
		})
		if err != nil {
			editedArr = arrSlice
		}
		d.Replace(input, prependToJSONArray(devPrefix, editedArr))
	}
}

func sliceOfResult(src []byte, r gjson.Result) []byte {
	if r.Index > 0 && r.Index+len(r.Raw) <= len(src) {
		return src[r.Index : r.Index+len(r.Raw)]
	}
	return []byte(r.Raw)
}

func rewriteInputElement(d *jsonedit.Doc, src []byte, item gjson.Result, idx int, ids turnIdentity) {
	if role, ok := systemRole(item); ok {
		d.Replace(role, []byte(`"developer"`))
	}
	rewriteInputItemID(d, src, item, idx, ids)
}

// rewriteInputItemID keeps client-allocated `ResponseItemId`s (`msg_input_<uuid>`,
// `msg_<uuidv5>`, `at_<uuidv5>`, `cu_<uuidv7>`, client `msg_<uuidv7>`) consistent
// with the salted `ids.ThreadID` and isolated per account, assigns deterministic
// official item IDs when client items omit `id`, and leaves server/assistant items untouched.
func rewriteInputItemID(d *jsonedit.Doc, src []byte, item gjson.Result, idx int, ids turnIdentity) {
	if !item.IsObject() || !isClientAllocatedInputItem(item) {
		return
	}
	idRes := item.Get("id")
	if !idRes.Exists() || idRes.Type == gjson.Null {
		if genID := defaultClientItemID(src, item, idx, ids); genID != "" {
			d.Object(item).Set("id", []byte(strconv.Quote(genID)))
		}
		return
	}
	if idRes.Type != gjson.String {
		return
	}
	prefix, uuidPart, ok := splitClientItemID(idRes.Str)
	if !ok {
		return
	}
	_, ver, validUUID := parseUUIDBytes(uuidPart)
	if !validUUID || (ver != 4 && ver != 5 && ver != 7) {
		return
	}

	var newUUID string
	switch ver {
	case 5:
		newUUID = recomputeClientItemUUIDv5(prefix, uuidPart, item, ids)
	case 7:
		newUUID = saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, uuidPart, 0, ids.NowMs)
	case 4:
		newUUID = saltedUUIDv4(ids.Salt, ids.ApiKeyID, "item", uuidPart)
	}
	if newUUID != "" {
		d.Replace(idRes, []byte(strconv.Quote(prefix+newUUID)))
	}
}

func splitClientItemID(raw string) (prefix, uuidPart string, ok bool) {
	for _, p := range []string{"msg_input_", "msg_", "at_", "cu_"} {
		if strings.HasPrefix(raw, p) {
			return p, raw[len(p):], true
		}
	}
	return "", "", false
}

func defaultClientItemID(src []byte, item gjson.Result, idx int, ids turnIdentity) string {
	switch item.Get("type").Str {
	case "additional_tools":
		toolsRaw := compactOrRawJSON([]byte(item.Get("tools").Raw))
		return "at_" + threadContentUUIDv5(ids.ThreadID, toolsRaw)
	case "configuration_update":
		seed := "cu:" + strconv.Itoa(idx) + ":" + bodyDigestSeed(sliceOfResult(src, item))
		return "cu_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, seed, ids.TurnTimestampMs, ids.NowMs)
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
			return "msg_input_" + saltedEntityUUIDv7(ids.Salt, ids.ApiKeyID, seed, ids.TurnTimestampMs, ids.NowMs)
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
	switch item.Get("type").Str {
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
	if ids.RawClientThreadID != "" {
		switch prefix {
		case "msg_":
			txt := extractMessageInputText(item.Get("content"))
			if strings.EqualFold(uuidPart, threadContentUUIDv5(ids.RawClientThreadID, []byte(txt))) {
				return threadContentUUIDv5(ids.ThreadID, []byte(txt))
			}
		case "at_":
			if toolsRes := item.Get("tools"); toolsRes.Exists() {
				raw := []byte(toolsRes.Raw)
				if strings.EqualFold(uuidPart, threadContentUUIDv5(ids.RawClientThreadID, raw)) {
					return threadContentUUIDv5(ids.ThreadID, raw)
				}
				compacted := compactOrRawJSON(raw)
				if strings.EqualFold(uuidPart, threadContentUUIDv5(ids.RawClientThreadID, compacted)) {
					return threadContentUUIDv5(ids.ThreadID, compacted)
				}
			}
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

func wrapSingleArray(item []byte) []byte {
	out := make([]byte, 0, len(item)+2)
	out = append(out, '[')
	out = append(out, item...)
	out = append(out, ']')
	return out
}

func wrapTwoArray(first, second []byte) []byte {
	out := make([]byte, 0, len(first)+len(second)+3)
	out = append(out, '[')
	out = append(out, first...)
	out = append(out, ',')
	out = append(out, second...)
	out = append(out, ']')
	return out
}

func prependToJSONArray(first, arr []byte) []byte {
	trimmed := bytes.TrimSpace(arr)
	inner := bytes.TrimSpace(trimmed[1 : len(trimmed)-1])
	if len(inner) == 0 {
		return wrapSingleArray(first)
	}
	out := make([]byte, 0, 2+len(first)+1+len(inner))
	out = append(out, '[')
	out = append(out, first...)
	out = append(out, ',')
	out = append(out, inner...)
	out = append(out, ']')
	return out
}

func systemRole(item gjson.Result) (gjson.Result, bool) {
	role := item.Get("role")
	return role, role.Type == gjson.String && role.Str == "system"
}

// BuildTestRequest implements pluginsdk.Platform using the exact same official
// `codex-rs` `0.172.0` payload and header construction as live `BuildUpstream`
// traffic, routed through `sub2api-codex-cli` (with HTTP zstd compression).
func (p *Plugin) BuildTestRequest(_ context.Context, in *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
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
	headers, body, err := p.buildResponsesPayload(c, in.GetAccount().GetId(), 0, rawSeed, false)
	if err != nil {
		return nil, err
	}
	return &pluginv1.BuildTestRequestResponse{
		Method:        http.MethodPost,
		Url:           p.responsesURL(),
		Headers:       headers,
		BodyJson:      string(body),
		Model:         model,
		UsageProtocol: ProtocolResponses,
	}, nil
}
