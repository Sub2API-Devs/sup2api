package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/platforms"
)

// The account probes of CONTRACTS §163: what a probing plugin sees of the
// accounts, how a probe goes the way of a request on the account's native
// protocol, and the automatic disable it may set and lift.

// probeKey is the key the accounts accept; anything else is refused 401.
const probeKey = "sk-probe-good"

// probeAnswers are the upstream's answers by path: one per native protocol.
var probeAnswers = map[string]struct{ contentType, body string }{
	"/v1/responses": {"text/event-stream", "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-5-codex","output":[]}}` + "\n\n" +
		"event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}` + "\n\n" +
		"event: response.content_part.added\n" +
		`data: {"type":"response.content_part.added","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"1 2 3"}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":" 4 5"}` + "\n\n" +
		"event: response.output_text.done\n" +
		`data: {"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":"1 2 3 4 5"}` + "\n\n" +
		"event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"1 2 3 4 5","annotations":[]}]}}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-5-codex","output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"1 2 3 4 5","annotations":[]}]}],"usage":{"input_tokens":5,"output_tokens":9,"total_tokens":14}}}` + "\n\n"},
	"/v1/chat/completions": {"application/json", `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"gpt-4o",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"6 7 8"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`},
	"/v1/messages": {"application/json", `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"9 10"}],` +
		`"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`},
	"/v1beta/models/gemini-x:generateContent": {"application/json", `{"candidates":[{"content":{"parts":[{"text":"11 12"}],"role":"model"},"index":0,"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`},
}

// probeRequest is a request the probe upstream received.
type probeRequest struct {
	path   string
	header http.Header
	body   []byte
}

// probeUpstream answers probeAnswers for the good key (Bearer or x-api-key)
// and 401 otherwise; it records what it received.
type probeUpstream struct {
	*httptest.Server
	mu       sync.Mutex
	requests []probeRequest
	// serve, when set, answers an authorized request instead of probeAnswers.
	serve http.HandlerFunc
}

func newProbeUpstream(t *testing.T) *probeUpstream {
	u := &probeUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.requests = append(u.requests, probeRequest{path: r.URL.Path, header: r.Header.Clone(), body: body})
		u.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+probeKey && r.Header.Get("x-api-key") != probeKey {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"bad key"}}`))
			return
		}
		u.mu.Lock()
		serve := u.serve
		u.mu.Unlock()
		if serve != nil {
			serve(w, r)
			return
		}
		a, ok := probeAnswers[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", a.contentType)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(u.Close)
	return u
}

// last is the last request the upstream received.
func (u *probeUpstream) last(t *testing.T) probeRequest {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.requests) == 0 {
		t.Fatal("the upstream received nothing")
	}
	return u.requests[len(u.requests)-1]
}

// probePlatform is a passthrough plugin: its Execute relays the body it was
// handed to the endpoint's path on the probe upstream with the account's
// key, waiting when the core asks it to read the usage.
type probePlatform struct {
	*fakePlatform
	base     string
	mu       sync.Mutex
	execs    []*pluginv1.ExecuteRequest
	observed []*pluginv1.RelayUpstreamResponse
}

func (p *probePlatform) Execute(ctx context.Context, in *pluginv1.ExecuteRequest, client core.ExecutionClient) (core.ExecutionResult, error) {
	p.mu.Lock()
	p.execs = append(p.execs, in)
	p.mu.Unlock()
	path := strings.Replace(in.GetMeta().GetEndpoint(), ":model", in.GetMeta().GetPathParams()["model"], 1)
	req := &pluginv1.UpstreamRequest{Url: p.base + path, Body: in.GetBody(), UpstreamModel: in.GetMeta().GetModel(),
		DefaultHeaders: map[string]string{"x-plugin-default": "plugin", "x-override-me": "plugin"},
		Headers:        map[string]string{"authorization": "Bearer " + gjson.Get(in.GetAccount().GetCredentialsJson(), "api_key").String()}}
	if err := client.Check(ctx, req); err != nil {
		return core.ExecutionResult{}, err
	}
	if !in.GetExtractUsage() {
		return core.ExecutionResult{Response: &pluginv1.ExecuteResponse{}, Relay: req}, nil
	}
	out, err := client.Relay(ctx, req)
	p.mu.Lock()
	p.observed = append(p.observed, out)
	p.mu.Unlock()
	return core.ExecutionResult{Response: &pluginv1.ExecuteResponse{}}, err
}

// lastExec is the last request the plugin was handed.
func (p *probePlatform) lastExec(t *testing.T) *pluginv1.ExecuteRequest {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.execs) == 0 {
		t.Fatal("Execute was not called")
	}
	return p.execs[len(p.execs)-1]
}

// fakeBridge is the plugins' transport bridge (core.PluginEgress): codex's
// requests go through it.
type fakeBridge struct {
	mu      sync.Mutex
	plugins []string
	carried atomic.Int32
}

func (b *fakeBridge) WrapEgress(key string, eg core.Egress) core.Egress {
	b.mu.Lock()
	b.plugins = append(b.plugins, key)
	b.mu.Unlock()
	if key != "codex" {
		return eg
	}
	c := *eg.Client
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		b.carried.Add(1)
		r = r.Clone(r.Context())
		r.Header.Set("x-bridge", "codex-cli")
		return base.RoundTrip(r)
	})
	eg.Client = &c
	return eg
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// probeEnv is the harness with the built-in platforms and an account type
// per native protocol, each served by plat on up:
//
//   - codex/oauth: openai.responses (stream only) and openai.images;
//   - openai/apikey: openai.chat;
//   - anthropic/apikey: anthropic.messages (openai.chat converts to it);
//   - gemini/apikey: gemini.generate;
//   - bedrock/aws: anthropic.messages, answered by its plugin.
type probeEnv struct {
	*env
	up     *probeUpstream
	plat   *probePlatform
	answer *answeringPlatform
	bridge *fakeBridge
}

func setupProbe(t *testing.T) *probeEnv {
	e := setup(t)
	pe := &probeEnv{env: e, up: newProbeUpstream(t), bridge: &fakeBridge{}}
	pe.plat = &probePlatform{fakePlatform: e.plat, base: pe.up.URL}
	pe.answer = &answeringPlatform{fakePlatform: &fakePlatform{testURL: pe.up.URL + "/v1/messages"}}
	m := &manifest.Manifest{ExternalServices: []string{"127.0.0.1"}}
	info := func(key string) core.PluginInfo { return core.PluginInfo{Key: key, Version: "1.0.0", Manifest: m} }
	typ := func(key, id string, client core.PlatformPlugin, ap manifest.AccountPlatform, defaults ...string) core.AccountTypeBinding {
		return core.AccountTypeBinding{Plugin: info(key), Client: client, Type: manifest.AccountType{ID: id, Label: manifest.LocalizedText{"en": id},
			SensitiveFields: []string{"api_key"}, DefaultModels: defaults, Platforms: []manifest.AccountPlatform{ap}}}
	}
	g := &fakeGen{plugins: []core.PluginInfo{info("codex"), info("openai"), info("anthropic"), info("gemini"), info("bedrock")}}
	for _, p := range platforms.Builtin() {
		g.plats = append(g.plats, core.PlatformBinding{Builtin: true, Platform: p})
	}
	pass := manifest.AnswerPassthrough
	g.types = []core.AccountTypeBinding{
		typ("codex", "oauth", pe.plat, manifest.AccountPlatform{Platform: "openai", Answer: pass, Endpoints: []string{"responses", "images_generations"},
			StreamOnly: []string{"openai.responses"}}, "gpt-5", "gpt-image-2"),
		typ("openai", "apikey", pe.plat, manifest.AccountPlatform{Platform: "openai", Answer: pass, Endpoints: []string{"chat_completions"}}),
		typ("anthropic", "apikey", pe.plat, manifest.AccountPlatform{Platform: "anthropic", Answer: pass}),
		typ("gemini", "apikey", pe.plat, manifest.AccountPlatform{Platform: "gemini", Answer: pass, Endpoints: []string{"generate_content"}}),
		typ("bedrock", "aws", pe.answer, manifest.AccountPlatform{Platform: "anthropic", Answer: manifest.AnswerPlugin}),
	}
	e.gen = g
	e.reg.set(g)
	e.svc.d.PluginEgress = pe.bridge
	return pe
}

// account creates an account of pluginKey/typ with the key and runs sets,
// "column = value" assignments of SQL with $2.. as args.
func (pe *probeEnv) account(pluginKey, typ, key string, sets string, args ...any) int64 {
	pe.t.Helper()
	id := pe.mkRawAccount(pluginKey, typ, pluginKey+"-"+typ, key, true)
	if sets != "" {
		if _, err := pe.db.SQL.ExecContext(context.Background(), "UPDATE accounts SET "+sets+" WHERE id = $1", append([]any{id}, args...)...); err != nil {
			pe.t.Fatal(err)
		}
	}
	return id
}

func (pe *probeEnv) probe(id int64, model string, maxTokens int64) (*pluginv1.ProbeAccountModelResponse, error) {
	return pe.svc.ProbeAccountModel(context.Background(), "modelcheck", &pluginv1.ProbeAccountModelRequest{
		AccountId: id, Model: model, Prompt: "Write the integers from 1 to 300.", MaxOutputTokens: maxTokens})
}

// accountRow reads columns of account id as text.
func (pe *probeEnv) accountRow(id int64, columns ...string) []string {
	pe.t.Helper()
	vals := make([]string, len(columns))
	ptrs := make([]any, len(columns))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := pe.db.SQL.QueryRowContext(context.Background(), "SELECT "+strings.Join(columns, ", ")+" FROM accounts WHERE id = $1", id).Scan(ptrs...); err != nil {
		pe.t.Fatal(err)
	}
	return vals
}

// A probing plugin sees every group and every live account with the native
// dialogue protocols it may be probed on, the models it may not, and never
// a credential, a setting or a proxy.
func TestListInspectableAccounts(t *testing.T) {
	pe := setupProbe(t)
	g1 := pe.exec1(`INSERT INTO groups (name) VALUES ('alpha') RETURNING id`)
	g2 := pe.exec1(`INSERT INTO groups (name) VALUES ('beta') RETURNING id`)
	codex := pe.account("codex", "oauth", probeKey, `model_protocols = $2::jsonb`,
		`[{"models":["gpt-image-2"],"protocols":["openai.images"]}]`)
	chat := pe.account("openai", "apikey", probeKey, `models = string_to_array($2, ',')`, "gpt-4o,gpt-4o-mini")
	// Its type's protocol closed, openai.chat opened through a conversion.
	converted := pe.account("anthropic", "apikey", probeKey, `models = string_to_array($2, ','), protocols = '{}', extra_protocols = '{openai.chat}'`, "claude-x")
	gone := pe.account("gemini", "apikey", probeKey, `deleted_at = now()`)
	for _, ag := range [][2]int64{{codex, g1}, {codex, g2}, {chat, g2}} {
		pe.exec1(`INSERT INTO account_groups (account_id, group_id) VALUES ($1, $2) RETURNING account_id`, ag[0], ag[1])
	}

	out, err := pe.svc.ListInspectableAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.GetGroups()) != 2 || out.GetGroups()[0].GetName() != "alpha" || out.GetGroups()[1].GetId() != g2 {
		t.Fatalf("groups: %v", out.GetGroups())
	}
	byID := map[int64]*pluginv1.InspectableAccount{}
	for _, a := range out.GetAccounts() {
		byID[a.GetId()] = a
	}
	if len(byID) != 3 || byID[gone] != nil {
		t.Fatalf("accounts: %v", out.GetAccounts())
	}
	c := byID[codex]
	if c.GetPluginKey() != "codex" || c.GetType() != "oauth" || c.GetStatus() != "active" || c.GetAutoDisabledSource() != "" || !slices.Equal(c.GetGroupIds(), []int64{g1, g2}) ||
		len(c.GetModels()) != 0 || !slices.Equal(c.GetDefaultModels(), []string{"gpt-5", "gpt-image-2"}) ||
		!slices.Equal(c.GetNativeProtocols(), []string{"openai.responses"}) || !slices.Equal(c.GetNonInspectableModels(), []string{"gpt-image-2"}) {
		t.Fatalf("codex account: %v", c)
	}
	if a := byID[chat]; !slices.Equal(a.GetNativeProtocols(), []string{"openai.chat"}) || len(a.GetNonInspectableModels()) != 0 ||
		!slices.Equal(a.GetGroupIds(), []int64{g2}) || !slices.Equal(a.GetModels(), []string{"gpt-4o", "gpt-4o-mini"}) {
		t.Fatalf("chat account: %v", a)
	}
	if a := byID[converted]; len(a.GetNativeProtocols()) != 0 || !slices.Equal(a.GetNonInspectableModels(), []string{"claude-x"}) {
		t.Fatalf("an account serving openai.chat through a conversion only: %v", a)
	}
	raw, _ := json.Marshal(out)
	for _, secret := range []string{probeKey, "api.example.com", "base_url", "credentials"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("%q leaked: %s", secret, raw)
		}
	}
}

// SetInspectedAccountAutoState stamps auto_disabled_source = pluginKey on
// ACTION_DISABLE (keeping "<pluginKey>: " on status_reason for rollback),
// lifts by status='auto_disabled' AND auto_disabled_source=pluginKey on
// ACTION_CLEAR without matching status_reason, stops recovering once a manual
// disable, usage limit or failure policy overwrites the source, and preserves
// the source across a usage-limit deferral and handover; ListInspectableAccounts
// reports auto_disabled_source without exposing status_reason.
func TestInspectedAccountAutoDisabledSourceAndDeferredHandover(t *testing.T) {
	pe := setupProbe(t)
	ctx := context.Background()
	disable := pluginv1.AccountAutomaticState_ACTION_DISABLE
	clear := pluginv1.AccountAutomaticState_ACTION_CLEAR

	setInspected := func(caller string, id int64, action pluginv1.AccountAutomaticState_Action, reason string) *pluginv1.SetAccountAutomaticStateResponse {
		t.Helper()
		out, err := pe.svc.SetInspectedAccountAutoState(ctx, caller, &pluginv1.SetInspectedAccountAutoStateRequest{
			AccountId: id, Action: action, Reason: reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	rowState := func(id int64) string {
		return strings.Join(pe.accountRow(id, "status", "auto_disabled_source", "status_reason"), "|")
	}
	listSources := func() (*pluginv1.ListInspectableAccountsResponse, map[int64]*pluginv1.InspectableAccount) {
		t.Helper()
		out, err := pe.svc.ListInspectableAccounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[int64]*pluginv1.InspectableAccount{}
		for _, a := range out.GetAccounts() {
			m[a.GetId()] = a
		}
		return out, m
	}

	// 1. DISABLE writes auto_disabled_source = "modelcheck" and prefixes reason.
	own := pe.account("codex", "oauth", probeKey, "")
	if out := setInspected("modelcheck", own, disable, "secret-mismatch-reason"); !out.GetChanged() ||
		rowState(own) != "auto_disabled|modelcheck|modelcheck: secret-mismatch-reason" {
		t.Fatalf("disable own: %v %s", out, rowState(own))
	}

	// 2. CLEAR judges strictly by status='auto_disabled' AND auto_disabled_source=pluginKey,
	// never by status_reason prefix:
	//   - reason without prefix + source='modelcheck' IS cleared;
	//   - reason starting with 'modelcheck: ' + source='' (failure policy / old write) is NOT cleared.
	noPrefixOwn := pe.account("codex", "oauth", probeKey, "")
	setInspected("modelcheck", noPrefixOwn, disable, "mismatch")
	tx, err := pe.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('sup2api.auto_disabled_source', 'written', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET status_reason = 'plain reason without prefix', auto_disabled_source = 'modelcheck' WHERE id = $1`, noPrefixOwn); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if out := setInspected("modelcheck", noPrefixOwn, clear, ""); !out.GetChanged() || rowState(noPrefixOwn) != "active||" {
		t.Fatalf("clear by source without reason prefix failed: %v %s", out, rowState(noPrefixOwn))
	}

	prefixWithoutSource := pe.account("codex", "oauth", probeKey, `status = 'auto_disabled', status_reason = 'modelcheck: lookalike without source'`)
	if out := setInspected("modelcheck", prefixWithoutSource, clear, ""); out.GetChanged() ||
		rowState(prefixWithoutSource) != "auto_disabled||modelcheck: lookalike without source" {
		t.Fatalf("clear must not match reason prefix when source is empty: %v %s", out, rowState(prefixWithoutSource))
	}

	// 3. Overwritten disables change auto_disabled_source and are no longer recovered:
	//   (a) overwritten by manual disable;
	//   (b) overwritten by usage_limit;
	//   (c) overwritten by failure policy (ApplyAccountAutomaticState).
	overManual := pe.account("codex", "oauth", probeKey, "")
	overLimit := pe.account("codex", "oauth", probeKey, "")
	overPolicy := pe.account("codex", "oauth", probeKey, "")
	otherPlugin := pe.account("codex", "oauth", probeKey, "")
	for _, id := range []int64{overManual, overLimit, overPolicy} {
		setInspected("modelcheck", id, disable, "initial mismatch")
	}
	setInspected("otherprobe", otherPlugin, disable, "other plugin disable")

	// (a) Manual disable via PATCH -> trigger clears auto_disabled_source to ''.
	if code, body := pe.do("PATCH", "/accounts/"+itoa(overManual), map[string]any{"status": "disabled", "schedulable": false}); code != 200 {
		t.Fatalf("PATCH disabled: %d %s", code, body)
	}
	// (b) Re-enabled then disabled by usage_limit -> auto_disabled_source = 'usage_limit'.
	if code, body := pe.do("PATCH", "/accounts/"+itoa(overLimit), map[string]any{"status": "active", "schedulable": true}); code != 200 {
		t.Fatalf("PATCH active: %d %s", code, body)
	}
	pe.exec1(`INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id, account_id, protocol, endpoint, status_code, success,
		total_cost, billing_status, billing_detail, rate_multiplier, input_tokens, output_tokens)
		VALUES ('u-over', 1, 1, 1, $1, 'openai.responses', '/v1/responses', 200, true, 10, 'billed', '{"cost":"10"}', 1, 10, 10) RETURNING id`, overLimit)
	if err := foldUsage(ctx, pe.db.Gorm); err != nil {
		t.Fatal(err)
	}
	if code, body := pe.do("PUT", "/accounts/"+itoa(overLimit)+"/usage-limit", map[string]any{
		"enabled": true, "amount": "5", "period": "none", "period_count": 1, "timezone": "UTC",
	}); code != 200 {
		t.Fatalf("PUT usage-limit: %d %s", code, body)
	}
	// (c) Overwritten by failure policy (unlimited automatic disable) -> auto_disabled_source = ''.
	if _, err := pe.svc.ApplyAccountAutomaticState(ctx, overPolicy, &pluginv1.AccountAutomaticState{
		Action: disable, Reason: "failure policy: token revoked",
	}); err != nil {
		t.Fatal(err)
	}

	resp, byID := listSources()
	wantSource := map[int64]string{
		own:                 "modelcheck",
		overManual:          "",
		overLimit:           "usage_limit",
		overPolicy:          "",
		otherPlugin:         "otherprobe",
		prefixWithoutSource: "",
	}
	for id, w := range wantSource {
		if got := byID[id].GetAutoDisabledSource(); got != w {
			t.Fatalf("account %d (status=%s): auto_disabled_source = %q, want %q", id, byID[id].GetStatus(), got, w)
		}
	}
	raw, _ := json.Marshal(resp)
	for _, reasonText := range []string{"secret-mismatch-reason", "token revoked", "lookalike"} {
		if strings.Contains(string(raw), reasonText) {
			t.Fatalf("reason text %q leaked in ListInspectableAccounts: %s", reasonText, raw)
		}
	}

	// None of the overwritten or other-plugin accounts can be cleared by modelcheck,
	// nor can another platform plugin's SetAccountAutomaticState lift modelcheck's disable.
	for _, id := range []int64{overManual, overLimit, overPolicy, otherPlugin} {
		before := rowState(id)
		if out := setInspected("modelcheck", id, clear, ""); out.GetChanged() || rowState(id) != before {
			t.Fatalf("modelcheck CLEAR must not touch account %d: got %v %s, want %s", id, out, rowState(id), before)
		}
	}
	if out, err := pe.svc.ApplyPluginAccountAutomaticState(ctx, "codex", own, &pluginv1.AccountAutomaticState{Action: clear}); err != nil || out.GetChanged() ||
		byID[own].GetAutoDisabledSource() != "modelcheck" {
		t.Fatalf("platform plugin CLEAR must not lift modelcheck disable: %v %v %s", out, err, rowState(own))
	}

	// 4. Deferred handover under usage_limit:
	// Account overLimit is currently disabled by a lifetime usage limit ('usage_limit').
	// modelcheck disables it -> held back with deferred_auto_disable_source = 'modelcheck';
	// raising the limit hands the account over with auto_disabled_source = 'modelcheck',
	// after which modelcheck's CLEAR recovers it to 'active'.
	setInspected("modelcheck", overLimit, disable, "mismatch while limited")
	if got := strings.Join(pe.accountRow(overLimit, "status", "auto_disabled_source", "deferred_auto_disable::text", "deferred_auto_disable_source"), "|"); got != "auto_disabled|usage_limit|true|modelcheck" {
		t.Fatalf("while held back by usage_limit: %s", got)
	}
	if _, byID = listSources(); byID[overLimit].GetAutoDisabledSource() != "usage_limit" {
		t.Fatalf("while limited, exposed source = %q", byID[overLimit].GetAutoDisabledSource())
	}

	// Raise the limit so usage_limit lets go -> handover restores source='modelcheck'!
	if code, body := pe.do("PUT", "/accounts/"+itoa(overLimit)+"/usage-limit", map[string]any{
		"enabled": true, "amount": "100", "period": "none", "period_count": 1, "timezone": "UTC",
	}); code != 200 {
		t.Fatalf("raise usage-limit: %d %s", code, body)
	}
	if got := strings.Join(pe.accountRow(overLimit, "status", "auto_disabled_source", "status_reason", "deferred_auto_disable::text", "deferred_auto_disable_source"), "|"); got != "auto_disabled|modelcheck|modelcheck: mismatch while limited|false|" {
		t.Fatalf("after usage_limit handover: %s", got)
	}
	if _, byID = listSources(); byID[overLimit].GetAutoDisabledSource() != "modelcheck" {
		t.Fatalf("after handover, exposed source = %q, want modelcheck", byID[overLimit].GetAutoDisabledSource())
	}
	if out := setInspected("modelcheck", overLimit, clear, ""); !out.GetChanged() || rowState(overLimit) != "active||" {
		t.Fatalf("recover after deferred handover failed: %v %s", out, rowState(overLimit))
	}

	// 5. Reverse cases: an inspecting plugin's ACTION_DISABLE never overwrites
	// an active auto_disabled state from another source (failure policy '' or
	// another plugin, whether timed or unlimited), nor a still-running deferred
	// disable from another source under usage_limit.
	policyFirst := pe.account("codex", "oauth", probeKey, "")
	if _, err := pe.svc.ApplyAccountAutomaticState(ctx, policyFirst, &pluginv1.AccountAutomaticState{
		Action: disable, Reason: "failure policy: 429 cooldown", Release: &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: 3600},
	}); err != nil {
		t.Fatal(err)
	}
	policySnap := strings.Join(pe.accountRow(policyFirst, "status", "auto_disabled_source", "status_reason", "COALESCE(auto_disabled_until::text, '')"), "|")
	if out := setInspected("modelcheck", policyFirst, disable, "mismatch during check"); out.GetChanged() ||
		strings.Join(pe.accountRow(policyFirst, "status", "auto_disabled_source", "status_reason", "COALESCE(auto_disabled_until::text, '')"), "|") != policySnap {
		t.Fatalf("modelcheck DISABLE overwrote failure policy disable: %v (before=%s)", out, policySnap)
	}
	if out := setInspected("modelcheck", otherPlugin, disable, "mismatch on other plugin's disable"); out.GetChanged() ||
		rowState(otherPlugin) != "auto_disabled|otherprobe|otherprobe: other plugin disable" {
		t.Fatalf("modelcheck DISABLE overwrote otherprobe disable: %v %s", out, rowState(otherPlugin))
	}

	// Deferred reverse case under both lifetime and timed usage_limit:
	// while a deferred disable from failure policy (source='') is still running,
	// modelcheck's DISABLE leaves it untouched; once expired, modelcheck may record its own.
	for _, period := range []string{"none", "day"} {
		limAcct := pe.account("codex", "oauth", probeKey, "")
		pe.exec1(`INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id, account_id, protocol, endpoint, status_code, success,
			total_cost, billing_status, billing_detail, rate_multiplier, input_tokens, output_tokens)
			VALUES ($1, 1, 1, 1, $2, 'openai.responses', '/v1/responses', 200, true, 10, 'billed', '{"cost":"10"}', 1, 10, 10) RETURNING id`,
			"u-def-"+period, limAcct)
		if err := foldUsage(ctx, pe.db.Gorm); err != nil {
			t.Fatal(err)
		}
		if code, body := pe.do("PUT", "/accounts/"+itoa(limAcct)+"/usage-limit", map[string]any{
			"enabled": true, "amount": "5", "period": period, "period_count": 1, "timezone": "UTC",
		}); code != 200 {
			t.Fatalf("PUT usage-limit (%s): %d %s", period, code, body)
		}
		// Failure policy records a shorter (60s) deferred disable under the usage limit.
		if _, err := pe.svc.ApplyAccountAutomaticState(ctx, limAcct, &pluginv1.AccountAutomaticState{
			Action: disable, Reason: "failure policy: upstream ban", Release: &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: 60},
		}); err != nil {
			t.Fatal(err)
		}
		defCols := []string{"status", "auto_disabled_source", "deferred_auto_disable::text", "deferred_auto_disable_source", "deferred_auto_disable_reason", "COALESCE(deferred_auto_disabled_until::text, '')"}
		defSnap := strings.Join(pe.accountRow(limAcct, defCols...), "|")
		if !strings.HasPrefix(defSnap, "auto_disabled|usage_limit|true||failure policy: upstream ban|") {
			t.Fatalf("expected running policy deferred disable (%s), got %s", period, defSnap)
		}
		if out := setInspected("modelcheck", limAcct, disable, "mismatch while policy deferred"); out.GetChanged() ||
			strings.Join(pe.accountRow(limAcct, defCols...), "|") != defSnap {
			t.Fatalf("modelcheck DISABLE overwrote running policy deferred disable (%s): %v (before=%s)", period, out, defSnap)
		}
		if period == "none" {
			// Once the other source's deferred disable has expired, modelcheck can record its deferred disable.
			pe.exec1(`UPDATE accounts SET deferred_auto_disabled_until = now() - interval '1 minute' WHERE id = $1 RETURNING id`, limAcct)
			setInspected("modelcheck", limAcct, disable, "mismatch after policy deferred expired")
			if got := strings.Join(pe.accountRow(limAcct, "deferred_auto_disable::text", "deferred_auto_disable_source", "deferred_auto_disable_reason"), "|"); got != "true|modelcheck|modelcheck: mismatch after policy deferred expired" {
				t.Fatalf("after expired deferred disable: %s", got)
			}
		}
	}

	// Reserved source "usage_limit" cannot be impersonated as a pluginKey.
	if _, err := pe.svc.SetInspectedAccountAutoState(ctx, "usage_limit", &pluginv1.SetInspectedAccountAutoStateRequest{
		AccountId: own, Action: disable, Reason: "x",
	}); core.AsError(err).Code != "invalid_argument" {
		t.Fatalf("usage_limit pluginKey should be rejected: %v", err)
	}
}

// A probe goes the way of a request on the account's native protocol: the
// model mapping, the account's overrides, the plugin's Execute and the
// transport bridge; the stream a stream-only upstream requires; the reply
// decoded in the protocol. It changes nothing on the account.
func TestProbeAccountModelNativeResponses(t *testing.T) {
	pe := setupProbe(t)
	id := pe.account("codex", "oauth", probeKey, `model_mapping = $2::jsonb, param_override = $3::jsonb, header_override = $4::jsonb`,
		`{"gpt-5":"gpt-5-codex"}`, `{"operations":[{"mode":"set","path":"metadata.probe","value":"yes"}]}`, `{"x-override-me":"account"}`)

	out, err := pe.probe(id, "gpt-5", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !out.GetOk() || out.GetText() != "1 2 3 4 5" || out.GetProtocol() != "openai.responses" || out.GetUpstreamModel() != "gpt-5-codex" ||
		out.GetStatusCode() != 200 || out.GetErrorCode() != "" {
		t.Fatalf("probe: %v", out)
	}
	in := pe.plat.lastExec(t)
	meta, body := in.GetMeta(), gjson.ParseBytes(in.GetBody())
	if meta.GetProtocol() != "openai.responses" || meta.GetClientProtocol() != "openai.responses" || meta.GetModel() != "gpt-5-codex" ||
		meta.GetUpstreamEndpoint() != "responses" || meta.GetEndpoint() != "/v1/responses" || meta.GetAccountId() != id || !meta.GetStream() ||
		!strings.HasPrefix(meta.GetRequestId(), "probe-") || in.GetAccount().GetPlatform() != "openai" || in.GetExtractUsage() {
		t.Fatalf("the plugin was handed %v", in)
	}
	if body.Get("model").String() != "gpt-5-codex" || !body.Get("stream").Bool() || body.Get("metadata.probe").String() != "yes" ||
		body.Get("max_output_tokens").Exists() || !strings.Contains(body.Raw, "Write the integers from 1 to 300.") {
		t.Fatalf("the body is not the account's request: %s", body.Raw)
	}
	sent := pe.up.last(t)
	if sent.path != "/v1/responses" || sent.header.Get("x-bridge") != "codex-cli" || sent.header.Get("x-override-me") != "account" ||
		sent.header.Get("x-plugin-default") != "plugin" {
		t.Fatalf("the upstream got %s %v", sent.path, sent.header)
	}
	if pe.bridge.carried.Load() == 0 || !slices.Contains(pe.bridge.plugins, "codex") {
		t.Fatal("the probe did not go through codex's transport bridge")
	}
	// Nothing changed on the account: no last test, no cooldown, no use.
	if row := pe.accountRow(id, "status", "COALESCE(last_test_at::text, '')", "COALESCE(last_used_at::text, '')"); row[0] != "active" || row[1] != "" || row[2] != "" {
		t.Fatalf("the probe changed the account: %v", row)
	}
	if pe.mr.Exists(cooldownKey(id)) {
		t.Fatal("the probe put the account in cooldown")
	}
	// A limit is passed on, capped.
	if _, err := pe.probe(id, "gpt-5", 1_000_000); err != nil {
		t.Fatal(err)
	}
	if n := gjson.GetBytes(pe.plat.lastExec(t).GetBody(), "max_output_tokens").Int(); n != 16384 {
		t.Fatalf("max_output_tokens: %d", n)
	}
}

// Each native protocol is probed on its own endpoint and its reply decoded:
// openai.chat, anthropic.messages (max_tokens is required there), and
// gemini.generate (the model in the path); one whose plugin writes the
// answer goes through ExecuteStream.
func TestProbeAccountModelNativeProtocols(t *testing.T) {
	pe := setupProbe(t)
	for _, tc := range []struct {
		plugin, typ, model, protocol, path, text string
	}{
		{"openai", "apikey", "gpt-4o", "openai.chat", "/v1/chat/completions", "6 7 8"},
		{"anthropic", "apikey", "claude-x", "anthropic.messages", "/v1/messages", "9 10"},
		{"gemini", "apikey", "gemini-x", "gemini.generate", "/v1beta/models/gemini-x:generateContent", "11 12"},
		{"bedrock", "aws", "claude-x", "anthropic.messages", "/v1/messages", "9 10"},
	} {
		id := pe.account(tc.plugin, tc.typ, probeKey, "")
		out, err := pe.probe(id, tc.model, 0)
		if err != nil || !out.GetOk() || out.GetText() != tc.text || out.GetProtocol() != tc.protocol || out.GetUpstreamModel() != tc.model {
			t.Fatalf("%s/%s: %v %v", tc.plugin, tc.typ, out, err)
		}
		sent := pe.up.last(t)
		if sent.path != tc.path || sent.header.Get("x-bridge") != "" {
			t.Fatalf("%s/%s: the upstream got %s %v", tc.plugin, tc.typ, sent.path, sent.header)
		}
		if tc.protocol == "anthropic.messages" && gjson.GetBytes(sent.body, "max_tokens").Int() <= 0 {
			t.Fatalf("%s/%s: no max_tokens: %s", tc.plugin, tc.typ, sent.body)
		}
	}
	if len(pe.answer.requests) != 1 || pe.answer.requests[0].GetMeta().GetProtocol() != "anthropic.messages" {
		t.Fatalf("ExecuteStream: %v", pe.answer.requests)
	}
}

// An endpoint whose usage the plugin reads relays inside Execute: the core
// sends it, hands the plugin the observation and still reads the reply.
func TestProbeAccountModelWaitedRelay(t *testing.T) {
	pe := setupProbe(t)
	for i := range pe.gen.plats {
		for j := range pe.gen.plats[i].Platform.Endpoints {
			if ep := &pe.gen.plats[i].Platform.Endpoints[j]; ep.ID == "chat_completions" {
				ep.UsageSource = manifest.UsageSourcePlugin
			}
		}
	}
	id := pe.account("openai", "apikey", probeKey, "")
	out, err := pe.probe(id, "gpt-4o", 0)
	if err != nil || !out.GetOk() || out.GetText() != "6 7 8" {
		t.Fatalf("probe: %v %v", out, err)
	}
	if !pe.plat.lastExec(t).GetExtractUsage() || len(pe.plat.observed) != 1 ||
		gjson.GetBytes(pe.plat.observed[0].GetObservation().GetBody(), "usage.completion_tokens").Int() != 3 {
		t.Fatalf("the plugin did not observe the reply: %v", pe.plat.observed)
	}
	// A failed exchange is handed to the plugin to classify.
	bad := pe.account("openai", "apikey", "sk-wrong", "")
	out, err = pe.probe(bad, "gpt-4o", 0)
	if err != nil || out.GetOk() || out.GetStatusCode() != 401 || pe.plat.observed[1].GetError().GetStatus() != 401 {
		t.Fatalf("failed probe: %v %v %v", out, err, pe.plat.observed)
	}
}

// A failed probe is an answer, not an error, and blames nothing on the
// account.
func TestProbeAccountModelFailure(t *testing.T) {
	pe := setupProbe(t)
	id := pe.account("openai", "apikey", "sk-wrong", "")
	out, err := pe.probe(id, "gpt-4o", 0)
	if err != nil || out.GetOk() || out.GetStatusCode() != 401 || out.GetErrorCode() != "invalid_api_key" || out.GetText() != "" ||
		out.GetProtocol() != "openai.chat" {
		t.Fatalf("probe: %v %v", out, err)
	}
	if row := pe.accountRow(id, "status", "COALESCE(last_test_at::text, '')"); row[0] != "active" || row[1] != "" || pe.mr.Exists(cooldownKey(id)) {
		t.Fatalf("a failed probe changed the account: %v", row)
	}
	// A relay to a host the plugin may not reach is refused before it goes.
	pe.plat.base = "http://upstream.not-allowed.example"
	n := len(pe.up.requests)
	out, err = pe.probe(pe.account("openai", "apikey", probeKey, ""), "gpt-4o", 0)
	if err != nil || out.GetOk() || out.GetErrorCode() == "" || len(pe.up.requests) != n {
		t.Fatalf("refused relay: %v %v", out, err)
	}
}

// Only a native dialogue protocol is probed: a model the account serves on
// openai.images alone, a protocol opened only through a conversion and a
// model the account does not list are refused; so is an account whose type
// is gone.
func TestProbeAccountModelRefusals(t *testing.T) {
	pe := setupProbe(t)
	codex := pe.account("codex", "oauth", probeKey, `model_protocols = $2::jsonb`, `[{"models":["gpt-image-2"],"protocols":["openai.images"]}]`)
	converted := pe.account("anthropic", "apikey", probeKey, `protocols = '{}', extra_protocols = '{openai.chat}'`)
	listed := pe.account("openai", "apikey", probeKey, `models = string_to_array($2, ',')`, "gpt-4o")
	orphan := pe.account("ghost", "apikey", probeKey, "")
	for _, tc := range []struct {
		id    int64
		model string
		code  string
	}{
		{codex, "gpt-image-2", "no_native_protocol"},
		{converted, "claude-x", "no_native_protocol"},
		{converted, "gpt-4o", "no_native_protocol"},
		{listed, "gpt-4o-mini", "no_native_protocol"},
		{orphan, "gpt-4o", "plugin_unavailable"},
		{999999, "gpt-4o", "not_found"},
	} {
		_, err := pe.probe(tc.id, tc.model, 0)
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != tc.code {
			t.Fatalf("account %d model %s: %v", tc.id, tc.model, err)
		}
	}
	if len(pe.plat.execs) != 0 || len(pe.up.requests) != 0 {
		t.Fatal("a refused probe reached the plugin or the upstream")
	}
}

// The plugin's automatic disable carries its key, follows the account's
// switch, never touches a manual disable, and its clear lifts only its own.
func TestSetInspectedAccountAutoState(t *testing.T) {
	pe := setupProbe(t)
	ctx := context.Background()
	set := func(id int64, action pluginv1.AccountAutomaticState_Action, reason string) *pluginv1.SetAccountAutomaticStateResponse {
		t.Helper()
		out, err := pe.svc.SetInspectedAccountAutoState(ctx, "modelcheck", &pluginv1.SetInspectedAccountAutoStateRequest{AccountId: id, Action: action, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	statusOf := func(id int64) string { return strings.Join(pe.accountRow(id, "status", "status_reason"), "|") }
	disable, clear := pluginv1.AccountAutomaticState_ACTION_DISABLE, pluginv1.AccountAutomaticState_ACTION_CLEAR

	id := pe.account("codex", "oauth", probeKey, "")
	if out := set(id, disable, "answered as gpt-4o"); !out.GetChanged() || statusOf(id) != "auto_disabled|modelcheck: answered as gpt-4o" {
		t.Fatalf("disable: %v %s", out, statusOf(id))
	}
	if set(id, disable, "modelcheck: answered as gpt-4o"); statusOf(id) != "auto_disabled|modelcheck: answered as gpt-4o" {
		t.Fatalf("a prefixed reason was prefixed again: %s", statusOf(id))
	}
	audits := pe.auditRows("account.automatic_state")
	if len(audits) == 0 || !strings.Contains(fmt.Sprint(audits[0]), "plugin:modelcheck") {
		t.Fatalf("audit: %v", audits)
	}
	if out := set(id, clear, ""); !out.GetChanged() || statusOf(id) != "active|" {
		t.Fatalf("clear: %v %s", out, statusOf(id))
	}

	quota := pe.account("codex", "oauth", probeKey, `status = 'auto_disabled', status_reason = 'quota exhausted'`)
	manual := pe.account("codex", "oauth", probeKey, `status = 'disabled', status_reason = 'by admin', schedulable = false`)
	optedOut := pe.account("codex", "oauth", probeKey, `auto_disable = false`)
	set(quota, clear, "")
	set(manual, clear, "")
	set(manual, disable, "answered as gpt-4o")
	set(optedOut, disable, "answered as gpt-4o")
	if statusOf(quota) != "auto_disabled|quota exhausted" || statusOf(manual) != "disabled|by admin" || statusOf(optedOut) != "active|" {
		t.Fatalf("other blocks: %s, %s, %s", statusOf(quota), statusOf(manual), statusOf(optedOut))
	}

	for _, in := range []*pluginv1.SetInspectedAccountAutoStateRequest{
		{AccountId: id, Action: disable},
		{AccountId: id, Action: disable, Reason: "modelcheck: "},
		{AccountId: id, Action: disable, Reason: "x", DurationSeconds: -1},
		{AccountId: id},
	} {
		_, err := pe.svc.SetInspectedAccountAutoState(ctx, "modelcheck", in)
		if ce := (*core.Error)(nil); !errors.As(err, &ce) || ce.Code != "invalid_argument" {
			t.Fatalf("%v: %v", in, err)
		}
	}
}
