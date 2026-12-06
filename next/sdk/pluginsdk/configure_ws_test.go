package pluginsdk

import (
	"context"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// wsSwitchPlugin switches its transport's websocket bit from its settings,
// as a plugin does through clibridge.Bridge.SetWebSocket.
type wsSwitchPlugin struct {
	ut *pluginv1.UpstreamTransport
}

func (p *wsSwitchPlugin) Configure(_ context.Context, cfg Config) error {
	var st struct {
		WS bool `json:"ws"`
	}
	if err := cfg.Decode(&st); err != nil {
		return err
	}
	if p.ut != nil {
		p.ut = &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:1", Token: "t", Websocket: st.WS}
	}
	return nil
}

func (p *wsSwitchPlugin) UpstreamTransport() *pluginv1.UpstreamTransport { return p.ut }

type plainConfigurer struct{}

func (plainConfigurer) Configure(context.Context, Config) error { return nil }

func TestConfigureReportsUpstreamWebSocket(t *testing.T) {
	ctx := context.Background()
	p := &wsSwitchPlugin{ut: &pluginv1.UpstreamTransport{}}
	rt := &runtime{p: p}
	for _, tc := range []struct {
		cfg  string
		want bool
	}{{`{"ws":true}`, true}, {`{"ws":false}`, false}, {`{"ws":true}`, true}} {
		resp, err := rt.Configure(ctx, &pluginv1.ConfigureRequest{ConfigJson: tc.cfg})
		if err != nil || resp.UpstreamWebsocket == nil || *resp.UpstreamWebsocket != tc.want {
			t.Fatalf("%s: %v, %v", tc.cfg, resp, err)
		}
	}
	// Without a transport, or a transport provider, nothing is reported:
	// InitHost's value stands.
	for _, p := range []any{&wsSwitchPlugin{}, plainConfigurer{}} {
		resp, err := (&runtime{p: p}).Configure(ctx, &pluginv1.ConfigureRequest{ConfigJson: `{"ws":true}`})
		if err != nil || resp.UpstreamWebsocket != nil {
			t.Fatalf("%T: %v, %v", p, resp, err)
		}
	}
}
