package gateway

import (
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// offWSPlatform is a plugin's platform client building upstream WebSocket
// requests (platform.websocket.v1) that cannot dial one now: its switch
// off, its plugin or transport bridge restarting (core.UpstreamWebSocketer).
type offWSPlatform struct{ *fakePlatform }

func (offWSPlatform) UpstreamWebSocket() bool { return false }

const upWSOff = "wsoff"

// addWSOffType adds a "wsplug" plugin declaring platform.websocket.v1 with a
// type declaring every openai endpoint whose client cannot dial a
// WebSocket now, answering HTTP as the Responses upstream of b.
func (b *bridgeEnv) addWSOffType() {
	m := &manifest.Manifest{Key: "wsplug", Version: "0.1.0", ExternalServices: []string{testUpstreamHost},
		Capabilities: []manifest.Capability{{ID: manifest.CapPlatformAdapter}, {ID: manifest.CapPlatformWebSocket}}}
	info := core.PluginInfo{Key: "wsplug", Version: "0.1.0", Manifest: m}
	at := manifest.AccountType{ID: upWSOff, Platforms: []manifest.AccountPlatform{{Platform: manifest.PlatformOpenAI, Answer: manifest.AnswerPassthrough}}}
	m.AccountTypes = append(m.AccountTypes, at)
	base := b.bup.srv.URL + "/" + upNoWS // a Responses stream
	b.gen.accountTypes = append(b.gen.accountTypes, core.AccountTypeBinding{Plugin: info, Type: at,
		Client: offWSPlatform{&fakePlatform{route: func(*pluginv1.ExecuteRequest) string { return base }}}})
	b.gen.plugins = append(b.gen.plugins, info)
}

// A type declaring the WebSocket protocol whose plugin cannot dial it now
// serves the accounts opening the protocol in their protocols (or all their
// type declares) through the HTTP bridge, without an extra protocol; an
// account closing it is not served (CONTRACTS §157.5).
func TestWebSocketDeclaredFallsBackToTheHTTPBridge(t *testing.T) {
	for name, tc := range map[string]struct {
		protocols []string
		served    bool
	}{
		"protocols listing it":   {protocols: []string{"openai.responses", convert.ProtocolResponsesWS}, served: true},
		"every declared opened":  {served: true},
		"protocols closing it":   {protocols: []string{"openai.responses"}},
		"no protocol but the ws": {protocols: []string{convert.ProtocolResponsesWS}, served: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBridgeEnv(t)
			b.addWSOffType()
			b.accounts.addTyped(testGroup, 31, 50, "key-31", "wsplug", upWSOff)
			b.accounts.bind(31, tc.protocols)
			c := b.dial()
			c.send(turn("hello", ""))
			if !tc.served {
				if ev := c.until("error"); ev[len(ev)-1].Get("status").Int() == 0 {
					t.Fatalf("closed protocol: %v", ev)
				}
				b.record()
				if n := len(b.bup.requests(upNoWS)); n != 0 {
					t.Fatalf("%d upstream requests for a closed protocol", n)
				}
				return
			}
			if text, _ := c.completedTurn(); text != "hi from "+upNoWS {
				t.Fatalf("text %q", text)
			}
			if r := b.record(); !r.Success || r.UpstreamProtocol != "openai.responses" || r.AccountType != upWSOff {
				t.Fatalf("record: %+v", r)
			}
		})
	}
}
