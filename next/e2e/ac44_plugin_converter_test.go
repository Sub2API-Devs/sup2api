package e2e

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// AC 44: a plugin that is nothing but a converter (design #25 §C.3). The
// test plugin talk declares the platform talk with one endpoint, POST
// /talk/v1/say, and both sides of the conversion between its protocol,
// talk.say, and the IR. Installed and enabled, its converter is in effect
// (the plugin owns the protocol); an OpenAI account that opens talk.say as
// an extra protocol then serves the clients of that endpoint: the plugin
// parses their requests and writes their replies, the core's chat side
// talks to the upstream. Requests are billed from the upstream's usage,
// and a request the plugin rejects is the client's (400).
func TestAC44_PluginConverter(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()

	signer := NewSigningKey(t, e.PublisherID(), "e2e-talk-"+e.RunID)
	pubID := e.RegisterPublisher(admin, signer, "verified")
	defer admin.API(t, http.MethodPost, fmt.Sprintf("/publishers/%d/revoke", pubID), nil)
	platforms := slices.Compact(slices.Sorted(maps.Values(e.NodePlatforms(admin))))
	rev := e.InstallVersion(admin, e.TestPluginPackage(TestPluginTalk, signer, platforms...), nil)
	plugin := manifest.PluginID(signer.Publisher, TestPluginTalk)
	e.WaitPlugin(admin, plugin, "enabled", "1.0.0")

	// 1. The review told what the package brings, and the protocols page
	// shows the plugin's converter in effect on both sides.
	if c := rev.Get(`converters.#(protocol=="talk.say")`); !c.Exists() {
		t.Fatalf("the review lists no converter of talk.say: %s", rev.Raw)
	}
	Eventually(t, 30*time.Second, time.Second, "the converter of talk.say is in effect", func() bool {
		p := admin.OK(t, http.MethodGet, "/protocols", nil).Get(`protocols.#(protocol=="talk.say")`)
		return p.Get("inbound.active.provider").String() == plugin && p.Get("outbound.active.provider").String() == plugin
	})
	if d, _ := e.Plugin(admin, plugin); d.Get("sdk_version").String() == "" {
		t.Fatalf("the plugin's SDK version is not reported: %s", d.Raw)
	}

	// 2. An OpenAI account opening talk.say serves the plugin's endpoint.
	key := fmt.Sprintf("sk-talk-mock-%s-%d", e.RunID, nextSeq())
	tn := e.singleAccount(admin, "talk", AccountSpec{PluginKey: OpenAIPlugin, Type: APIKeyType, APIKey: key,
		ExtraProtocols: []string{"talk.say"}}, key, "gpt", "talk")
	say := func(prompt string, stream bool) *GatewayResult {
		return e.Gateway(t, e.BaseURL, "/talk/v1/say", "", map[string]any{
			"model": tn.Model, "stream": stream, "turns": []any{map[string]any{"who": "user", "say": prompt}},
		}, map[string]string{"Authorization": "Bearer " + tn.APIKey})
	}

	mark := m.Mark(t)
	g := say("talk non-stream", false)
	if g.Status != 200 || g.JSON().Get("say").String() == "" || g.JSON().Get("end").String() != "stop" || g.JSON().Get("used.out").Int() == 0 {
		t.Fatalf("non-stream reply: %d %s", g.Status, g.Body)
	}
	calls := m.Since(t, mark)
	if len(calls) != 1 || calls[0].Path != "/v1/chat/completions" || calls[0].Key() != key || !strings.Contains(calls[0].Body, "talk non-stream") {
		t.Fatalf("the upstream was not called once with the chat request: %+v", calls)
	}
	e.expectBilled(admin, tn.User.UserID, g.RequestID, tn.Accounts[0].ID, usageOpenAI, false)

	g = say("talk stream", true)
	var text strings.Builder
	end := ""
	for _, ev := range g.Events {
		text.WriteString(ev.Data.Get("say").String())
		if v := ev.Data.Get("end").String(); v != "" {
			end = v
		}
	}
	if g.Status != 200 || text.Len() == 0 || end != "stop" {
		t.Fatalf("stream reply: %d %s (%d events)", g.Status, g.Body, len(g.Events))
	}
	e.expectBilled(admin, tn.User.UserID, g.RequestID, tn.Accounts[0].ID, usageOpenAI, true)

	// 3. A request the plugin's parser rejects never reaches an upstream.
	mark = m.Mark(t)
	bad := e.Gateway(t, e.BaseURL, "/talk/v1/say", "", map[string]any{"model": tn.Model, "turns": []any{map[string]any{"who": "nobody", "say": "x"}}},
		map[string]string{"Authorization": "Bearer " + tn.APIKey})
	if bad.Status != 400 || len(m.Since(t, mark)) != 0 {
		t.Fatalf("a rejected request: %d %s", bad.Status, bad.Body)
	}

	// 4. The converter was called and did not fail.
	p := admin.OK(t, http.MethodGet, "/protocols", nil).Get(`protocols.#(protocol=="talk.say")`)
	if p.Get("health.failures_1h").Int() != 0 || p.Get(`warnings.#(code=="converter_unhealthy")`).Exists() {
		t.Fatalf("health of the converter: %s", p.Raw)
	}
}
