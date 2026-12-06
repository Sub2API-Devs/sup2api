package converters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// ------------------------------------------------------------ fakes

// fakeGen is a generation of a node; who owns a protocol is not asked of
// it.
type fakeGen struct{ core.Generation }

func (fakeGen) PlatformForProtocol(string) (core.PlatformBinding, bool) {
	return core.PlatformBinding{}, false
}

type fakeRegistry struct{}

func (fakeRegistry) Current() core.Generation                       { return fakeGen{} }
func (fakeRegistry) OnChange(func(core.Generation)) (cancel func()) { return func() {} }

// fakeBus delivers what is published to its subscribers at once.
type fakeBus struct {
	core.Bus
	mu       sync.Mutex
	handlers []func([]byte)
	sent     []string
}

func (b *fakeBus) Publish(_ context.Context, channel string, payload []byte) error {
	b.mu.Lock()
	b.sent = append(b.sent, channel+" "+string(payload))
	hs := append([]func([]byte){}, b.handlers...)
	b.mu.Unlock()
	for _, h := range hs {
		h(payload)
	}
	return nil
}

func (b *fakeBus) Subscribe(_ string, h func([]byte)) (cancel func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers = append(b.handlers, h)
	return func() {}
}

// fakeNotices records what is sent and what is only recorded.
type fakeNotices struct {
	mu       sync.Mutex
	channels []core.NotificationChannelBinding
	admins   []string
	sent     []core.Notification
	recorded []core.Notification
	// reasons are why each of recorded was not queued.
	reasons []string
	// refuse fails Notify.
	refuse error
}

func (f *fakeNotices) Notify(_ context.Context, source string, n core.Notification) (core.NotifyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return core.NotifyResult{}, f.refuse
	}
	if source != core.NotificationSourceCore {
		return core.NotifyResult{}, errors.New("not the core's")
	}
	f.sent = append(f.sent, n)
	return core.NotifyResult{ID: int64(len(f.sent))}, nil
}

func (f *fakeNotices) NotificationChannels() []core.NotificationChannelBinding { return f.channels }

func (f *fakeNotices) RecordNotification(_ context.Context, _ string, n core.Notification, reason string) (core.NotifyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recorded, f.reasons = append(f.recorded, n), append(f.reasons, reason)
	return core.NotifyResult{ID: int64(len(f.recorded))}, nil
}

func (f *fakeNotices) HolderEmails(_ context.Context, permission string) ([]string, error) {
	if permission != PermManage {
		return nil, fmt.Errorf("holders of %s asked", permission)
	}
	return f.admins, nil
}

func emailChannel() []core.NotificationChannelBinding {
	return []core.NotificationChannelBinding{
		{Channel: manifest.NotificationChannel{ID: "email", Recipient: manifest.RecipientEmail}},
		{Channel: manifest.NotificationChannel{ID: "chat"}},
	}
}

// ------------------------------------------------------------ helpers

type env struct {
	*Service
	db      *store.DB
	bus     *fakeBus
	notices *fakeNotices
}

func setup(t *testing.T) *env {
	t.Helper()
	e := &env{db: testutil.DB(t), bus: &fakeBus{}, notices: &fakeNotices{}}
	e.Service = New(Deps{DB: e.db, Registry: fakeRegistry{}, Node: "node-a", Bus: e.bus, Notifier: e.notices, Recorder: e.notices, Holders: e.notices})
	e.settle = time.Millisecond
	return e
}

func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.db.SQL.ExecContext(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// plugin installs key at version with status, declaring inbound converters
// of protocols. The plugin declares the platform named as itself, so it
// owns "<key>.*".
func (e *env) plugin(t *testing.T, key, version, status string, protocols ...string) {
	t.Helper()
	var convs []declared
	for _, p := range protocols {
		convs = append(convs, declared{Protocol: p, Inbound: true})
	}
	m, _ := json.Marshal(map[string]any{"converters": convs, "platforms": []map[string]string{{"id": key}}})
	e.exec(t, `INSERT INTO plugins (key, name, status, active_version) VALUES ($1, '{}', $2, $3)
		ON CONFLICT (key) DO UPDATE SET status = $2, active_version = $3`, key, status, version)
	e.exec(t, `INSERT INTO plugin_versions (plugin_key, version, manifest, manifest_hash, package_sha256, package_size, signature_status, consent_status)
		VALUES ($1, $2, $3, 'h', 'h', 1, 'valid', 'approved')`, key, version, string(m))
}

func (e *env) providerOf(t *testing.T, protocol string) string {
	t.Helper()
	rows, err := e.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Protocol == protocol {
			return r.Provider
		}
	}
	return ""
}

type auditRow struct {
	Actor  *int64
	Action string
	Target string
	Change Change
}

func (e *env) audits(t *testing.T) []auditRow {
	t.Helper()
	rows, err := e.db.SQL.QueryContext(context.Background(), `SELECT user_id, action, target_id, detail FROM audit_logs WHERE target_type = $1 ORDER BY id`, AuditTarget)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		var detail []byte
		if err := rows.Scan(&r.Actor, &r.Action, &r.Target, &detail); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(detail, &r.Change); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

const admin = int64(7)

// ------------------------------------------------------------ tests

func TestChoose(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat", "acme.chat")
	e.plugin(t, "off", "1.0.0", "disabled", "acme.chat")
	changed := 0
	e.OnChange(func() { changed++ })

	for name, tc := range map[string]struct {
		in   ChooseInput
		want error
	}{
		"no protocol":      {ChooseInput{Provider: "alt"}, core.ErrInvalidArgument},
		"unknown plugin":   {ChooseInput{Protocol: "acme.chat", Provider: "nobody"}, core.ErrNotFound},
		"disabled plugin":  {ChooseInput{Protocol: "acme.chat", Provider: "off"}, core.ErrConflict},
		"not declared":     {ChooseInput{Protocol: "gemini.generate", Provider: "alt"}, ErrNotDeclared},
		"unknown version":  {ChooseInput{Protocol: "acme.chat", Provider: "alt", Version: "9.9.9"}, ErrNotDeclared},
		"builtin, no word": {ChooseInput{Protocol: "openai.chat", Provider: "alt"}, ErrBuiltinUnconfirmed},
	} {
		tc.in.Actor = admin
		if ch, err := e.Choose(ctx, tc.in); ch != nil || core.AsError(err).Code != core.AsError(tc.want).Code {
			t.Errorf("%s: %+v %v, want %v", name, ch, err, tc.want)
		}
	}
	if rows, _ := e.List(ctx); len(rows) != 0 || changed != 0 || len(e.audits(t)) != 0 {
		t.Fatalf("refused choices left something: %v, %d changes", rows, changed)
	}

	// Choosing while installing, a protocol of the core with its
	// confirmation, and one of a plugin without.
	ch, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: "alt", ConfirmBuiltin: true, Installing: true, Actor: admin})
	want := &Change{Protocol: "openai.chat", Side: convert.SideInbound, From: convert.ProviderCore, To: "alt", Action: ActionChoose}
	if err != nil || !reflect.DeepEqual(ch, want) {
		t.Fatalf("choose: %+v %v", ch, err)
	}
	if ch, err := e.Choose(ctx, ChooseInput{Protocol: "acme.chat", Provider: "alt", Actor: admin}); err != nil || ch.From != "acme" || ch.Action != ActionSwitch {
		t.Fatalf("switch: %+v %v", ch, err)
	}
	// The same choice again changes nothing.
	if ch, err := e.Choose(ctx, ChooseInput{Protocol: "acme.chat", Provider: "alt", Actor: admin}); err != nil || ch != nil {
		t.Fatalf("same choice: %+v %v", ch, err)
	}
	rows, err := e.List(ctx)
	if err != nil || len(rows) != 2 || rows[0].Protocol != "acme.chat" || rows[0].Owner != "acme" || rows[0].ChosenBy != admin ||
		rows[1].Owner != convert.ProviderCore || rows[1].ChosenAt.IsZero() {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	wantChoices := []convert.Choice{
		{Protocol: "acme.chat", Side: convert.SideInbound, Provider: "alt"},
		{Protocol: "openai.chat", Side: convert.SideInbound, Provider: "alt"},
	}
	if got := e.Choices(); !reflect.DeepEqual(got, wantChoices) || changed != 2 {
		t.Fatalf("choices this node holds: %+v, %d changes", got, changed)
	}
	if len(e.bus.sent) != 2 || e.bus.sent[0] != core.ChannelPluginEvents+` {"type":"converters"}` {
		t.Fatalf("broadcasts: %v", e.bus.sent)
	}

	// The owner takes the choice back: the row goes.
	if ch, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: convert.ProviderCore, Actor: admin}); err != nil || ch.From != "alt" || ch.To != convert.ProviderCore {
		t.Fatalf("back to the owner: %+v %v", ch, err)
	}
	if got := e.providerOf(t, "openai.chat"); got != "" {
		t.Fatalf("openai.chat is still %s's", got)
	}
	audits := e.audits(t)
	if len(audits) != 3 || audits[0].Action != AuditChoose || *audits[0].Actor != admin || audits[0].Target != "openai.chat/inbound" ||
		!reflect.DeepEqual(audits[0].Change, *want) || audits[2].Change.To != convert.ProviderCore {
		t.Fatalf("audit: %+v", audits)
	}
}

// A choice is taken back when its provider was uninstalled, was disabled,
// or runs a version that no longer declares the converter; a provider not
// enabled yet or in a rollout keeps it.
func TestReconcile(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.notices.channels, e.notices.admins = emailChannel(), []string{"a@x.com", "b@x.com"}
	for _, key := range []string{"gone", "off", "less", "kept", "new", "rolling"} {
		e.plugin(t, key, "1.0.0", "enabled", "p."+key)
		if _, err := e.Choose(ctx, ChooseInput{Protocol: "p." + key, Provider: key, Actor: admin}); err != nil {
			t.Fatal(err)
		}
	}
	if changes, err := e.Reconcile(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("nothing to take back: %+v %v", changes, err)
	}

	e.exec(t, `DELETE FROM plugins WHERE key = 'gone'`)
	e.exec(t, `UPDATE plugins SET status = 'disabled' WHERE key = 'off'`)
	e.plugin(t, "less", "2.0.0", "enabled") // upgraded: declares nothing any more
	e.exec(t, `UPDATE plugins SET status = 'installed', active_version = NULL WHERE key = 'new'`)
	e.plugin(t, "rolling", "2.0.0", "upgrading")
	e.bus.sent = nil

	changes, err := e.Reconcile(ctx)
	want := []Change{
		{Protocol: "p.gone", Side: convert.SideInbound, From: "gone", Action: ActionRevert, Reason: ReasonUninstalled},
		{Protocol: "p.less", Side: convert.SideInbound, From: "less", Action: ActionRevert, Reason: ReasonUndeclared},
		{Protocol: "p.off", Side: convert.SideInbound, From: "off", Action: ActionRevert, Reason: ReasonDisabled},
	}
	if err != nil || !reflect.DeepEqual(changes, want) {
		t.Fatalf("taken back: %+v %v", changes, err)
	}
	var left []string
	for _, c := range e.Choices() {
		left = append(left, c.Provider)
	}
	if !reflect.DeepEqual(left, []string{"kept", "new", "rolling"}) {
		t.Fatalf("choices left: %v", left)
	}
	if len(e.bus.sent) != 1 {
		t.Fatalf("broadcasts: %v", e.bus.sent)
	}
	audits := e.audits(t)
	reverts := audits[len(audits)-3:]
	for i, a := range reverts {
		if a.Action != AuditRevert || a.Actor != nil || !reflect.DeepEqual(a.Change, want[i]) {
			t.Errorf("audit %d: %+v", i, a)
		}
	}

	// One notification for the pass, to the administrators, over the
	// channel that takes e-mail addresses.
	if len(e.notices.sent) != 1 || len(e.notices.recorded) != 0 {
		t.Fatalf("notifications: %d sent, %d recorded", len(e.notices.sent), len(e.notices.recorded))
	}
	n := e.notices.sent[0]
	if n.Kind != core.NotificationKindConverterReverted || n.Channel != "email" || !reflect.DeepEqual(n.Recipients, e.notices.admins) ||
		n.Severity != core.SeverityWarning || !strings.Contains(n.Body, "p.gone") || !strings.Contains(n.Body, ReasonDisabled) {
		t.Fatalf("notification: %+v", n)
	}

	// A second pass, on this node or another, finds nothing: once.
	if changes, err := e.Reconcile(ctx); err != nil || len(changes) != 0 || len(e.notices.sent) != 1 {
		t.Fatalf("second pass: %+v %v", changes, err)
	}
}

// The loop reconciles when a plugin changes: disabling the provider hands
// the side back without anyone asking.
func TestFollowsPluginEvents(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	e.plugin(t, "alt", "1.0.0", "enabled", "acme.chat")
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "acme.chat", Provider: "alt", Actor: admin}); err != nil {
		t.Fatal(err)
	}
	// Another node, started later, reads the choice.
	other := New(Deps{DB: e.db, Registry: fakeRegistry{}, Bus: e.bus, Recorder: e.notices})
	other.settle = time.Millisecond
	e.Start(ctx)
	other.Start(ctx)
	t.Cleanup(func() { e.Stop(ctx); other.Stop(ctx) })
	eventually(t, func() bool { return len(other.Choices()) == 1 })

	e.exec(t, `UPDATE plugins SET status = 'disabled' WHERE key = 'alt'`)
	_ = e.bus.Publish(ctx, core.ChannelPluginEvents, []byte(`{"type":"rollout","plugin_key":"alt"}`))
	eventually(t, func() bool { return len(e.Choices()) == 0 && len(other.Choices()) == 0 })
	// Both nodes reconciled; the choice was taken back, audited and told
	// once (no channel: recorded).
	eventually(t, func() bool {
		e.notices.mu.Lock()
		defer e.notices.mu.Unlock()
		return len(e.notices.recorded) == 1
	})
	if audits := e.audits(t); len(audits) != 2 || audits[1].Change.Reason != ReasonDisabled || audits[1].Change.To != "acme" {
		t.Fatalf("audit: %+v", audits)
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Notifications go to the administrators over the e-mail channels, in
// batches a notification can hold; with no channel or no administrator
// they are recorded only.
func TestNotices(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	inactive := []convert.Candidate{{Provider: convert.Provider{Protocol: "openai.chat", Side: convert.SideInbound, Plugin: "alt"},
		State: convert.StateInactive, Reason: convert.ReasonOwnerKept}}

	e.NoteInactive(ctx, "alt", nil)
	if len(e.notices.sent)+len(e.notices.recorded) != 0 {
		t.Fatal("told about no inactive converter")
	}
	e.NoteInactive(ctx, "alt", inactive)
	if len(e.notices.recorded) != 1 || e.notices.recorded[0].Kind != core.NotificationKindConverterInactive ||
		!strings.Contains(e.notices.recorded[0].Body, convert.ReasonOwnerKept) {
		t.Fatalf("no channel: %+v", e.notices.recorded)
	}
	e.notices.channels = emailChannel()
	e.NoteInactive(ctx, "alt", inactive)
	if len(e.notices.recorded) != 2 || len(e.notices.sent) != 0 {
		t.Fatal("no administrator: not recorded")
	}

	for i := range 25 {
		e.notices.admins = append(e.notices.admins, fmt.Sprintf("a%02d@x.com", i))
	}
	// It cannot be queued: it is kept for the record all the same, with
	// why.
	e.notices.refuse = errors.New("rate limited")
	e.NoteInactive(ctx, "alt", inactive)
	if len(e.notices.recorded) != 3 || len(e.notices.sent) != 0 || !strings.Contains(e.notices.reasons[2], "rate limited") || e.notices.reasons[0] != "" {
		t.Fatalf("not queued: %d recorded, reasons %q", len(e.notices.recorded), e.notices.reasons)
	}
	e.notices.refuse = nil
	p := convert.Provider{Protocol: "openai.chat", Side: convert.SideInbound, Plugin: "alt", Version: "1.0.0"}
	for _, tc := range []struct {
		failures, calls int
		want            bool
	}{
		{19, 19, false},  // too few failures
		{20, 401, false}, // under 5% of the calls
		{20, 400, true},  // 5%
		{500, 600, true}, // plainly
		{0, 0, false},    // idle
	} {
		if got := Unhealthy(tc.failures, tc.calls); got != tc.want {
			t.Errorf("Unhealthy(%d, %d) = %v", tc.failures, tc.calls, got)
		}
	}
	if e.NoteUnhealthy(ctx, p, 3, 100) || len(e.notices.sent) != 0 {
		t.Fatal("a healthy converter was reported")
	}
	if e.NoteUnhealthy(ctx, convert.Provider{Protocol: "openai.chat", Plugin: convert.ProviderCore}, 100, 100) {
		t.Fatal("the core's converter was reported")
	}
	if !e.NoteUnhealthy(ctx, p, 40, 100) || len(e.notices.sent) != 2 {
		t.Fatalf("unhealthy: %d sent", len(e.notices.sent))
	}
	first, second := e.notices.sent[0], e.notices.sent[1]
	if first.Kind != core.NotificationKindConverterUnhealthy || first.Channel != "email" || len(first.Recipients) != 20 || len(second.Recipients) != 5 ||
		first.DedupeSeconds != 86400 || first.DedupeKey == second.DedupeKey || !strings.HasPrefix(first.DedupeKey, "converter_unhealthy:alt:openai.chat:inbound:") {
		t.Fatalf("unhealthy notifications: %+v\n%+v", first, second)
	}
}

// Bind decides from what this node read of the database: the choices, who
// owns each protocol and whether the chosen plugin is enabled (T10b). A
// choice is in effect while its plugin is enabled and gives the converter
// here; otherwise the owner provides.
func TestBind(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat")
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: "alt", ConfirmBuiltin: true, Actor: admin}); err != nil {
		t.Fatal(err)
	}
	in, _, _ := convert.Default().Inbound("openai.chat")
	loaded := []convert.Unit{{Protocol: "openai.chat", Inbound: in, Plugin: "alt", Version: "1.0.0"}}
	side := func(units []convert.Unit) convert.SideStatus {
		t.Helper()
		if err := e.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		r, status, err := e.Bind(units, nil)
		if err != nil {
			t.Fatal(err)
		}
		st := find(t, status, "openai.chat", convert.SideInbound)
		if _, p, ok := r.Inbound("openai.chat"); !ok || p.Plugin != st.Active || p.Owner != convert.ProviderCore {
			t.Fatalf("inbound openai.chat: %+v %v, status %+v", p, ok, st)
		}
		if _, p, ok := r.Outbound("openai.chat"); !ok || p.Plugin != convert.ProviderCore {
			t.Fatalf("outbound openai.chat: %+v %v", p, ok)
		}
		return st
	}

	// Enabled and loaded here: the choice is in effect.
	if st := side(loaded); st.Active != "alt" || st.Chosen != "alt" || st.Fallback != "" || len(st.Candidates) != 2 {
		t.Fatalf("enabled and loaded: %+v", st)
	}
	// Enabled, but this node does not serve its converter: the owner
	// provides here meanwhile.
	if st := side(nil); st.Active != convert.ProviderCore || st.Chosen != "alt" || st.Fallback != convert.FallbackNotLoaded {
		t.Fatalf("enabled, not loaded: %+v", st)
	}
	// Not enabled in the database (installed only, being upgraded, failed
	// to start): the owner provides on every node, whether or not a node
	// still runs the plugin.
	for _, status := range []string{"installed", "upgrading", "enabling"} {
		e.exec(t, `UPDATE plugins SET status = $1 WHERE key = 'alt'`, status)
		for _, units := range [][]convert.Unit{loaded, nil} {
			if st := side(units); st.Active != convert.ProviderCore || st.Chosen != "alt" || st.Fallback != convert.FallbackNotEnabled {
				t.Fatalf("%s: %+v", status, st)
			}
		}
	}
	// Enabled again: the choice is back in effect, nobody chose anew.
	e.exec(t, `UPDATE plugins SET status = 'enabled' WHERE key = 'alt'`)
	if st := side(loaded); st.Active != "alt" || st.Fallback != "" {
		t.Fatalf("enabled again: %+v", st)
	}
}

// find is the status of a side in sides.
func find(t *testing.T, sides []convert.SideStatus, protocol string, side convert.Side) convert.SideStatus {
	t.Helper()
	st := findSide(sides, protocol, side)
	if st == nil {
		t.Fatalf("%s %s has no status", protocol, side)
	}
	return *st
}

// candidates renders the candidates of a side as "provider:state:reason".
func candidates(st convert.SideStatus) string {
	var out []string
	for _, c := range st.Candidates {
		out = append(out, fmt.Sprintf("%s:%s:%s", c.Plugin, c.State, c.Reason))
	}
	return strings.Join(out, " ")
}

// Who provides a side is decided from what the database says the plugins
// declare: a plugin that does not run is a candidate that cannot be chosen,
// and a version about to be installed is reviewed against it.
func TestStatusAndOffers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat", "acme.chat", "ghost.chat")
	e.plugin(t, "off", "1.0.0", "disabled", "acme.chat")
	e.plugin(t, "plain", "1.0.0", "enabled")

	sides, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := find(t, sides, "acme.chat", convert.SideInbound); st.Owner != "acme" || st.Active != "acme" ||
		candidates(st) != "acme:owner: alt:inactive:owner_kept off:inactive:plugin_disabled" {
		t.Fatalf("acme.chat: %+v", st)
	}
	if st := find(t, sides, "openai.chat", convert.SideInbound); st.Active != convert.ProviderCore || candidates(st) != "alt:inactive:owner_kept core:owner:" {
		t.Fatalf("openai.chat: %+v", st)
	}
	if st := find(t, sides, "ghost.chat", convert.SideInbound); st.Owner != "" || st.Active != "" || candidates(st) != "alt:inactive:owner_gone" {
		t.Fatalf("ghost.chat: %+v", st)
	}
	// The image protocols only a transition converter serves are the core's.
	if st := find(t, sides, "openai.images", convert.SideInbound); st.Active != convert.ProviderCore || candidates(st) != "core:owner:" {
		t.Fatalf("openai.images: %+v", st)
	}
	if got := Inactive(sides, "alt"); len(got) != 3 {
		t.Fatalf("inactive converters of alt: %+v", got)
	}

	// alt is chosen for acme.chat and then upgraded: the choice stays, the
	// owner provides until the plugin is enabled again, on every node.
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "acme.chat", Provider: "alt", Actor: admin}); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE plugins SET status = 'upgrading' WHERE key = 'alt'`)
	waiting, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := find(t, waiting, "acme.chat", convert.SideInbound); st.Chosen != "alt" || st.Active != "acme" || st.Fallback != convert.FallbackNotEnabled ||
		candidates(st) != "acme:owner: alt:inactive:chosen_not_enabled off:inactive:plugin_disabled" {
		t.Fatalf("acme.chat while alt is upgraded: %+v", st)
	}
	e.exec(t, `UPDATE plugins SET status = 'enabled' WHERE key = 'alt'`)
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "acme.chat", Provider: "acme", Actor: admin}); err != nil {
		t.Fatal(err)
	}

	// A new plugin declaring its own platform, a second converter of
	// acme.chat and one of a protocol nobody converts.
	m := &manifest.Manifest{Platforms: []manifest.Platform{{ID: "newp"}}, Converters: []manifest.Converter{
		{Protocol: "newp.chat", Inbound: true, Outbound: true}, {Protocol: "acme.chat", Inbound: true}, {Protocol: "idle.chat", Inbound: true}}}
	offers, err := e.Offers(ctx, "new", "1.0.0", m)
	if err != nil {
		t.Fatal(err)
	}
	empty := &core.ConverterImpact{Endpoints: []string{}, AccountTypes: []core.ConverterImpactType{}}
	want := []Offer{
		{Protocol: "newp.chat", Side: convert.SideInbound, Owner: "new", DefaultChoice: ChoiceKeep, Choices: []string{ChoiceKeep}, own: true},
		{Protocol: "newp.chat", Side: convert.SideOutbound, Owner: "new", DefaultChoice: ChoiceKeep, Choices: []string{ChoiceKeep}, own: true},
		{Protocol: "acme.chat", Side: convert.SideInbound, Owner: "acme", CurrentProvider: "acme", Duplicate: true,
			DefaultChoice: ChoiceKeep, Choices: []string{ChoiceKeep, ChoiceReplace}, Impact: empty},
		{Protocol: "idle.chat", Side: convert.SideInbound, DefaultChoice: ChoiceKeep, Choices: []string{ChoiceKeep, ChoiceReplace}, Impact: empty},
	}
	if !reflect.DeepEqual(offers, want) {
		t.Fatalf("offers: %+v", offers)
	}
	codes := func(c Choices) string {
		var out []string
		for _, w := range Warnings(ctx, "new", offers, c) {
			out = append(out, w.Protocol+":"+w.Code+":"+string(w.State))
		}
		return strings.Join(out, " ")
	}
	if got := codes(Choices{}); got != "acme.chat:converter_duplicate:inactive idle.chat:converter_duplicate:inactive" {
		t.Fatalf("warnings of keeping: %s", got)
	}
	replace := Choices{ConverterChoices: map[string]string{"acme.chat/inbound": ChoiceReplace, "idle.chat/inbound": ChoiceReplace}}
	if got := codes(replace); got != "" {
		t.Fatalf("warnings of replacing: %s", got)
	}
	if fe := CheckChoices(offers, replace); len(fe) != 0 {
		t.Fatalf("answers refused: %+v", fe)
	}
	bad := Choices{ConverterChoices: map[string]string{"newp.chat/inbound": ChoiceReplace, "acme.chat/outbound": ChoiceKeep, "acme.chat/inbound": "both"}}
	if fe := CheckChoices(offers, bad); len(fe) != 3 || fe[0].Code != "invalid" || fe[1].Code != "unknown" || fe[2].Code != "invalid" {
		t.Fatalf("bad answers: %+v", fe)
	}
	if offers, err := e.Offers(ctx, "plain", "1.0.0", &manifest.Manifest{}); err != nil || offers == nil || len(offers) != 0 {
		t.Fatalf("a version without converters: %+v %v", offers, err)
	}
}

// The answers kept on a version are applied once it is the active version
// of the enabled plugin, and the administrators are told of what stays out
// of effect.
func TestApplyPending(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.notices.channels, e.notices.admins = emailChannel(), []string{"root@x"}
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	e.plugin(t, "alt", "1.0.0", "enabling", "openai.chat", "acme.chat")
	answers := Choices{ConverterChoices: map[string]string{"acme.chat/inbound": ChoiceReplace, "openai.chat/inbound": ChoiceReplace, "acme.chat/outbound": ChoiceReplace}}
	if err := e.StoreChoices(ctx, e.db.Gorm, "alt", "1.0.0", answers, admin); err != nil {
		t.Fatal(err)
	}
	if kept, err := e.StoredChoices(ctx, "alt", "1.0.0"); err != nil || !reflect.DeepEqual(kept, answers) {
		t.Fatalf("kept: %+v %v", kept, err)
	}
	if changes, err := e.ApplyPending(ctx); err != nil || len(changes) != 0 || len(e.notices.sent) != 0 {
		t.Fatalf("applied while the plugin does not run: %v %v", changes, err)
	}
	e.exec(t, `UPDATE plugins SET status = 'enabled' WHERE key = 'alt'`)
	changes, err := e.ApplyPending(ctx)
	want := []Change{{Protocol: "acme.chat", Side: convert.SideInbound, From: "acme", To: "alt", Action: ActionChoose}}
	if err != nil || !reflect.DeepEqual(changes, want) {
		t.Fatalf("apply: %+v %v", changes, err)
	}
	// The core's converter was not confirmed: it stays, and that is told.
	if e.providerOf(t, "acme.chat") != "alt" || e.providerOf(t, "openai.chat") != "" {
		t.Fatal("the choices are not the answers")
	}
	if len(e.notices.sent) != 1 || e.notices.sent[0].Kind != core.NotificationKindConverterInactive || !strings.Contains(e.notices.sent[0].Body, "openai.chat") {
		t.Fatalf("notices: %+v", e.notices.sent)
	}
	if audits := e.audits(t); len(audits) != 1 || *audits[0].Actor != admin {
		t.Fatalf("audit: %+v", audits)
	}
	if kept, err := e.StoredChoices(ctx, "alt", "1.0.0"); err != nil || len(kept.ConverterChoices) != 0 {
		t.Fatalf("answers still wait: %+v %v", kept, err)
	}
	if changes, err := e.ApplyPending(ctx); err != nil || len(changes) != 0 || len(e.notices.sent) != 1 {
		t.Fatalf("applied twice: %v %v", changes, err)
	}
}

// Refreshes that overlap leave what was read last: the loop, the health
// task and whoever changed the choices all refresh, and an earlier read
// must not replace a later one.
func TestRefreshKeepsTheLastRead(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "alt", "1.0.0", "upgrading", "openai.chat")
	e.exec(t, `INSERT INTO protocol_converter_choices (protocol, side, provider_plugin_key, owner, chosen_by) VALUES ('openai.chat', 'inbound', 'alt', 'core', 7)`)

	// The first Refresh has read "upgrading" when the plugin is enabled
	// and a second Refresh starts; the first is given the time to be
	// overtaken before it keeps what it read.
	second := make(chan error, 1)
	var first atomic.Bool
	e.afterRead = func() {
		if first.Swap(true) {
			return
		}
		e.exec(t, `UPDATE plugins SET status = 'enabled' WHERE key = 'alt'`)
		go func() { second <- e.Refresh(ctx) }()
		time.Sleep(200 * time.Millisecond)
	}
	if err := e.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	want := []convert.Choice{{Protocol: "openai.chat", Side: convert.SideInbound, Provider: "alt"}}
	if got := e.Choices(); !reflect.DeepEqual(got, want) {
		t.Fatalf("held after the refreshes: %+v, want what the later one read: %+v", got, want)
	}
}

// The candidate an administrator chose already, waiting for its plugin to
// be enabled, is not offered to be switched on; nor is one of a plugin
// that does not run or that gave the side twice.
func TestActivatable(t *testing.T) {
	for reason, want := range map[string]bool{
		convert.ReasonOwnerKept:        true,
		convert.ReasonOwnerGone:        true,
		convert.ReasonNotChosen:        true,
		convert.ReasonChosenNotEnabled: false,
		convert.ReasonDuplicate:        false,
		ReasonDisabled:                 false,
	} {
		c := convert.Candidate{State: convert.StateInactive, Reason: reason, Provider: convert.Provider{Side: convert.SideInbound, Plugin: "alt"}}
		if got := activatable(c); got != want {
			t.Errorf("activatable(%s) = %v", reason, got)
		}
		st := convert.SideStatus{Candidates: []convert.Candidate{c}}
		if v := sideView(&st); len(v.Candidates) != 1 || v.Candidates[0].CanActivate != want {
			t.Errorf("can_activate of %s: %+v", reason, v.Candidates)
		}
	}
	out := convert.Candidate{Reason: convert.ReasonOutboundNotReplaceable, Provider: convert.Provider{Side: convert.SideOutbound}}
	if activatable(out) {
		t.Error("an outbound converter can be switched to")
	}
}

// A burst of plugin:events makes one pass of reconciling, two when a
// message lands after the pass began; the messages of this package make
// none.
func TestEventsSettle(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.settle = 150 * time.Millisecond
	e.Start(ctx)
	t.Cleanup(func() { e.Stop(ctx) })
	eventually(t, func() bool { return e.reconciled.Load() == 1 }) // the pass of Start

	for i := range 20 {
		_ = e.bus.Publish(ctx, core.ChannelPluginEvents, fmt.Appendf(nil, `{"type":"rollout","plugin_key":"p%d"}`, i))
	}
	eventually(t, func() bool { return e.reconciled.Load() >= 2 })
	time.Sleep(3 * e.settle)
	if n := e.reconciled.Load() - 1; n < 1 || n > 2 {
		t.Fatalf("20 messages made %d passes of reconciling, want 1 or 2", n)
	}

	before := e.reconciled.Load()
	for range 5 {
		_ = e.bus.Publish(ctx, core.ChannelPluginEvents, []byte(`{"type":"`+MessageType+`"}`))
	}
	time.Sleep(3 * e.settle)
	if n := e.reconciled.Load(); n != before {
		t.Fatalf("the messages of this package reconciled %d times", n-before)
	}
}
