package converters

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// convGen is fakeGen with plugins serving converters.
type convGen struct {
	fakeGen
	providers []core.ConverterBinding
}

func (g convGen) ConverterProviders() []core.ConverterBinding { return g.providers }

// brokenClient is a ConverterService whose every call fails.
type brokenClient struct{ core.ConverterPlugin }

func (brokenClient) ParseRequest(context.Context, *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	return nil, errors.New("the plugin is gone")
}

func provider(key, irVersion string, protocols ...string) core.ConverterBinding {
	b := core.ConverterBinding{Plugin: core.PluginInfo{Key: key, Version: "1.0.0"}, Client: brokenClient{}, IRVersion: irVersion}
	for _, p := range protocols {
		b.Converters = append(b.Converters, manifest.Converter{Protocol: p, Inbound: true, Outbound: true})
	}
	return b
}

// inboundOf is who parses protocol on the node of s now, "" for nobody.
func inboundOf(s *Service, protocol string) string {
	_, p, _ := s.Registry().Inbound(protocol)
	return p.Plugin
}

// The converters in effect on a node follow its plugins and what the
// database says: the registry the gateway and the account module ask for
// is bound again when either changes. A choice is in effect while its
// plugin is enabled and this node serves its converter; otherwise the
// owner provides (T10b).
func TestLiveRegistry(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, ok := e.Conversion("acme.chat", "openai.chat"); ok {
		t.Fatal("no plugin runs: only the core's converters")
	}
	if _, ok := e.Conversion("anthropic.messages", "openai.chat"); !ok {
		t.Fatal("the core's converters are there from the start")
	}

	// acme serves the converter of its own protocol; alt brings one of the
	// core's protocol and one of acme's, neither in effect unchosen.
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat", "acme.chat")
	if err := e.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	g := convGen{providers: []core.ConverterBinding{provider("acme", "1.0", "acme.chat"), provider("alt", "1.3", "openai.chat", "acme.chat")}}
	e.rebind(g)
	c, ok := e.Conversion("acme.chat", "openai.chat")
	if !ok || c.Inbound != (core.ConverterProvider{Provider: "acme", Version: "1.0.0"}) || c.Outbound.Provider != convert.ProviderCore {
		t.Fatalf("acme.chat -> openai.chat: %+v %v", c, ok)
	}
	if got := inboundOf(e.Service, "openai.chat"); got != convert.ProviderCore {
		t.Fatalf("openai.chat inbound: %s", got)
	}

	// An administrator hands openai.chat to alt: this node follows once it
	// reads the choice (Choose reads it here; rebindCurrent is for the
	// registry's generation, the fake one, so the node is bound by hand).
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: "alt", ConfirmBuiltin: true}); err != nil {
		t.Fatal(err)
	}
	e.rebind(g)
	if got := inboundOf(e.Service, "openai.chat"); got != "alt" {
		t.Fatalf("openai.chat inbound after the choice: %s", got)
	}
	if _, p, _ := e.Registry().Outbound("openai.chat"); p.Plugin != convert.ProviderCore {
		t.Fatalf("the outbound side stays the owner's: %+v", p)
	}

	// The chosen plugin is gone from the node while the database says it
	// is enabled: the owner parses openai.chat here until it is back.
	e.rebind(convGen{providers: g.providers[:1]})
	if got := inboundOf(e.Service, "openai.chat"); got != convert.ProviderCore {
		t.Fatalf("openai.chat inbound without the chosen plugin: %q, want the owner's", got)
	}
	e.rebind(g)
	if got := inboundOf(e.Service, "openai.chat"); got != "alt" {
		t.Fatalf("openai.chat inbound with the chosen plugin back: %s", got)
	}

	// The database says the plugin is being upgraded: the owner provides,
	// though this node still runs the plugin.
	e.exec(t, `UPDATE plugins SET status = 'upgrading' WHERE key = 'alt'`)
	if err := e.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	e.rebind(g)
	if got := inboundOf(e.Service, "openai.chat"); got != convert.ProviderCore {
		t.Fatalf("openai.chat inbound while the chosen plugin is upgraded: %s", got)
	}
}

// Two nodes that load the same plugins in different orders, and learn of
// the choices at different moments, end with the same providers in effect:
// who provides follows the database, never the order of loading.
func TestLoadOrderIndependent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat", "acme.chat")
	e.plugin(t, "more", "1.0.0", "enabled", "openai.chat", "acme.chat", "gemini.generate")
	acme, alt, more := provider("acme", "1.0", "acme.chat"), provider("alt", "1.0", "openai.chat", "acme.chat"),
		provider("more", "1.0", "openai.chat", "acme.chat", "gemini.generate")
	other := New(Deps{DB: e.db, Registry: fakeRegistry{}, Node: "node-b", Recorder: e.notices})

	// Node a loads acme, then alt, then more, and reads the choices last;
	// node b reads them first and loads more, then alt, then acme.
	choose := func() {
		t.Helper()
		for protocol, plugin := range map[string]string{"openai.chat": "more", "acme.chat": "alt"} {
			if _, err := e.Choose(ctx, ChooseInput{Protocol: protocol, Provider: plugin, ConfirmBuiltin: true, Actor: admin}); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.rebind(convGen{providers: []core.ConverterBinding{acme}})
	e.rebind(convGen{providers: []core.ConverterBinding{acme, alt}})
	e.rebind(convGen{providers: []core.ConverterBinding{acme, alt, more}})
	choose()
	e.rebind(convGen{providers: []core.ConverterBinding{acme, alt, more}})

	if err := other.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	other.rebind(convGen{providers: []core.ConverterBinding{more}})
	// Half loaded, node b already converts everything the core can: the
	// owner stands in for what is not there yet.
	if got := inboundOf(other, "openai.chat"); got != "more" {
		t.Fatalf("node b, half loaded, openai.chat: %s", got)
	}
	other.rebind(convGen{providers: []core.ConverterBinding{more, alt}})
	other.rebind(convGen{providers: []core.ConverterBinding{more, alt, acme}})

	want := map[string]string{"openai.chat": "more", "acme.chat": "alt", "gemini.generate": convert.ProviderCore, "anthropic.messages": convert.ProviderCore}
	for protocol, provider := range want {
		if a, b := inboundOf(e.Service, protocol), inboundOf(other, protocol); a != provider || b != provider {
			t.Errorf("%s: node a has %q, node b has %q, want %q", protocol, a, b, provider)
		}
	}
	if a, b := e.Registry().Pairs(), other.Registry().Pairs(); !reflect.DeepEqual(a, b) {
		t.Errorf("the nodes convert different pairs:\n%+v\n%+v", a, b)
	}
}

// A node that does not serve the converter of an enabled plugin an
// administrator chose tells the administrators, once the plugin had the
// time to load, and once a day for a protocol.
func TestNoteAbsent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat")
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: "alt", ConfirmBuiltin: true}); err != nil {
		t.Fatal(err)
	}
	g := convGen{providers: []core.ConverterBinding{provider("alt", "1.0", "openai.chat")}}
	now := time.Now()

	e.rebind(g)
	if n := e.checkAbsent(ctx, now.Add(time.Hour)); n != 0 || len(e.notices.recorded) != 0 {
		t.Fatalf("the converter is served: %d absent, %d told", n, len(e.notices.recorded))
	}
	// The process died: the owner stands in at once, the administrators
	// are told when it stays away.
	e.rebind(convGen{})
	if got := inboundOf(e.Service, "openai.chat"); got != convert.ProviderCore {
		t.Fatalf("openai.chat inbound: %s", got)
	}
	if n := e.checkAbsent(ctx, now.Add(absentGrace/2)); n != 0 || len(e.notices.recorded) != 0 {
		t.Fatalf("told within the grace: %d absent, %d told", n, len(e.notices.recorded))
	}
	late := now.Add(absentGrace + time.Minute)
	if n := e.checkAbsent(ctx, late); n != 1 || len(e.notices.recorded) != 1 {
		t.Fatalf("after the grace: %d absent, %d told", n, len(e.notices.recorded))
	}
	n := e.notices.recorded[0]
	if n.Kind != core.NotificationKindConverterUnhealthy || n.DedupeKey != "converter_unhealthy:absent:node-a:openai.chat:chosen_not_loaded" || n.DedupeSeconds != unhealthyEvery ||
		!strings.Contains(n.Body, "node-a") || !strings.Contains(n.Body, "alt") {
		t.Fatalf("notification: %+v", n)
	}
	// Bound again without it (another plugin changed): still absent since
	// the first time, and not told twice within a day.
	e.rebind(convGen{})
	if n := e.checkAbsent(ctx, late.Add(time.Hour)); n != 1 || len(e.notices.recorded) != 1 {
		t.Fatalf("told twice: %d absent, %d told", n, len(e.notices.recorded))
	}
	if n := e.checkAbsent(ctx, late.Add(25*time.Hour)); n != 1 || len(e.notices.recorded) != 2 {
		t.Fatalf("the next day: %d absent, %d told", n, len(e.notices.recorded))
	}
	// It is back: nothing is absent; a plugin that is not enabled is not
	// reported missing either.
	e.rebind(g)
	if n := e.checkAbsent(ctx, late.Add(72*time.Hour)); n != 0 {
		t.Fatalf("back: %d absent", n)
	}
	e.exec(t, `UPDATE plugins SET status = 'disabled' WHERE key = 'alt'`)
	if err := e.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	e.rebind(convGen{})
	if n := e.checkAbsent(ctx, late.Add(96*time.Hour)); n != 0 || len(e.notices.recorded) != 2 {
		t.Fatalf("a disabled plugin is reported missing: %d absent", n)
	}
}

// The owner also stands in when the chosen plugin runs here but cannot
// provide: it gave the side twice, or speaks another IR. The
// administrators are told which.
func TestNoteAbsentWhy(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat")
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: "alt", ConfirmBuiltin: true}); err != nil {
		t.Fatal(err)
	}
	twice := provider("alt", "1.0", "openai.chat")
	twice.Converters = append(twice.Converters, twice.Converters...)
	late := time.Now().Add(absentGrace + time.Minute)
	for i, tc := range []struct {
		g    convGen
		why  string
		text string
	}{
		{convGen{providers: []core.ConverterBinding{twice}}, convert.FallbackDuplicate, "twice"},
		{convGen{providers: []core.ConverterBinding{provider("alt", "2.0", "openai.chat")}}, convert.FallbackRejected, ReasonIRVersion},
		{convGen{}, convert.FallbackNotLoaded, "not loaded"},
	} {
		e.rebind(tc.g)
		if got := inboundOf(e.Service, "openai.chat"); got != convert.ProviderCore {
			t.Fatalf("%s: openai.chat inbound is %q, want the owner's", tc.why, got)
		}
		// Another reason is another absence: told again, a day apart or not.
		if n := e.checkAbsent(ctx, late.Add(time.Duration(i)*time.Hour)); n != 1 || len(e.notices.recorded) != i+1 {
			t.Fatalf("%s: %d absent, %d told", tc.why, n, len(e.notices.recorded))
		}
		if body := e.notices.recorded[i].Body; !strings.Contains(body, tc.text) || !strings.Contains(body, tc.why) {
			t.Fatalf("%s: the notification does not say why: %s", tc.why, body)
		}
		// The notifier folds notifications of one key within the day: the
		// reason must be in the key, or the second reason is never told.
		if key := e.notices.recorded[i].DedupeKey; key != "converter_unhealthy:absent:node-a:openai.chat:"+tc.why {
			t.Fatalf("%s: dedupe key %q", tc.why, key)
		}
	}
}

// A message of this package says the choices were written: the nodes read
// them, and do not each reconcile again.
func TestOwnMessage(t *testing.T) {
	for msg, want := range map[string]bool{`{"type":"converters"}`: true, `{"type":"rollout","plugin_key":"alt"}`: false, `not json`: false} {
		if got := ownMessage([]byte(msg)); got != want {
			t.Errorf("ownMessage(%s) = %v", msg, got)
		}
	}
}

// A plugin whose SDK speaks another major version of the IR has no
// converter in effect, and the protocols page says why.
func TestIRVersionMismatch(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	if err := e.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	e.rebind(convGen{providers: []core.ConverterBinding{provider("acme", "2.0", "acme.chat")}})
	if _, _, ok := e.Registry().Inbound("acme.chat"); ok {
		t.Fatal("a converter of another IR major version is in effect")
	}
	sides, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := find(t, sides, "acme.chat", convert.SideInbound); st.Active != "" || candidates(st) != "acme:inactive:"+ReasonIRVersion {
		t.Fatalf("acme.chat: %+v", st)
	}
	// It reported none at all: the same.
	e.rebind(convGen{providers: []core.ConverterBinding{provider("acme", "", "acme.chat")}})
	if e.refused("acme") != ReasonIRVersion {
		t.Fatal("a plugin reporting no IR version is called")
	}
	// A newer minor version speaks the core's.
	e.rebind(convGen{providers: []core.ConverterBinding{provider("acme", "1.7", "acme.chat")}})
	if _, _, ok := e.Registry().Inbound("acme.chat"); !ok || e.refused("acme") != "" {
		t.Fatal("a newer minor version is refused")
	}
}

// The calls of a plugin's converter count on the node that makes them:
// the protocols page shows them, and a converter that keeps failing is
// told to the administrators.
func TestConverterHealth(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
	if err := e.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	e.rebind(convGen{providers: []core.ConverterBinding{provider("acme", "1.0", "acme.chat")}})
	in, p, ok := e.Registry().Inbound("acme.chat")
	if !ok {
		t.Fatal("no inbound side")
	}
	p.Version = "1.0.0"
	for range UnhealthyFailures - 1 {
		_, _, _ = in.Parse(ctx, convert.ParseInput{Body: []byte("x")})
	}
	if got := e.ConverterHealth(p); got.Failures != UnhealthyFailures-1 || got.Calls != UnhealthyFailures-1 {
		t.Fatalf("health: %+v", got)
	}
	e.checkHealth(ctx)
	if len(e.notices.recorded) != 0 {
		t.Fatal("told before the converter is unhealthy")
	}
	_, _, _ = in.Parse(ctx, convert.ParseInput{Body: []byte("x")})
	e.checkHealth(ctx)
	if len(e.notices.recorded) != 1 || e.notices.recorded[0].Kind != core.NotificationKindConverterUnhealthy {
		t.Fatalf("notices: %+v", e.notices.recorded)
	}
	if e.ConverterHealth(convert.Provider{Protocol: "acme.chat", Side: convert.SideOutbound, Plugin: "acme"}).Calls != 0 {
		t.Fatal("the sides are counted apart")
	}
}

func (e *env) s() *Service { return e.Service }
