package account

// Account probes (CONTRACTS §163): a plugin holding the "accounts.probe"
// grant (a model verification plugin) lists the accounts of every plugin,
// sends each a prompt on a dialogue protocol its type declares and it serves
// natively, and auto-disables those that do not answer as the model they
// claim. A probe goes the way of a request on the account: the model
// mapping, the account's header and parameter overrides, its egress (proxy,
// SSRF guard, the plugin's transport bridge) and the plugin's Execute or
// ExecuteStream, with the relay judged as the gateway judges it. A probe
// has a time limit and is ok only for a reply that ended normally. Like a
// console test it changes nothing on the account (no last test, no
// cooldown, no failure policy), except that credentials the upstream
// refused are renewed and tried once more (credential_retry.go). Unlike one
// it leaves a usage record, free and without a user, whose source is the
// calling plugin: the price of the model, when it has one, prices it for
// reference only (CONTRACTS §163).

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"google.golang.org/protobuf/proto"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/netguard"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	irv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/protocol"
)

var _ core.AccountProber = (*Service)(nil)

// errProbeTimeout is the cause of a probe that ran out of its time limit.
var errProbeTimeout = errors.New("probe timeout")

// probeStops are the upstream's own words (irv1.Finish.raw) for a normal
// end of a reply among those the readers end with REASON_STOP: a pause
// (Anthropic pause_turn) and Gemini's OTHER or unspecified reason are not.
var probeStops = map[string]bool{"": true, "completed": true, "stop": true, "end_turn": true, "stop_sequence": true, "STOP": true}

// probeFinish is ProbeAccountModelResponse.finish_reason of f, "" without
// one.
func probeFinish(f *irv1.Finish) string {
	switch f.GetReason() {
	case irv1.Finish_REASON_STOP:
		if probeStops[f.GetRaw()] {
			return protocol.ProbeFinishStop
		}
	case irv1.Finish_REASON_LENGTH:
		return "length"
	case irv1.Finish_REASON_TOOL:
		return "tool_calls"
	case irv1.Finish_REASON_FILTER:
		if f.GetRaw() == "refusal" {
			return "refusal"
		}
		return "content_filter"
	}
	return "other"
}

// errNoNativeProtocol refuses a probe of a model the account does not serve
// on a native dialogue protocol (gRPC FAILED_PRECONDITION).
var errNoNativeProtocol = core.NewError(http.StatusBadRequest, "no_native_protocol",
	"the account serves this model on no native dialogue protocol")

// probeProtocols are the protocols of tp a probe of model may use, most
// preferred first: those of protocol.ProbeProtocols the account's type
// declares and the account serves the model on; for "" those it serves any
// model on. A protocol opened through a conversion never is one.
func (tp testProtocolSet) probeProtocols(model string) []string {
	return slices.DeleteFunc(slices.Clone(tp.of(model)), func(p string) bool {
		return tp.cross[p] || !slices.Contains(protocol.ProbeProtocols, p)
	})
}

// ListInspectableAccounts implements core.AccountProber: every group and
// every live account, by id, without credentials, settings, proxy or
// status_reason.
func (s *Service) ListInspectableAccounts(ctx context.Context) (*pluginv1.ListInspectableAccountsResponse, error) {
	db := store.G(ctx, s.d.DB.Gorm)
	var groups []model.Group
	if err := db.Select("id, name").Order("id").Find(&groups).Error; err != nil {
		return nil, err
	}
	rows, err := store.CollectRows(db.Table("accounts a").Select(listRowColumns).Joins(rowJoins).Where("a.deleted_at IS NULL").Order("a.id"),
		func(rs *sql.Rows) (*row, error) { return scanRow(rs) })
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(rows))
	for i, a := range rows {
		ids[i] = a.ID
	}
	refs, err := s.accountGroupRefs(ctx, ids)
	if err != nil {
		return nil, err
	}
	memberOf := map[int64][]int64{}
	for _, r := range refs {
		memberOf[r.AccountID] = append(memberOf[r.AccountID], r.ID)
	}
	out := &pluginv1.ListInspectableAccountsResponse{Groups: make([]*pluginv1.InspectableGroup, len(groups)),
		Accounts: make([]*pluginv1.InspectableAccount, len(rows))}
	for i, g := range groups {
		out.Groups[i] = &pluginv1.InspectableGroup{Id: g.ID, Name: g.Name}
	}
	for i, a := range rows {
		out.Accounts[i] = s.inspectable(a, memberOf[a.ID])
	}
	return out, nil
}

// inspectable is account a, member of groups, as a probing plugin sees it.
func (s *Service) inspectable(a *row, groups []int64) *pluginv1.InspectableAccount {
	bt, _ := s.accountType(a.PluginKey, a.Type)
	tp := s.testProtocols(a, true)
	source := ""
	if a.Status == "auto_disabled" {
		source = a.AutoDisabledSource
	}
	out := &pluginv1.InspectableAccount{Id: a.ID, Name: a.Name, PluginKey: a.PluginKey, Type: a.Type, Status: a.Status,
		GroupIds: groups, Models: a.Models, DefaultModels: bt.Type.DefaultModels, NativeProtocols: tp.probeProtocols(""),
		AutoDisabledSource: source}
	candidates := a.Models
	if len(candidates) == 0 {
		candidates = bt.Type.DefaultModels
	}
	for _, m := range candidates {
		if len(tp.probeProtocols(m)) == 0 {
			out.NonInspectableModels = append(out.NonInspectableModels, m)
		}
	}
	return out
}

// ProbeAccountModel implements core.AccountProber for plugin pluginKey; the
// caller has checked the request (protocol.CheckProbe).
func (s *Service) ProbeAccountModel(ctx context.Context, pluginKey string, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
	a, err := s.loadLive(ctx, in.GetAccountId())
	if err != nil {
		return nil, err
	}
	bt, ok := s.accountType(a.PluginKey, a.Type)
	if !ok || bt.Client == nil {
		return nil, core.ErrPluginUnavailable.WithMessage("the plugin providing this account type is not enabled")
	}
	plain, err := s.decrypt(a.PluginKey, a.CredEnc)
	if err != nil {
		return nil, err
	}
	acc := a.coreAccount(plain)
	clientModel := strings.TrimSpace(in.GetModel())
	tp := s.testProtocols(a, true)
	protocols := tp.probeProtocols(clientModel)
	if !acc.ServesModel(clientModel) || len(protocols) == 0 {
		return nil, errNoNativeProtocol.WithDetails(map[string]any{"model": clientModel})
	}
	p := &probe{s: s, bt: bt, model: clientModel, protocol: protocols[0], target: tp.endpoints[protocols[0]],
		requestID: "probe-" + uuid.NewString(), start: time.Now()}
	limit := protocol.ProbeTimeout(in)
	pctx, cancel := context.WithTimeoutCause(ctx, limit, errProbeTimeout)
	s.withCredentialRetry(pctx, a, plain, func(a *row, plain []byte) []byte {
		p.run(pctx, a, plain, in)
		return refusedCredentials(p.res.upstreamStatus, plain)
	})
	timedOut := errors.Is(context.Cause(pctx), errProbeTimeout)
	cancel()
	out := p.response(ctx)
	if timedOut && !out.GetOk() {
		out.ErrorCode, out.ErrorMessage = "probe_timeout", fmt.Sprintf("the probe did not finish within %s", limit)
	}
	p.record(ctx, pluginKey, out)
	slog.InfoContext(ctx, "account: probe", "plugin", pluginKey, "account_id", a.ID, "model", clientModel, "protocol", out.GetProtocol(),
		"ok", out.GetOk(), "status", out.GetStatusCode(), "error_code", out.GetErrorCode(), "finish_reason", out.GetFinishReason(),
		"latency_ms", out.GetLatencyMs())
	return out, nil
}

// record submits the probe's usage record: free, with no user, key or
// group, its source the calling plugin; the model's global price, when it
// has one, prices it for reference.
func (p *probe) record(ctx context.Context, pluginKey string, out *pluginv1.ProbeAccountModelResponse) {
	s := p.s
	if s.d.Usage == nil {
		return
	}
	u := p.usage
	rec := &core.UsageRecord{RequestID: p.requestID, AccountID: &p.acc.ID, PluginKey: p.bt.Plugin.Key, PluginVersion: p.bt.Plugin.Version,
		Platform: p.target.Platform.Platform, Protocol: p.protocol, UpstreamProtocol: p.protocol, AccountType: p.acc.Type,
		Endpoint: p.target.Endpoint.Path, Model: p.model, UpstreamModel: out.GetUpstreamModel(), Stream: p.built != nil && p.built.UpstreamStream,
		StatusCode: int(out.GetStatusCode()), Success: out.GetOk(), ErrorType: out.GetErrorCode(), ErrorMessage: out.GetErrorMessage(),
		UsageSemantics: "inclusive", Tokens: core.UsageTokens{Input: u.GetInputTokens(), Output: u.GetOutputTokens(), CacheRead: u.GetCacheReadTokens(),
			CacheCreation: u.GetCacheWrite_5MTokens(), CacheCreation1h: u.GetCacheWrite_1HTokens()},
		RateMultiplier: decimal.NewFromInt(1), LatencyMs: int(time.Since(p.start).Milliseconds()), CreatedAt: p.start, SourcePlugin: pluginKey}
	if s.d.Pricer != nil {
		if price, _, err := s.d.Pricer.Resolve(ctx, core.PriceQuery{Model: p.model}, 0, core.RateLevels{}); err == nil {
			rec.Price = price
		}
	}
	s.d.Usage.Submit(rec)
}

// probe is one ProbeAccountModel call on an account.
type probe struct {
	s  *Service
	bt core.AccountTypeBinding
	// model is the client model; protocol the native protocol probed and
	// target the endpoint it is probed on.
	model    string
	protocol string
	target   core.EndpointTarget
	probeRun
	// requestID is the probe's request id (RequestMeta, usage_logs) and
	// start when it began; usage is the reply's, nil without one.
	requestID string
	start     time.Time
	usage     *irv1.Usage
}

// probeRun is one run of a probe on its account: what was sent and came
// back.
type probeRun struct {
	acc *core.Account
	// built is the request in the protocol, before the overrides; exec what
	// the plugin is handed.
	built *irconv.Built
	exec  *pluginv1.ExecuteRequest
	res   TestResult
	x     *answerTestRun
	// relayed: the plugin's relay waited and went out inside Execute.
	relayed bool
}

// run probes the account of row a, its credentials plain; p.probeRun holds
// what came back, nothing of an earlier run.
func (p *probe) run(ctx context.Context, a *row, plain []byte, in *pluginv1.ProbeAccountModelRequest) {
	acc := a.coreAccount(plain)
	p.probeRun = probeRun{acc: &acc}
	upModel := p.acc.MapModel(p.model)
	p.res = TestResult{Model: upModel, Protocol: p.protocol, ErrorCode: "invalid_probe_request", ErrorSource: "gateway"}
	// The probe goes out through the row's proxy; without it nothing is
	// built or sent.
	eg, err := p.s.rowEgress(ctx, a)
	if err != nil {
		e := core.AsError(err)
		p.res.Message, p.res.ErrorCode = e.Message, e.Code
		return
	}
	p.x = &answerTestRun{s: p.s, bt: p.bt, eg: eg, res: &p.res, guard: p.guard}
	if err := p.request(ctx, in, upModel); err != nil {
		p.res.Message = err.Error()
		var returned *core.ParamOverrideError
		if errors.As(err, &returned) {
			p.res.ErrorCode = cmp.Or(returned.Code, "param_override")
		}
		return
	}
	ep := p.target.Endpoint
	if plugin, ok := p.bt.Client.(core.AnswerPlugin); ok && p.target.Platform.AnswerOf(ep.ID) == manifest.AnswerPlugin && !ep.PluginUsage() {
		p.x.serve(ctx, plugin, p.exec)
	} else {
		p.execute(ctx)
	}
}

// request builds what the plugin is handed: one user turn of the prompt in
// the probed protocol for upModel, as the account's overrides rewrite it.
func (p *probe) request(ctx context.Context, in *pluginv1.ProbeAccountModelRequest, upModel string) error {
	out, ok := irconv.BuiltinOutbound(p.protocol)
	if !ok {
		return fmt.Errorf("the core writes no request of protocol %s", p.protocol)
	}
	streamOnly := p.target.Platform.StreamsOnly(p.protocol)
	req := &irv1.Request{IrVersion: "1.0", Model: upModel, ClientModel: p.model, Stream: streamOnly, LastIsTurn: true,
		Messages: []*irv1.Message{{Role: irv1.Message_ROLE_USER, Parts: []*irv1.Part{{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: in.GetPrompt()}}}}}}}
	// Without a limit the protocol decides: Anthropic's required max_tokens
	// gets the builder's default, the others send none.
	if n := in.GetMaxOutputTokens(); n > 0 {
		req.Sampling = &irv1.Sampling{MaxTokens: proto.Int64(min(n, protocol.ProbeMaxOutputTokens))}
	}
	built, err := out.Build(p.irContext(ctx), req, irconv.BuildOptions{})
	if err != nil {
		return err
	}
	p.built = built
	body := built.Body
	// The builder writes the client's model; the mapped one goes upstream,
	// as the gateway writes it.
	if path := p.target.Endpoint.Request.ModelPath; path != "" && upModel != p.model && gjson.GetBytes(body, path).Exists() {
		if body, err = sjson.SetBytes(body, path, upModel); err != nil {
			return err
		}
	}
	body, upModel, err = p.override(body, upModel)
	if err != nil {
		return err
	}
	if path := p.target.Endpoint.Request.StreamPath; streamOnly && path != "" && gjson.GetBytes(body, path).Type != gjson.True {
		// An override may not undo the stream an upstream requires.
		if body, err = sjson.SetBytes(body, path, true); err != nil {
			return err
		}
	}
	p.res.Model = upModel
	acct := p.acc.PluginAccount(p.target.Definition.ID, p.x.eg.Proxy)
	meta := &pluginv1.RequestMeta{RequestId: p.requestID, Protocol: p.protocol, ClientProtocol: p.protocol, Model: upModel,
		Stream: built.UpstreamStream, Environment: p.s.environment(ctx, p.acc), Endpoint: p.target.Endpoint.Path,
		UpstreamEndpoint: p.target.Endpoint.ID, AccountId: p.acc.ID}
	if param := p.target.Endpoint.Request.ModelParam; param != "" {
		meta.PathParams = map[string]string{param: upModel}
	}
	p.exec = &pluginv1.ExecuteRequest{Meta: meta, Account: acct, Body: body, InboundHeaders: map[string]string{},
		ExtractUsage: p.target.Endpoint.PluginUsage()}
	return nil
}

// override runs the account's parameter override on body, from what its
// header override decides for a request without client headers, as the
// gateway does (CONTRACTS §84, §108): the body the plugin is handed and the
// upstream model, the override's when it changed the body's; the header
// decisions apply to the plugin's upstream request.
func (p *probe) override(body []byte, upModel string) ([]byte, string, error) {
	acc := p.acc
	if acc.ParamOverride == nil && acc.HeaderOverride == nil {
		return body, upModel, nil
	}
	none := http.Header{}
	seed, err := acc.HeaderOverride.Resolve(none)
	if err != nil {
		return nil, "", err
	}
	out, err := acc.ParamOverride.Apply(body, &core.ParamOverrideContext{Model: upModel, OriginalModel: p.model, AccountID: acc.ID,
		Stream: p.built.UpstreamStream, RequestPath: p.target.Endpoint.Path, Headers: none, InitialHeaders: seed})
	if err != nil {
		return nil, "", err
	}
	p.x.headers = out.Headers
	if path := p.target.Endpoint.Request.ModelPath; path != "" {
		if m := gjson.GetBytes(out.Body, path); m.Type == gjson.String && m.Str != gjson.GetBytes(body, path).Str {
			upModel = m.Str
		}
	}
	return out.Body, upModel, nil
}

// environment is the environment a request on acc resolves outside a
// group: the global layer and the account's.
func (s *Service) environment(ctx context.Context, acc *core.Account) core.Environment {
	var global core.EnvironmentValues
	if s.d.Environment != nil {
		global = s.d.Environment.GlobalEnvironment(ctx)
	}
	return core.ResolveEnvironment(global, nil, acc.Environment)
}

// guard is the gateway's check of a relay (its relay_check): headers the
// transport can carry, a host the plugin's manifest allows for the account
// that the administrator's plugin network access lets it reach, and the
// SSRF guard on the target.
func (p *probe) guard(ctx context.Context, req *pluginv1.UpstreamRequest, u *url.URL) error {
	if err := protocol.CheckRelayHeaders(req); err != nil {
		return err
	}
	if ce := core.CheckPluginUpstreamWithSettings(ctx, p.s.d.NetworkAccess, p.bt.Plugin.Key, p.bt.Plugin.Manifest,
		p.s.pluginConfigJSON(p.bt.Plugin.Key), req.GetUrl(), p.acc.Type, string(p.acc.Settings), string(p.acc.Credentials)); ce != nil {
		return ce
	}
	if p.s.d.AllowPrivateUpstream {
		return nil
	}
	return netguard.CheckHostVia(ctx, u.Hostname(), p.x.eg.Proxied, netguard.DefaultLookup)
}

// execute serves the probe through the plugin's Execute: a relay that does
// not wait goes out once Execute returned it, one that waits inside the
// call (relay).
func (p *probe) execute(ctx context.Context) {
	x := p.x
	client := core.ExecutionClient{Check: x.check, Fetch: x.fetch}
	if p.exec.GetExtractUsage() {
		client.Relay = p.relay
	}
	res, err := p.bt.Client.Execute(ctx, p.exec, client)
	switch cls := res.Response.GetClassification(); {
	case p.relayed:
	case err == nil && res.Relay != nil:
		p.exchange(ctx, res.Relay)
	case err == nil && cls != nil:
		// The plugin's verdict on a fetch that failed before the relay.
		p.res.Message, p.res.ErrorCode, p.res.ErrorSource = cmp.Or(cls.GetReason(), "upstream request failed before the relay"), "plugin_classified", "plugin"
	default:
		x.pluginFailed(cmp.Or(err, errors.New("Execute returned without a relay to send")))
	}
}

// relay is ExecutionClient.Relay: the relay that waits goes out now and the
// plugin is handed its observation, or its failure to classify.
func (p *probe) relay(ctx context.Context, req *pluginv1.UpstreamRequest) (*pluginv1.RelayUpstreamResponse, error) {
	p.relayed = true
	resp, transportErr := p.exchange(ctx, req)
	in := p.exec
	if !p.res.OK {
		return &pluginv1.RelayUpstreamResponse{Error: &pluginv1.ClassifyErrorRequest{Meta: in.GetMeta(), Account: in.GetAccount(),
			Status: int32(p.res.Status), Headers: execfetch.FirstHeaderValues(headerOf(resp)), BodyPrefix: core.ClassifyPrefix(p.x.answer),
			TransportError: transportErr}}, nil
	}
	obs := &pluginv1.ExtractUsageRequest{Meta: in.GetMeta(), Account: in.GetAccount(), Status: int32(resp.StatusCode),
		Headers: execfetch.FirstHeaderValues(resp.Header)}
	if !p.streamed() {
		obs.Body = p.x.answer
	}
	return &pluginv1.RelayUpstreamResponse{Observation: obs}, nil
}

// exchange sends the plugin's relay through the account's egress (no
// redirect followed) and reads the whole answer.
// resp, closed, is nil when the exchange failed in transport.
func (p *probe) exchange(ctx context.Context, req *pluginv1.UpstreamRequest) (resp *http.Response, transportErr string) {
	res := &p.res
	if m := strings.TrimSpace(req.GetUpstreamModel()); m != "" {
		res.Model = m
	}
	start := time.Now()
	defer func() { res.LatencyMs = time.Since(start).Milliseconds() }()
	resp, transportErr = p.x.send(ctx, req)
	if resp == nil {
		res.Message, res.ErrorCode, res.ErrorSource = transportErr, "transport_error", "transport"
		return nil, transportErr
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	p.x.answer, p.x.contentType = body, resp.Header.Get("Content-Type")
	if err != nil {
		transportErr = transportError(res.Upstream, err)
		res.Status, res.Message, res.ErrorCode, res.ErrorSource = resp.StatusCode, transportErr, "transport_error", "transport"
		return resp, transportErr
	}
	res.answered(resp.StatusCode, resp.Header, body)
	return resp, ""
}

// response is the probe's answer: the decoded text, end and usage of what
// a 2xx answer delivered, ok only when it ended normally, else why it
// failed.
func (p *probe) response(ctx context.Context) *pluginv1.ProbeAccountModelResponse {
	r := &p.res
	out := &pluginv1.ProbeAccountModelResponse{Protocol: p.protocol, UpstreamModel: r.Model, StatusCode: int32(r.Status), LatencyMs: r.LatencyMs}
	var err error
	if r.Status >= 200 && r.Status < 300 && p.x != nil {
		var u *irv1.Usage
		out.Text, out.FinishReason, u, err = p.decode(ctx)
		out.InputTokens, out.OutputTokens, p.usage = u.GetInputTokens(), u.GetOutputTokens(), u
	}
	var ue *irconv.UpstreamError
	switch {
	case !r.OK:
		out.ErrorCode, out.ErrorMessage = cmp.Or(r.ErrorCode, "upstream_error"), cmp.Or(r.Reason, r.Message)
	case errors.As(err, &ue):
		out.ErrorCode, out.ErrorMessage = cmp.Or(ue.Code, ue.Type, "upstream_error"), ue.Message
	case err != nil:
		out.ErrorCode, out.ErrorMessage = "invalid_answer", err.Error()
	case out.FinishReason == "":
		out.ErrorCode, out.ErrorMessage = "incomplete_answer", "the answer ended without the end of the reply"
	case out.FinishReason != protocol.ProbeFinishStop:
		out.ErrorCode, out.ErrorMessage = "incomplete_answer", "the reply ended with finish reason "+out.FinishReason
	default:
		out.Ok = true
	}
	return out
}

// decode reads the answer received in the probed protocol, as far as it
// goes: the text of its assistant reply, how the reply ended ("" when it
// did not), its last usage, and the first error of the answer or its
// reading.
func (p *probe) decode(ctx context.Context) (text, finish string, usage *irv1.Usage, err error) {
	out, _ := irconv.BuiltinOutbound(p.protocol)
	r, err := out.NewReader(p.irContext(ctx), irconv.ReadOpen{Stream: p.streamed(), Status: p.res.Status, Built: p.built})
	if err != nil {
		return "", "", nil, err
	}
	events, err := r.Feed(p.x.answer)
	if err == nil {
		var tail []*irv1.Event
		tail, err = r.Close()
		events = append(events, tail...)
	}
	var b strings.Builder
	for _, ev := range events {
		if e := ev.GetError(); e != nil {
			return b.String(), "", usage, &irconv.UpstreamError{Status: int(e.GetStatus()), Type: e.GetType(), Code: e.GetCode(), Message: e.GetMessage()}
		}
		b.WriteString(ev.GetDelta().GetText())
		if u := cmp.Or(ev.GetUsage(), ev.GetStart().GetUsageIn()); u != nil {
			usage = u
		}
		if f := ev.GetFinish(); f != nil {
			finish = probeFinish(f)
		}
	}
	return b.String(), finish, usage, err
}

// streamed reports an answer that is an event stream: by its content type,
// else as the request asked.
func (p *probe) streamed() bool {
	ct := strings.ToLower(p.x.contentType)
	switch {
	case strings.Contains(ct, "event-stream"):
		return true
	case strings.Contains(ct, "json"):
		return false
	}
	return p.built.UpstreamStream
}

// irContext is the conversion context of the probed endpoint.
func (p *probe) irContext(ctx context.Context) *irconv.Context {
	return &irconv.Context{Context: ctx, Protocol: p.protocol, EndpointID: p.target.Endpoint.ID}
}

// SetInspectedAccountAutoState implements core.AccountProber: the
// automatic disable of plugin pluginKey, stamped with auto_disabled_source =
// pluginKey and its reason prefixed "<pluginKey>: " (kept for older cores on
// rollback), applied like any automatic disable (the account's and the global
// switches decide, a manual disable stays), or the clear of an automatic
// disable whose auto_disabled_source is pluginKey alone.
func (s *Service) SetInspectedAccountAutoState(ctx context.Context, pluginKey string, in *pluginv1.SetInspectedAccountAutoStateRequest) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	if pluginKey == "" || pluginKey == usageLimitSource {
		return nil, core.ErrInvalidArgument.WithMessage("plugin key is required")
	}
	prefix := inspectedDisablePrefix(pluginKey)
	state := &pluginv1.AccountAutomaticState{Action: in.GetAction()}
	switch in.GetAction() {
	case pluginv1.AccountAutomaticState_ACTION_DISABLE:
		reason := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.GetReason()), pluginKey+":"))
		if reason == "" {
			return nil, core.ErrInvalidArgument.WithMessage("a disable needs a reason")
		}
		state.Reason = prefix + reason
		if d := in.GetDurationSeconds(); d != 0 {
			state.Release = &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: d}
		}
	case pluginv1.AccountAutomaticState_ACTION_CLEAR:
	default:
		return nil, core.ErrInvalidArgument.WithMessage("action must be ACTION_DISABLE or ACTION_CLEAR")
	}
	return s.applyAutomaticStateWithSource(audit.WithSource(ctx, "plugin:"+pluginKey), "", pluginKey, in.GetAccountId(), state, false, nil)
}
