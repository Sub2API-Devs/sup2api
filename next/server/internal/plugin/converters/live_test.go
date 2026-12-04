package converters

import (
	"context"
	"errors"
	"testing"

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

// The converters in effect on a node follow its plugins and the choices:
// the registry the gateway and the account module ask for is bound again
// when either changes.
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
	g := convGen{providers: []core.ConverterBinding{provider("acme", "1.0", "acme.chat"), provider("alt", "1.3", "openai.chat", "acme.chat")}}
	e.rebind(g)
	c, ok := e.Conversion("acme.chat", "openai.chat")
	if !ok || c.Inbound != (core.ConverterProvider{Provider: "acme", Version: "1.0.0"}) || c.Outbound.Provider != convert.ProviderCore {
		t.Fatalf("acme.chat -> openai.chat: %+v %v", c, ok)
	}
	if _, p, _ := e.Registry().Inbound("openai.chat"); p.Plugin != convert.ProviderCore {
		t.Fatalf("openai.chat inbound: %+v", p)
	}

	// An administrator hands openai.chat to alt: this node follows once it
	// reads the choice.
	e.plugin(t, "alt", "1.0.0", "enabled", "openai.chat", "acme.chat")
	if _, err := e.Choose(ctx, ChooseInput{Protocol: "openai.chat", Provider: "alt", ConfirmBuiltin: true}); err != nil {
		t.Fatal(err)
	}
	e.s().choices.Store(&[]convert.Choice{{Protocol: "openai.chat", Side: convert.SideInbound, Provider: "alt"}})
	e.rebind(g)
	if _, p, _ := e.Registry().Inbound("openai.chat"); p.Plugin != "alt" {
		t.Fatalf("openai.chat inbound after the choice: %+v", p)
	}
	if _, p, _ := e.Registry().Outbound("openai.chat"); p.Plugin != convert.ProviderCore {
		t.Fatalf("the outbound side stays the owner's: %+v", p)
	}

	// The chosen plugin is gone from the node: nobody parses openai.chat
	// here until it is back or the choice is taken back.
	e.rebind(convGen{providers: g.providers[:1]})
	if _, _, ok := e.Registry().Inbound("openai.chat"); ok {
		t.Fatal("the owner stood in for the chosen provider")
	}
}

// A plugin whose SDK speaks another major version of the IR has no
// converter in effect, and the protocols page says why.
func TestIRVersionMismatch(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.plugin(t, "acme", "1.0.0", "enabled", "acme.chat")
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
