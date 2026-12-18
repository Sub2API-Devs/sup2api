package codex

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// agentCase is one combination of the plugin settings and the account's own
// client headers, and the headers it sends.
type agentCase struct {
	name     string
	settings map[string]string
	account  string // extra credential fields, JSON members
	want     agent
}

// Saved User-Agents name Linux (savedAgentError).
const (
	uaPlugin = "ua-plugin/1 (Linux 6.12.0; x86_64) xterm"
	uaAcct   = "ua-acct/1 (Ubuntu 24.4.0; aarch64) kitty"
)

var agentCases = []agentCase{
	{"built-in", nil, ``, agent{UserAgent, Originator}},
	{"empty settings", map[string]string{"user_agent": " ", "originator": ""}, `,"user_agent":"","originator":" "`, agent{UserAgent, Originator}},
	{"settings", map[string]string{"user_agent": uaPlugin, "originator": "or-plugin"}, ``, agent{uaPlugin, "or-plugin"}},
	{"account over settings", map[string]string{"user_agent": uaPlugin, "originator": "or-plugin"}, `,"user_agent":"` + uaAcct + `","originator":"or-acct"`, agent{uaAcct, "or-acct"}},
	{"each header on its own", map[string]string{"user_agent": uaPlugin}, `,"originator":"or-acct"`, agent{uaPlugin, "or-acct"}},
	{"account only", nil, `,"user_agent":" ` + uaAcct + ` "`, agent{uaAcct, Originator}},
	// Stored values equal to the former default (codex_cli_rs) follow the
	// current one (CONTRACTS §36.4) ...
	{"former default stored", map[string]string{"user_agent": legacyUAForTest(), "originator": LegacyOriginator},
		`,"user_agent":"` + legacyUAForTest() + `","originator":"codex_cli_rs"`, agent{UserAgent, Originator}},
	// ... but an operator's codex_cli_rs preset keeps both headers.
	{"codex_cli_rs preset", nil, `,"user_agent":"codex_cli_rs/0.178.0 (Ubuntu 24.4.0; x86_64) xterm-256color","originator":"codex_cli_rs"`,
		agent{"codex_cli_rs/0.178.0 (Ubuntu 24.4.0; x86_64) xterm-256color", LegacyOriginator}},
	// A saved official User-Agent of an older version (a frozen account's
	// after an upgrade) is sent with OfficialVersion, in both places.
	{"older official version", map[string]string{"user_agent": "codex_cli_rs/0.174.0 (Fedora 41.0.0; x86_64) gnome-terminal"},
		`,"user_agent":"codex-tui/0.174.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.174.0)"`,
		agent{"codex-tui/" + OfficialVersion + " (Debian 13.0.0; x86_64) xterm-256color (codex-tui; " + OfficialVersion + ")", Originator}},
	{"older official version in the settings", map[string]string{"user_agent": "codex_cli_rs/0.174.0 (Fedora 41.0.0; x86_64) gnome-terminal"}, ``,
		agent{"codex_cli_rs/" + OfficialVersion + " (Fedora 41.0.0; x86_64) gnome-terminal", Originator}},
}

// legacyUAForTest is this host's former default User-Agent at 0.173.0.
func legacyUAForTest() string {
	for ua := range legacyDefaultUserAgents {
		if strings.Contains(ua, "/0.173.0 ") {
			return ua
		}
	}
	panic("no legacy default")
}

// The built-in identity is the official TUI's (golden-0.174.0/codex-tui).
func TestDefaultAgentIsTheTUI(t *testing.T) {
	if Originator != "codex-tui" {
		t.Fatalf("Originator = %q", Originator)
	}
	if !strings.HasPrefix(UserAgent, "codex-tui/0.178.0 (") || !strings.HasSuffix(UserAgent, " (codex-tui; 0.178.0)") {
		t.Fatalf("UserAgent = %q", UserAgent)
	}
	if got := formatCodexUserAgent("codex-tui", "Debian 13.0.0", "x86_64", "xterm-256color"); got !=
		"codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)" {
		t.Fatalf("formatCodexUserAgent = %q", got)
	}
	for in, want := range map[string]string{
		"codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)": "codex_cli_rs/0.178.0 (Debian 13.0.0; x86_64) xterm-256color",
		"codex_cli_rs/0.178.0 (Mac OS 15.5; arm64) Apple_Terminal/455":                  "codex_cli_rs/0.178.0 (Mac OS 15.5; arm64) Apple_Terminal/455",
		"sup2api-codex/0.2.0": "sup2api-codex/0.2.0",
	} {
		if got := appServerUserAgent(in); got != want {
			t.Errorf("appServerUserAgent(%q) = %q, want %q", in, got, want)
		}
	}
	if isLegacyDefaultUserAgent(UserAgent) || !isLegacyDefaultUserAgent(legacyUAForTest()) {
		t.Fatal("legacy default detection")
	}
}

// configure applies the case's plugin settings.
func (c agentCase) configure(t *testing.T, h *pluginsdktest.Harness) {
	t.Helper()
	if errs := h.Configure(c.settings, nil); len(errs) > 0 {
		t.Fatalf("%s: configure: %v", c.name, errs)
	}
}

// creds are the account's credentials with the case's client headers.
func (c agentCase) creds() string {
	return `{"access_token":"at-device","refresh_token":"rt-device","chatgpt_account_id":"acct-1"` + c.account + `}`
}

func checkAgent(t *testing.T, what string, c agentCase, ua, originator string) {
	t.Helper()
	if ua != c.want.UserAgent || originator != c.want.Originator {
		t.Errorf("%s %s: user-agent %q originator %q, want %+v", c.name, what, ua, originator, c.want)
	}
}

// The upstream, the account test and the token refresh send the resolved
// client headers.
func TestAgentAccountRequests(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	ctx := context.Background()
	for _, c := range agentCases {
		c.configure(t, h)
		in := execRequest(TypeDevice, ProtocolResponses, `{"model":"gpt-5.4"}`)
		in.Account = account(TypeOAuth, c.creds())
		hd := relayed(t, h, in).GetHeaders()
		checkAgent(t, ProtocolResponses, c, hd["user-agent"], hd["originator"])
		tr, err := h.Platform.BuildTestRequest(ctx, &pluginv1.BuildTestRequestRequest{Account: account(TypeDevice, c.creds())})
		if err != nil {
			t.Fatal(err)
		}
		checkAgent(t, "test", c, tr.GetHeaders()["user-agent"], tr.GetHeaders()["originator"])
		rr, err := h.Platform.BuildRefreshRequest(ctx, &pluginv1.BuildRefreshRequestRequest{Account: account(TypeDevice, c.creds())})
		if err != nil {
			t.Fatal(err)
		}
		checkAgent(t, "refresh", c, rr.GetHeaders()["User-Agent"], rr.GetHeaders()["Originator"])
	}
}

// The usage reset requests send the account's resolved User-Agent and, as
// the official TUI's /wham/* requests, no originator.
func TestAgentResetRequests(t *testing.T) {
	e := newResetEnv(t)
	e.backend = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"available_count":0,"credits":[]}`)
	}
	for _, c := range agentCases {
		c.configure(t, e.h)
		e.host.accounts[resetDeviceID] = resetAccountRow(resetDeviceID, TypeDevice, `{"access_token":"`+resetToken+`"`+c.account+`}`)
		before := len(e.client.requests())
		if r := e.h.Do("POST", "/reset-credits/list", nil, map[string]int64{"account_id": resetDeviceID}); r.GetStatus() != 200 {
			t.Fatalf("%s: list = %d %s", c.name, r.GetStatus(), r.GetBody())
		}
		sent := e.client.requests()
		if len(sent) != before+1 {
			t.Fatalf("%s: %d requests", c.name, len(sent)-before)
		}
		hd := sent[len(sent)-1].headers
		if hd["user-agent"] != c.want.UserAgent || hd["originator"] != "" {
			t.Errorf("%s reset: user-agent %q originator %q, want %q and none", c.name, hd["user-agent"], hd["originator"], c.want.UserAgent)
		}
	}
}

// An authorization runs before the account is saved: every route call
// carries the form's own client headers, and its requests (the device code,
// each poll, both token exchanges) send them resolved as an account's.
func TestAgentAuthorization(t *testing.T) {
	iss := newFakeIssuer(t)
	h := startPlugin(t, newTestPlugin(testEndpoints(iss.srv.URL)))
	iss.on(pathUserCode, reply(200, `{"device_auth_id":"dev-1","user_code":"ABCD","interval":"5"}`))
	iss.on(pathDeviceToken, reply(200, `{"authorization_code":"code-1","code_verifier":"ver-1"}`))
	iss.on(pathOAuthToken, reply(200, `{"access_token":"at-1","refresh_token":"rt-1","expires_in":60}`))
	// call is a route call's body: the ticket, the form's client headers and members.
	call := func(c agentCase, members string) string {
		return `{"proxy_ticket":"` + testTicket + `"` + c.account + members + `}`
	}
	sent := func(c agentCase, what, path string) {
		t.Helper()
		got := iss.headers[path]
		checkAgent(t, what, c, got.Get("User-Agent"), got.Get("Originator"))
	}
	for _, c := range agentCases {
		c.configure(t, h)
		var device DeviceStartResponse
		mustData(t, h.Do("POST", "/auth/device/start", nil, call(c, ``)).GetBody(), &device)
		sent(c, "device code", pathUserCode)
		var poll DevicePollResponse
		mustData(t, h.Do("POST", "/auth/device/poll", nil, call(c, `,"session_id":"`+device.SessionID+`"`)).GetBody(), &poll)
		if poll.Status != pollDone {
			t.Fatalf("%s: poll = %+v", c.name, poll)
		}
		sent(c, "poll", pathDeviceToken)
		sent(c, "device code exchange", pathOAuthToken)

		var codex CodexStartResponse
		mustData(t, h.Do("POST", "/auth/codex/start", nil, call(c, ``)).GetBody(), &codex)
		u, _ := url.Parse(codex.AuthorizeURL)
		cb := `,"session_id":"` + codex.SessionID + `","callback_url":"?code=code-2&state=` + u.Query().Get("state") + `"`
		if r := h.Do("POST", "/auth/codex/exchange", nil, call(c, cb)); r.GetStatus() != 200 {
			t.Fatalf("%s: exchange = %d %s", c.name, r.GetStatus(), r.GetBody())
		}
		sent(c, "Sign in with Codex exchange", pathOAuthToken)
	}
}

// The form's client headers are checked as the account's are: a value that
// is not a string or cannot be a header value refuses the call, nothing sent.
func TestAgentAuthorizationRefusesBadValues(t *testing.T) {
	iss := newFakeIssuer(t)
	h := startPlugin(t, newTestPlugin(testEndpoints(iss.srv.URL)))
	for _, bad := range []struct{ field, value string }{{"user_agent", `"ua\nx"`}, {"originator", `7`}} {
		for _, path := range []string{"/auth/device/start", "/auth/device/poll", "/auth/codex/start", "/auth/codex/exchange"} {
			r := h.Do("POST", path, nil, `{"proxy_ticket":"`+testTicket+`","session_id":"s","callback_url":"?code=c","`+bad.field+`":`+bad.value+`}`)
			if e := decodeError(t, r); r.GetStatus() != 400 || len(e.Error.Details.Fields) != 1 || e.Error.Details.Fields[0].Field != bad.field {
				t.Errorf("%s with %s %s = %d %s", path, bad.field, bad.value, r.GetStatus(), r.GetBody())
			}
		}
	}
	if n := iss.count(pathUserCode) + iss.count(pathDeviceToken) + iss.count(pathOAuthToken); n != 0 {
		t.Fatalf("%d refused calls reached OpenAI", n)
	}
}

// TestValidateSettings: every value the settings rules refuse (one
// counterexample per constraint) is refused, at its field, by
// ValidateSettings and Configure alike; the default set (both empty) and
// real values pass, stored trimmed when trimming changed one.
func TestValidateSettings(t *testing.T) {
	h := startPlugin(t, mustPlugin(DefaultEndpoints))
	refused := []struct{ settings, field, code string }{
		{`{"user_agent":"a\nb"}`, "user_agent", "pattern"},
		{`{"user_agent":"a\u0000"}`, "user_agent", "pattern"},
		{`{"originator":"x\u007f"}`, "originator", "pattern"},
		{`{"originator":"x\u001f"}`, "originator", "pattern"},
		{`{"user_agent":1}`, "user_agent", "type"},
		{`{"originator":null}`, "originator", "type"},
		{`{"user-agent":"x"}`, "user-agent", "unknown"},
		{`[1]`, "", "invalid_json"},
		{`{"session_pool_size":-1}`, "session_pool_size", "minimum"},
		{`{"session_pool_size":65}`, "session_pool_size", "maximum"},
		{`{"session_pool_size":1.5}`, "session_pool_size", "type"},
		{`{"session_pool_size":"4"}`, "session_pool_size", "type"},
		{`{"session_ttl_minutes":0}`, "session_ttl_minutes", "minimum"},
		{`{"session_ttl_minutes":4}`, "session_ttl_minutes", "minimum"},
		{`{"session_ttl_minutes":1441}`, "session_ttl_minutes", "maximum"},
		{`{"session_ttl_minutes":"240"}`, "session_ttl_minutes", "type"},
		{`{"turn_pool_size":-1}`, "turn_pool_size", "minimum"},
		{`{"turn_pool_size":65}`, "turn_pool_size", "maximum"},
		{`{"turn_pool_size":"5"}`, "turn_pool_size", "type"},
		{`{"turn_ttl_minutes":0}`, "turn_ttl_minutes", "minimum"},
		{`{"turn_ttl_minutes":1441}`, "turn_ttl_minutes", "maximum"},
		{`{"turn_ttl_minutes":"10"}`, "turn_ttl_minutes", "type"},
	}
	for _, c := range refused {
		resp, err := h.ValidateSettings(c.settings, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.settings, err)
		}
		if errs := resp.GetErrors(); len(errs) != 1 || errs[0].GetField() != c.field || errs[0].GetCode() != c.code {
			t.Errorf("%s: errors = %v, want %s %s", c.settings, errs, c.field, c.code)
		}
		if _, ok := pluginsdk.AsFieldErrors(mustPlugin(DefaultEndpoints).Configure(context.Background(), pluginsdk.Config{JSON: []byte(c.settings)})); !ok {
			t.Errorf("%s: Configure accepted it", c.settings)
		}
	}
	// A user_agent whose system is not Linux is refused when it is saved,
	// but a stored one still configures the plugin.
	for _, ua := range nonLinuxUserAgents {
		settings := `{"user_agent":"` + ua + `"}`
		resp, err := h.ValidateSettings(settings, nil)
		if errs := resp.GetErrors(); err != nil || len(errs) != 1 || errs[0].GetField() != "user_agent" || errs[0].GetCode() != "linux_only" ||
			!strings.Contains(errs[0].GetMessage(), "must be Linux") || !strings.Contains(errs[0].GetMessage(), "必须是 Linux") {
			t.Errorf("%s: errors = %v %v, want user_agent linux_only", settings, errs, err)
		}
		if err := mustPlugin(DefaultEndpoints).Configure(context.Background(), pluginsdk.Config{JSON: []byte(settings)}); err != nil {
			t.Errorf("%s: Configure refused a stored value: %v", settings, err)
		}
	}
	// Values are trimmed before the check, as an account's own are, and the
	// trimmed settings are what the core stores.
	for ok, normalized := range map[string]string{
		`{}`: "", `{"user_agent":"","originator":""}`: "", `{"user_agent":"sup2api-codex/0.2.0 (Linux 6.12.0; x86_64)\tx","originator":"codex_cli_rs"}`: "",
		`{"user_agent":"UA/1 (Debian 13.0.0; x86_64) xterm\n","originator":" o\r\n"}`: `{"originator":"o","user_agent":"UA/1 (Debian 13.0.0; x86_64) xterm"}`,
		`{"user_agent":" "}`: `{"user_agent":""}`,
		`{"session_pool_size":4,"session_ttl_minutes":240}`:   "",
		`{"session_pool_size":0,"session_ttl_minutes":5}`:     "",
		`{"session_pool_size":64,"session_ttl_minutes":1440}`: "",
		`{"turn_pool_size":5,"turn_ttl_minutes":10}`:          "",
		`{"turn_pool_size":0,"turn_ttl_minutes":1}`:           "",
		`{"turn_pool_size":64,"turn_ttl_minutes":1440}`:       "",
	} {
		if resp, err := h.ValidateSettings(ok, nil); err != nil || len(resp.GetErrors()) != 0 || resp.GetNormalizedConfigJson() != normalized {
			t.Errorf("%s: %v %q %v, want normalized %q", ok, resp.GetErrors(), resp.GetNormalizedConfigJson(), err, normalized)
		}
	}
	p := mustPlugin(DefaultEndpoints)
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{"user_agent":"UA/1 (Debian 13.0.0; x86_64) xterm\n","originator":" o\r\n"}`)}); err != nil {
		t.Fatalf("configure trimmed values: %v", err)
	}
	if got := p.agent(credentials{}); got != (agent{UserAgent: "UA/1 (Debian 13.0.0; x86_64) xterm", Originator: "o"}) {
		t.Fatalf("agent = %+v, want the trimmed settings", got)
	}
	if size, ttl := p.settings.Load().sessionPoolValues(); size != 4 || ttl != 240 {
		t.Fatalf("default sessionPoolValues = (%d, %d), want (4, 240)", size, ttl)
	}
	if size, ttl := p.settings.Load().turnPoolValues(); size != 5 || ttl != 10 {
		t.Fatalf("default turnPoolValues = (%d, %d), want (5, 10)", size, ttl)
	}
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{"session_pool_size":8,"session_ttl_minutes":120,"turn_pool_size":7,"turn_ttl_minutes":15}`)}); err != nil {
		t.Fatalf("configure pool settings: %v", err)
	}
	if size, ttl := p.settings.Load().sessionPoolValues(); size != 8 || ttl != 120 {
		t.Fatalf("custom sessionPoolValues = (%d, %d), want (8, 120)", size, ttl)
	}
	if size, ttl := p.settings.Load().turnPoolValues(); size != 7 || ttl != 15 {
		t.Fatalf("custom turnPoolValues = (%d, %d), want (7, 15)", size, ttl)
	}
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{"session_pool_size":0,"turn_pool_size":0}`)}); err != nil {
		t.Fatalf("configure disabled pool: %v", err)
	}
	if size, ttl := p.settings.Load().sessionPoolValues(); size != 0 || ttl != 240 {
		t.Fatalf("disabled sessionPoolValues = (%d, %d), want (0, 240)", size, ttl)
	}
	if size, ttl := p.settings.Load().turnPoolValues(); size != 0 || ttl != 10 {
		t.Fatalf("disabled turnPoolValues = (%d, %d), want (0, 10)", size, ttl)
	}
}
