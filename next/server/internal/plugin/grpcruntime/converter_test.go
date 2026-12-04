package grpcruntime_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/converters"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry/registrytest"
)

// converterPlugin is built once for the package's tests.
var converterPlugin = sync.OnceValues(func() ([]byte, error) { return buildFixture("./testdata/converterplugin") })

// A plugin's converter across the process boundary (design #25 §C.3): the
// runtime reports what the plugin's handshake said, the generation lists
// its converters, and the registry in effect converts with them, the
// client's protocol on one side and a built-in protocol on the other.
func TestConverterAcrossProcess(t *testing.T) {
	bin, err := converterPlugin()
	if err != nil {
		t.Fatalf("build converter plugin: %v", err)
	}
	var protocol string
	e := setupPackage(t, registrytest.DefaultGrants(), bin, func(m *manifest.Manifest) {
		protocol = "p_" + m.Key + ".test"
		m.AccountTypes, m.Hooks, m.Routes = nil, nil, nil
		m.Capabilities = []manifest.Capability{{ID: manifest.CapPlatformConverter}}
		m.Converters = []manifest.Converter{{Protocol: protocol, Inbound: true, Outbound: true, Grade: manifest.ConverterGradeGood}}
	})
	inst := e.load(t, e.runtime(t, nil))
	if inst.SDKVersion() != pluginsdk.SDKVersion || inst.IRVersion() != irwire.Version {
		t.Fatalf("handshake: sdk %q, ir %q", inst.SDKVersion(), inst.IRVersion())
	}

	reg := registry.New()
	// Who owns the plugin's protocol is what the database says of its
	// manifest, read before the node binds.
	if _, err := e.db.SQL.ExecContext(context.Background(), `UPDATE plugins SET active_version = '1.0.0' WHERE key = $1`, e.key); err != nil {
		t.Fatal(err)
	}
	svc := converters.New(converters.Deps{DB: e.db, Registry: reg})
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	g := reg.Publish([]registry.Extension{inst})
	if info, _ := g.Plugin(e.key); info.SDKVersion != pluginsdk.SDKVersion {
		t.Fatalf("the generation does not know the plugin's SDK version: %+v", info)
	}
	if ps := g.(core.ConverterGeneration).ConverterProviders(); len(ps) != 1 || ps[0].Plugin.Key != e.key || ps[0].IRVersion != irwire.Version {
		t.Fatalf("converter providers: %+v", ps)
	}
	c, ok := svc.Conversion(protocol, "anthropic.messages")
	if !ok || c.Inbound.Provider != e.key || c.Outbound.Provider != convert.ProviderCore || c.Grade != "fair" {
		t.Fatalf("conversion: %+v %v", c, ok)
	}
	ctx := context.Background()

	// A client of the plugin's protocol served by an Anthropic account:
	// the plugin parses and writes.
	conv, _ := svc.Registry().Resolve(protocol, "anthropic.messages")
	bound, body, err := conv.Prepare([]byte(`{"model":"m1","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		convert.Options{Ctx: ctx, Model: "m1", UpstreamModel: "claude-x", Stream: true})
	if err != nil || gjson.GetBytes(body, "messages.0.content").String() != "hi" && gjson.GetBytes(body, "messages.0.content.0.text").String() != "hi" {
		t.Fatalf("request to anthropic: %s %v", body, err)
	}
	out := reply(t, bound,
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-x\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":0}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	if !strings.Contains(out, `"content":"Hello"`) || !strings.Contains(out, `"finish_reason":"stop"`) || !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Fatalf("reply to the plugin's client: %s", out)
	}

	// An Anthropic client served by an account of the plugin's protocol:
	// the plugin builds and reads.
	conv, _ = svc.Registry().Resolve("anthropic.messages", protocol)
	bound, body, err = conv.Prepare([]byte(`{"model":"m1","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		convert.Options{Ctx: ctx, Model: "m1", UpstreamModel: "up-1", Stream: true})
	if err != nil || gjson.GetBytes(body, "messages.0.content").String() != "hi" || !gjson.GetBytes(body, "stream").Bool() {
		t.Fatalf("request the plugin built: %s %v", body, err)
	}
	out = reply(t, bound,
		"data: {\"id\":\"c1\",\"model\":\"up-1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"}}]}\n\n",
		"data: {\"id\":\"c1\",\"model\":\"up-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"}}]}\n\n",
		"data: {\"id\":\"c1\",\"model\":\"up-1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	if !strings.Contains(out, `"text":"Hel"`) || !strings.Contains(out, `"text":"lo"`) || !strings.Contains(out, "event: message_stop") {
		t.Fatalf("reply the plugin read: %s", out)
	}
	_, p, _ := svc.Registry().Outbound(protocol)
	if h := svc.ConverterHealth(p); h.Calls != 2 || h.Failures != 0 {
		t.Fatalf("health of the outbound side: %+v", h)
	}

	// The plugin is stopped: a conversion fails, but the converter never
	// had the call (an upgrade or a restart does the same), so nothing is
	// counted against it.
	inst.Stop()
	_, _, err = conv.Prepare([]byte(`{"model":"m1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`), convert.Options{Ctx: ctx, Model: "m1"})
	var broken *convert.ConverterError
	if !errors.As(err, &broken) || broken.Plugin != e.key {
		t.Fatalf("a stopped plugin: %v", err)
	}
	if !errors.Is(err, core.ErrPluginNotServing) {
		t.Fatalf("a stopped plugin is not serving: %v", err)
	}
	if h := svc.ConverterHealth(p); h.Failures != 0 {
		t.Fatalf("health after a call the plugin never had: %+v", h)
	}
}

// reply drives the two sides of a stream reply over the upstream's chunks
// and returns what the client is written.
func reply(t *testing.T, bound convert.Converter, chunks ...string) string {
	t.Helper()
	r, w, err := bound.(convert.Replier).Reply(t.Context(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	write := func(ds []convert.Delta, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		b, err := w.Write(ds)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b...)
	}
	for _, c := range chunks {
		write(r.Feed([]byte(c)))
	}
	write(r.Close())
	end, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(append(out, end...))
}
