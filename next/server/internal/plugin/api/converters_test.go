package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/converters"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/install"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
)

// protocolUsage counts 15 codex accounts opening openai.chat.
type protocolUsage struct{}

func (protocolUsage) ProtocolAccounts(context.Context) (map[string]core.ProtocolAccounts, error) {
	return map[string]core.ProtocolAccounts{"openai.chat": {Extra: 12, ModelRule: 3}, "openai.images": {Stale: 1}}, nil
}

func (protocolUsage) ConverterImpact(_ context.Context, protocol string) (core.ConverterImpact, error) {
	out := core.ConverterImpact{Endpoints: []string{}, AccountTypes: []core.ConverterImpactType{}}
	if protocol == "openai.chat" {
		out = core.ConverterImpact{Endpoints: []string{"chat_completions"}, Accounts: 15, AccountTypes: []core.ConverterImpactType{
			{PluginKey: "codex", Type: "codex_oauth", Label: core.LocalizedText{"en": "Codex"}, Accounts: 15}}}
	}
	return out, nil
}

// codec is a plugin that only converts: the inbound side of openai.chat
// (a protocol of the core) and the outbound side of anthropic.messages.
func codec(key string) *manifest.Manifest {
	m := pkgtest.Minimal(key, "0.1.0", "sub2api")
	m.Capabilities = append(m.Capabilities, manifest.Capability{ID: manifest.CapPlatformConverter})
	m.Converters = []manifest.Converter{{Protocol: "openai.chat", Inbound: true}, {Protocol: "anthropic.messages", Outbound: true}}
	return m
}

// as decodes a part of an answer into T.
func as[T any](t *testing.T, v any) T {
	t.Helper()
	var out T
	raw, _ := json.Marshal(v)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

// protocol is one protocol of GET /protocols.
func (h *harness) protocol(name string) converters.ProtocolView {
	h.t.Helper()
	code, out := h.do("GET", "/protocols", "admin", nil)
	if code != 200 {
		h.t.Fatalf("GET /protocols = %d %v", code, out)
	}
	for _, p := range as[[]converters.ProtocolView](h.t, data(out)["protocols"]) {
		if p.Protocol == name {
			return p
		}
	}
	h.t.Fatalf("protocol %s is not listed", name)
	return converters.ProtocolView{}
}

// The control plane of converters, from the review of a converter plugin to
// the protocols page (design #25 §H.3 – §H.5).
func TestConverterControlPlane(t *testing.T) {
	h, root := newHarness(t)
	ctx := context.Background()
	pkgBytes := pkgtest.Build(codec("codec"), root)
	sha := pkg.SHA256Hex(pkgBytes)
	chat := "openai.chat/inbound"

	// The review: what the version declares, who provides it now, what may
	// be answered, and the risks, all new on a first install.
	code, out := h.do("POST", "/plugins/review-upload", "admin", fileBody(t, pkgBytes))
	if code != 200 {
		t.Fatalf("review = %d %v", code, out)
	}
	review := as[install.Review](t, data(out))
	impact := &core.ConverterImpact{Endpoints: []string{"chat_completions"}, Accounts: 15, AccountTypes: []core.ConverterImpactType{
		{PluginKey: "codex", Type: "codex_oauth", Label: core.LocalizedText{"en": "Codex"}, Accounts: 15}}}
	wantOffers := []converters.Offer{
		{Protocol: "openai.chat", Side: "inbound", Owner: "core", Builtin: true, CurrentProvider: "core", Duplicate: true,
			DefaultChoice: "keep", Choices: []string{"keep", "replace"}, Impact: impact},
		{Protocol: "anthropic.messages", Side: "outbound", Owner: "core", Builtin: true, CurrentProvider: "core", Duplicate: true,
			DefaultChoice: "keep", Choices: []string{"keep"}},
	}
	if !reflect.DeepEqual(review.Converters, wantOffers) {
		t.Fatalf("converters = %+v", review.Converters)
	}
	if len(review.Risks) != 1 || review.Risks[0].Code != install.RiskConverter || review.Risks[0].Level != "high" || !review.Risks[0].New || review.Risks[0].Message == "" {
		t.Fatalf("risks = %+v", review.Risks)
	}
	if len(review.Warnings) != 2 || review.Warnings[0].Code != converters.WarnDuplicate || review.Warnings[0].State != "inactive" ||
		review.Warnings[0].Owner != "core" || review.Warnings[0].Provider != "codec" || review.Warnings[1].Side != "outbound" {
		t.Fatalf("warnings = %+v", review.Warnings)
	}
	if review.AnswerModes == nil || len(review.AnswerModes) != 0 {
		t.Fatalf("answer_modes = %+v", review.AnswerModes)
	}

	// An answer for a side the version does not declare, or one the side
	// does not take, fails the install.
	consent := func(c converters.Choices) string {
		raw, _ := json.Marshal(install.InstallConsent{PackageSHA256: sha, ConsentRequest: install.ConsentRequest{
			Grants: []install.GrantInput{{Permission: "kv"}}, Choices: c}})
		return string(raw)
	}
	for _, bad := range []map[string]string{{"gemini.generate/inbound": "replace"}, {"anthropic.messages/outbound": "replace"}, {chat: "maybe"}} {
		if code, out = h.do("POST", "/plugins/upload", "admin", consentFileBody(t, pkgBytes, consent(converters.Choices{ConverterChoices: bad}))); code != http.StatusBadRequest {
			t.Fatalf("install with %v = %d %v", bad, code, out)
		}
	}
	// Replacing a converter of the core without confirm_builtin installs
	// the plugin and keeps the core's.
	code, out = h.do("POST", "/plugins/upload", "admin", consentFileBody(t, pkgBytes, consent(converters.Choices{ConverterChoices: map[string]string{chat: "replace"}})))
	warnings := as[[]converters.Warning](t, data(out)["warnings"])
	if code != 200 || len(warnings) != 2 || warnings[0].Code != converters.WarnBuiltinUnconfirmed || warnings[0].State != "inactive" || warnings[1].Code != converters.WarnDuplicate {
		t.Fatalf("install = %d %v", code, out)
	}
	if code, out = h.do("POST", "/plugins/codec/enable", "admin", nil); code != 200 || len(as[[]converters.Warning](t, data(out)["warnings"])) != 2 || data(out)["action"] != "enable" {
		t.Fatalf("enable = %d %v", code, out)
	}
	if changes, err := h.conv.ApplyPending(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("unconfirmed answers were applied: %v %v", changes, err)
	}
	// Applied or not, the answers of a version are looked at once.
	if kept, err := h.conv.StoredChoices(ctx, "codec", "0.1.0"); err != nil || len(kept.ConverterChoices) != 0 {
		t.Fatalf("answers still wait: %+v %v", kept, err)
	}

	// The protocols page: the core keeps openai.chat, codec waits.
	if code, _ = h.do("GET", "/protocols", "viewer", nil); code != http.StatusForbidden {
		t.Fatalf("viewer reads the protocols = %d", code)
	}
	p := h.protocol("openai.chat")
	wantCandidate := converters.CandidateView{ActiveView: converters.ActiveView{Provider: "codec", Version: "0.1.0", State: "inactive"}, Reason: "owner_kept", CanActivate: true}
	if p.Owner != "core" || p.Platform != "openai" || p.Domain != "chat" || p.Label["en"] != "OpenAI Chat Completions" ||
		!reflect.DeepEqual(p.Inbound.Active, &converters.ActiveView{Provider: "core", State: "owner"}) ||
		!reflect.DeepEqual(p.Inbound.Candidates, []converters.CandidateView{wantCandidate}) ||
		!reflect.DeepEqual(p.Inbound.Choice, &converters.ChoiceView{Provider: "core"}) ||
		p.Outbound.Replaceable == nil || *p.Outbound.Replaceable || p.Accounts != (core.ProtocolAccounts{Extra: 12, ModelRule: 3}) || len(p.Warnings) != 0 {
		t.Fatalf("openai.chat = %+v", p)
	}
	if out := h.protocol("anthropic.messages").Outbound; len(out.Candidates) != 1 || out.Candidates[0].Reason != "outbound_not_replaceable" || out.Candidates[0].CanActivate {
		t.Fatalf("anthropic.messages outbound = %+v", out)
	}
	// A protocol only a transition converter serves is the core's, and its
	// stale accounts are warned about.
	if img := h.protocol("openai.images"); img.Inbound.Active == nil || img.Inbound.Active.Provider != "core" || len(img.Warnings) != 1 || img.Warnings[0].Code != converters.WarnStale {
		t.Fatalf("openai.images = %+v", img)
	}

	// Switching: a dry run tells the impact, a protocol of the core needs
	// its confirmation, an unknown provider is refused.
	put := func(token string, body map[string]any) (int, map[string]any) {
		return h.do("PUT", "/protocols/openai.chat/converters/inbound", token, body)
	}
	if code, out = put("admin", map[string]any{"provider": "codec", "dry_run": true}); code != 200 || !reflect.DeepEqual(as[*core.ConverterImpact](t, data(out)["impact"]), impact) {
		t.Fatalf("dry run = %d %v", code, out)
	}
	if code, out = put("admin", map[string]any{"provider": "codec"}); code != http.StatusConflict || as[core.Error](t, out["error"]).Code != "builtin_replace_unconfirmed" {
		t.Fatalf("unconfirmed switch = %d %v", code, out)
	}
	if code, out = put("admin", map[string]any{"provider": "nobody", "confirm_builtin": true}); code != http.StatusBadRequest {
		t.Fatalf("unknown provider = %d %v", code, out)
	}
	if code, _ = h.do("PUT", "/protocols/acme.chat/converters/inbound", "admin", map[string]any{"provider": "codec"}); code != http.StatusNotFound {
		t.Fatalf("unknown protocol = %d", code)
	}
	if code, _ = put("viewer", map[string]any{"provider": "codec", "confirm_builtin": true}); code != http.StatusForbidden {
		t.Fatalf("viewer switches = %d", code)
	}
	if h.protocol("openai.chat").Inbound.Active.Provider != "core" {
		t.Fatal("a refused switch changed the provider")
	}
	code, out = put("admin", map[string]any{"provider": "codec", "confirm_builtin": true})
	p = as[converters.ProtocolView](t, out["data"])
	if code != 200 || !reflect.DeepEqual(p.Inbound.Active, &converters.ActiveView{Provider: "codec", Version: "0.1.0", State: "replaced"}) ||
		p.Inbound.Choice.Provider != "codec" || p.Inbound.Choice.ChosenBy == nil || *p.Inbound.Choice.ChosenBy != "admin@x" || p.Inbound.Choice.ChosenAt == nil ||
		len(p.Inbound.Candidates) != 1 || p.Inbound.Candidates[0].Provider != "core" || p.Inbound.Candidates[0].Reason != "not_chosen" {
		t.Fatalf("switch = %d %+v", code, out)
	}

	// The matrix and the plugin's own converters follow.
	code, out = h.do("GET", "/protocols/matrix", "admin", nil)
	cells := as[[]converters.MatrixCell](t, data(out)["cells"])
	found, images := false, false
	for _, c := range cells {
		if c.Client == "openai.chat" && c.Upstream == "anthropic.messages" {
			found = c.Grade == "fair" && c.InboundProvider == "codec" && c.OutboundProvider == "core" && c.Domain == "chat"
		}
		if c.Client == "openai.images" {
			images = c.Domain == "images"
		}
	}
	if code != 200 || !found || !images || len(as[[]string](t, data(out)["protocols"])) == 0 {
		t.Fatalf("matrix = %d %v", code, out)
	}
	// Each protocol of the matrix comes with its domain, in the same order.
	domains := as[[]converters.MatrixProtocol](t, data(out)["domains"])
	protocols := as[[]string](t, data(out)["protocols"])
	if len(domains) != len(protocols) {
		t.Fatalf("domains %v for protocols %v", domains, protocols)
	}
	for i, d := range domains {
		want := map[string]string{"openai.chat": "chat", "anthropic.messages": "chat", "openai.images": "images", "openai.responses": "chat"}[d.Protocol]
		if d.Protocol != protocols[i] || d.Domain == "" || want != "" && d.Domain != want {
			t.Fatalf("domains[%d] = %+v (protocol %s)", i, d, protocols[i])
		}
	}
	wantConverters := []PluginConverter{
		{Protocol: "anthropic.messages", Side: "outbound", State: "inactive", Reason: "outbound_not_replaceable", Owner: "core", ActiveProvider: "core"},
		{Protocol: "openai.chat", Side: "inbound", State: "replaced", Owner: "core", ActiveProvider: "codec"},
	}
	code, out = h.do("GET", "/plugins/codec", "admin", nil)
	detail := as[PluginSummary](t, data(out))
	if code != 200 || !reflect.DeepEqual(detail.Converters, wantConverters) || detail.InactiveConverters != 1 || detail.AnswerModes == nil || detail.Advisories == nil {
		t.Fatalf("plugin = %d %+v", code, detail)
	}
	code, out = h.do("GET", "/plugins", "admin", nil)
	list := as[[]PluginSummary](t, out["data"])
	if code != 200 || len(list) != 1 || !reflect.DeepEqual(list[0].Converters, wantConverters) || list[0].InactiveConverters != 1 {
		t.Fatalf("plugins = %d %+v", code, list)
	}

	// Back to the owner, then the record of both changes, the newest first.
	if code, out = put("admin", map[string]any{"provider": "core"}); code != 200 || as[converters.ProtocolView](t, out["data"]).Inbound.Active.Provider != "core" {
		t.Fatalf("back to the owner = %d %v", code, out)
	}
	code, out = h.do("GET", "/protocols/events?protocol=openai.chat", "admin", nil)
	events := as[[]converters.EventView](t, data(out)["items"])
	if code != 200 || len(events) != 2 || events[0].From != "codec" || events[0].To != "core" || events[1].Action != "switch" || events[1].Side != "inbound" ||
		events[1].Actor == nil || *events[1].Actor != "admin@x" || events[1].At.IsZero() {
		t.Fatalf("events = %d %+v", code, events)
	}
	if code, out = h.do("GET", "/protocols/events?protocol=gemini.generate", "admin", nil); code != 200 || len(as[[]converters.EventView](t, data(out)["items"])) != 0 {
		t.Fatalf("events of another protocol = %d %v", code, out)
	}
	if code, _ = h.do("GET", "/protocols/events?since=yesterday", "admin", nil); code != http.StatusBadRequest {
		t.Fatalf("bad since = %d", code)
	}
}

// The answers of a consent wait on the version and take effect once it
// runs; an enable carrying answers replaces them.
func TestConverterChoicesOfInstall(t *testing.T) {
	h, root := newHarness(t)
	ctx := context.Background()
	if code, out := h.do("POST", "/plugins/upload", "admin", fileBody(t, pkgtest.Build(codec("codec"), root))); code != 200 {
		t.Fatalf("upload = %d %v", code, out)
	}
	// The stored review lists the same converters as the preview.
	code, out := h.do("GET", "/plugins/codec/versions/0.1.0/review", "admin", nil)
	if review := as[install.Review](t, data(out)); code != 200 || len(review.Converters) != 2 || len(review.Risks) != 1 || len(review.Warnings) != 2 {
		t.Fatalf("review = %d %v", code, out)
	}
	req := install.ConsentRequest{Grants: []install.GrantInput{{Permission: "kv"}},
		Choices: converters.Choices{ConverterChoices: map[string]string{"openai.chat/inbound": "replace"}}}
	code, out = h.do("POST", "/plugins/codec/versions/0.1.0/consent", "admin", req)
	if warnings := as[[]converters.Warning](t, data(out)["warnings"]); code != 200 || len(warnings) != 2 || warnings[0].Code != converters.WarnBuiltinUnconfirmed {
		t.Fatalf("consent = %d %v", code, out)
	}
	// The review of the approved version shows the answer kept on it as the side's default.
	code, out = h.do("GET", "/plugins/codec/versions/0.1.0/review", "admin", nil)
	if review := as[install.Review](t, data(out)); code != 200 || review.Converters[0].DefaultChoice != converters.ChoiceReplace || review.Converters[1].DefaultChoice != converters.ChoiceKeep {
		t.Fatalf("review of the approved version = %d %+v", code, review.Converters)
	}
	// Approved, not running: nothing is replaced yet.
	if changes, err := h.conv.ApplyPending(ctx); err != nil || len(changes) != 0 || h.protocol("openai.chat").Inbound.Active.Provider != "core" {
		t.Fatalf("answers applied before the version runs: %v %v", changes, err)
	}
	// The consent did not confirm: the enable confirms the answers that wait.
	if code, out = h.do("POST", "/plugins/codec/enable", "admin", map[string]any{"confirm_builtin": true}); code != 200 || len(as[[]converters.Warning](t, data(out)["warnings"])) != 1 {
		t.Fatalf("enable = %d %v", code, out)
	}
	changes, err := h.conv.ApplyPending(ctx)
	if err != nil || len(changes) != 1 || changes[0].Action != converters.ActionChoose || changes[0].To != "codec" {
		t.Fatalf("apply = %+v %v", changes, err)
	}
	if p := h.protocol("openai.chat"); p.Inbound.Active.Provider != "codec" || *p.Inbound.Choice.ChosenBy != "admin@x" {
		t.Fatalf("openai.chat = %+v", p.Inbound)
	}
	// Applied once.
	if changes, err := h.conv.ApplyPending(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("applied twice: %v %v", changes, err)
	}
	code, out = h.do("GET", "/protocols/events", "admin", nil)
	if events := as[[]converters.EventView](t, data(out)["items"]); code != 200 || len(events) != 1 || events[0].Action != "choose" || *events[0].Actor != "admin@x" {
		t.Fatalf("events = %d %v", code, out)
	}

	// An upgrade carrying answers keeps them on its version, checked.
	if code, out = h.do("POST", "/plugins/codec/upgrade", "admin", map[string]any{"version": "0.1.0", "converter_choices": map[string]string{"nope/inbound": "replace"}}); code != http.StatusBadRequest {
		t.Fatalf("upgrade with a bad answer = %d %v", code, out)
	}
	if code, out = h.do("POST", "/plugins/codec/upgrade", "admin", map[string]any{"version": "0.1.0", "converter_choices": map[string]string{"anthropic.messages/outbound": "keep"}}); code != 200 ||
		data(out)["action"] != "upgrade" || data(out)["warnings"] == nil {
		t.Fatalf("upgrade = %d %v", code, out)
	}
}

// Approving a version that starts converting (or writing) answers takes
// plugin:grant:high, on its consent and on an install carrying one (403
// answer_risk_forbidden, the upload undone). Enabling the approved version
// goes by that approval, and so does a later version with the same risks.
func TestAnswerRiskTakesGrantHigh(t *testing.T) {
	h, root := newHarness(t)
	ctx := context.Background()
	if _, err := h.db.SQL.ExecContext(ctx, `INSERT INTO users (email, password_hash) VALUES ('nobody@x', 'x'), ('manager@x', 'x'), ('runner@x', 'x'), ('installer@x', 'x')`); err != nil {
		t.Fatal(err)
	}
	forbidden := func(step string, code int, out map[string]any) {
		t.Helper()
		e, _ := out["error"].(map[string]any)
		details, _ := e["details"].(map[string]any)
		if code != http.StatusForbidden || e["code"] != "answer_risk_forbidden" || details["permission"] != install.PermGrantHigh ||
			!reflect.DeepEqual(details["risks"], []any{install.RiskConverter}) {
			t.Fatalf("%s = %d %v", step, code, out)
		}
	}
	pkgBytes := pkgtest.Build(codec("codec"), root)
	next := codec("codec")
	next.Version = "0.2.0"
	converting := codec("plain")
	converting.Version = "0.2.0"
	src := h.serveMarketPackages("sub2api", pkg.TrustOfficial, map[string]map[string][]byte{
		"codec": {"0.1.0": pkgBytes, "0.2.0": pkgtest.Build(next, root)},
		"plain": {"0.1.0": pkgtest.Build(pkgtest.Minimal("plain", "0.1.0", "sub2api"), root), "0.2.0": pkgtest.Build(converting, root)},
	})
	mkt := func(key, ver string) map[string]any {
		return map[string]any{"source_id": src, "publisher": "sub2api", "key": key, "version": ver}
	}
	consent := install.ConsentRequest{Grants: []install.GrantInput{{Permission: "kv"}}}

	// An install carrying the consent: refused, and nothing stays recorded.
	withConsent := mkt("codec", "0.1.0")
	withConsent["consent"] = install.InstallConsent{PackageSHA256: pkg.SHA256Hex(pkgBytes), ConsentRequest: consent}
	code, out := h.do("POST", "/plugins/install-from-market", "installer", withConsent)
	forbidden("install with consent", code, out)
	if p, v := h.pluginRows(); p != 0 || v != 0 {
		t.Fatalf("the refused install left %d plugins, %d versions", p, v)
	}

	// The consent of a recorded version: refused, the version still waits.
	if code, out = h.do("POST", "/plugins/install-from-market", "installer", mkt("codec", "0.1.0")); code != 200 {
		t.Fatalf("market install = %d %v", code, out)
	}
	code, out = h.do("POST", "/plugins/codec/versions/0.1.0/consent", "installer", consent)
	forbidden("consent", code, out)
	if code, out = h.do("GET", "/plugins/codec/versions/0.1.0/review", "installer", nil); code != 200 || data(out)["consent_status"] != install.ConsentAwaiting {
		t.Fatalf("review after the refused consent = %d %v", code, out)
	}

	// An operator with plugin:grant:high approves; enabling takes no more than plugin:manage.
	if code, out = h.do("POST", "/plugins/codec/versions/0.1.0/consent", "admin", consent); code != 200 {
		t.Fatalf("consent of an administrator = %d %v", code, out)
	}
	if code, out = h.do("POST", "/plugins/codec/enable", "installer", nil); code != 200 {
		t.Fatalf("enable of the approved version = %d %v", code, out)
	}

	// The next version converts as the approved one does: no new risk, nothing more to hold.
	code, out = h.do("POST", "/plugins/install-from-market", "installer", mkt("codec", "0.2.0"))
	if code != 200 {
		t.Fatalf("install of the next version = %d %v", code, out)
	}
	if data(out)["consent_status"] != install.ConsentApproved {
		t.Fatalf("the next version is not approved by the approval it replaces: %v", out)
	}

	// An upgrade of a plugin that converted nothing to a version that
	// converts: the risk is new, and held like a first install's.
	if code, out = h.do("POST", "/plugins/install-from-market", "installer", mkt("plain", "0.1.0")); code != 200 {
		t.Fatalf("install of the plain version = %d %v", code, out)
	}
	if code, out = h.do("POST", "/plugins/plain/versions/0.1.0/consent", "admin", consent); code != 200 {
		t.Fatalf("consent of the plain version = %d %v", code, out)
	}
	if code, out = h.do("POST", "/plugins/plain/enable", "installer", nil); code != 200 {
		t.Fatalf("enable of the plain version = %d %v", code, out)
	}
	code, out = h.do("POST", "/plugins/install-from-market", "installer", mkt("plain", "0.2.0"))
	if code != 200 || data(out)["consent_status"] != install.ConsentAwaiting {
		t.Fatalf("install of the converting version = %d %v", code, out)
	}
	code, out = h.do("POST", "/plugins/plain/versions/0.2.0/consent", "installer", consent)
	forbidden("consent of the converting upgrade", code, out)
	if code, out = h.do("POST", "/plugins/plain/versions/0.2.0/consent", "admin", consent); code != 200 {
		t.Fatalf("consent of an administrator to the converting upgrade = %d %v", code, out)
	}
}
