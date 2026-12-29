package grok

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func names(h Headers) []string {
	var out []string
	for _, kv := range h {
		if !strings.HasPrefix(kv[0], "x-sub2api-") {
			out = append(out, kv[0])
		}
	}
	return out
}

func value(h Headers, name string) string {
	for _, kv := range h {
		if kv[0] == name {
			return kv[1]
		}
	}
	return ""
}

// The orders are those of xai-org/grok-build 1.0.45 on the wire. sub2api-grok-cli relies on them.
func TestHeaderOrderOfEveryCall(t *testing.T) {
	ep := OfficialEndpoints()
	client := ClientIdentity{}.Resolve(ClientIdentity{})
	const proxy, api = "https://cli-chat-proxy.grok.com/v1", "https://api.x.ai/v1"
	call := func(k Kind, target string, stream bool, contentType string) Headers {
		return ep.APIHeaders(APICall{Kind: k, Target: target, AccessToken: "at", UserID: "u", Email: "e@x", Client: client, Stream: stream,
			ContentType: contentType, Model: "m", Session: &Session{ConversationID: "c", SessionID: "c", AgentID: "a", RequestID: "r", TurnIdx: "1"}})
	}
	const (
		js       = "application/json"
		sampling = "content-type user-agent x-xai-token-auth x-authenticateresponse x-grok-client-mode x-grok-client-version x-grok-user-id " +
			"x-grok-conv-group-id x-grok-client-identifier authorization x-grok-conv-id x-grok-req-id x-grok-model-override x-grok-session-id x-grok-agent-id x-grok-turn-idx accept"
		media       = "content-type authorization x-grok-session-id accept user-agent x-grok-client-version x-grok-client-identifier"
		video       = "authorization x-grok-session-id content-type accept user-agent x-grok-client-version x-grok-client-identifier"
		videoStatus = "authorization x-grok-session-id accept content-type user-agent x-grok-client-version x-grok-client-identifier"
		atProxy     = " x-xai-token-auth x-authenticateresponse x-grok-client-mode"
	)
	for name, tc := range map[string]struct {
		h      Headers
		want   string
		accept string
	}{
		"responses":            {call(KindResponses, proxy+"/responses", false, js), sampling, "*/*"},
		"streamed responses":   {call(KindResponses, proxy+"/responses", true, js), sampling + " x-grok-doom-loop-check x-grok-exact-repetition-check", "text/event-stream"},
		"streamed chat":        {call(KindChat, proxy+"/chat/completions", true, js), sampling, "text/event-stream"},
		"responses at the API": {call(KindResponses, api+"/responses", false, js), strings.Replace(sampling, "x-xai-token-auth x-authenticateresponse ", "", 1), "*/*"},
		"billing":              {call(KindBilling, proxy+"/billing", false, ""), "authorization x-xai-token-auth x-userid x-grok-client-version x-grok-client-mode accept user-agent", "*/*"},
		"models":               {call(KindModels, proxy+"/models", false, ""), "authorization x-xai-token-auth x-userid x-grok-client-version x-grok-client-mode x-email accept user-agent", "*/*"},
		"models at the API":    {call(KindModels, api+"/models", false, ""), "authorization x-userid x-grok-client-version x-grok-client-mode x-email accept user-agent", "*/*"},
		"images":               {call(KindImages, api+"/images/generations", false, js), media, "*/*"},
		"streamed images":      {call(KindImages, api+"/images/generations", true, js), media, "text/event-stream"},
		"videos":               {call(KindVideos, api+"/videos/generations", false, js), video, "*/*"},
		"videos at the proxy":  {call(KindVideos, proxy+"/videos/generations", false, js), video + atProxy, "*/*"},
		"video status":         {call(KindVideoStatus, api+"/videos/1", false, ""), videoStatus, "*/*"},
		"status at the proxy":  {call(KindVideoStatus, proxy+"/videos/1", false, ""), videoStatus + atProxy, "*/*"},
		"transcription":        {call(KindSTT, api+"/stt", false, "multipart/form-data; boundary=b"), media, "*/*"},
		"speech":               {call(KindTTS, api+"/tts", false, js), media, "application/json, audio/*"},
		"images at the proxy":  {call(KindImages, proxy+"/images/generations", false, js), media + atProxy, "*/*"},
		"refresh":              {RefreshHeaders(client), "content-type accept user-agent", "*/*"},
		"code exchange":        {ExchangeHeaders(client), "x-grok-client-version content-type accept user-agent", "*/*"},
		"device":               {DeviceHeaders(client), "x-grok-client-version x-grok-client-surface content-type accept user-agent", "*/*"},
	} {
		if got := strings.Join(names(tc.h), " "); got != tc.want || value(tc.h, "accept") != tc.accept {
			t.Errorf("%s, accept %q:\n got %s\nwant %s", name, value(tc.h, "accept"), got, tc.want)
		}
		if value(tc.h, "x-sub2api-grok-pool-size") != "0" {
			t.Errorf("%s: the helper would replace the conversation IDs", name)
		}
	}
	if got := value(call(KindVideos, api+"/videos/generations", false, js), "user-agent"); got != "xai-grok-build/1.0.45" {
		t.Errorf("media user agent = %q", got)
	}
	if got := value(call(KindVideoStatus, api+"/videos/1", false, ""), "content-type"); got != js {
		t.Errorf("content type of a video status request = %q", got)
	}
	if got := value(call(KindChat, proxy+"/chat/completions", false, js), "x-grok-conv-group-id"); got != ConversationGroupID("c") {
		t.Errorf("conversation group = %q", got)
	}
	h := ep.APIHeaders(APICall{Kind: KindResponses, UserID: "a\r\nb: c", Client: client})
	if value(h, "x-grok-user-id") != "" {
		t.Error("a control character was sent")
	}
}

func TestTargetBaseURL(t *testing.T) {
	official := OfficialEndpoints()
	mock := Endpoints{CLIBase: "http://127.0.0.1:1/v1", APIBase: OfficialAPIBase}
	mirror := Endpoints{CLIBase: "http://127.0.0.1:1/v1", APIBase: "http://127.0.0.1:2/v1"}
	const proxy, region = "https://cli-chat-proxy.grok.com/v1", "https://us-east-1.api.x.ai/v1"
	for _, tc := range []struct {
		ep            Endpoints
		account       string
		sampling, img string
	}{
		{official, "", proxy, "https://api.x.ai/v1"},
		{official, proxy, proxy, "https://api.x.ai/v1"},
		{official, region, region, region},
		{mock, "", mock.CLIBase, mock.CLIBase},
		{mirror, "", mirror.CLIBase, mirror.APIBase},
	} {
		for _, k := range []Kind{KindResponses, KindChat, KindModels, KindBilling} {
			if got := tc.ep.TargetBaseURL(tc.account, k); got != tc.sampling {
				t.Errorf("%s of %q goes to %s, want %s", k, tc.account, got, tc.sampling)
			}
		}
		for _, k := range []Kind{KindImages, KindVideos, KindVideoStatus, KindTTS, KindSTT} {
			if got := tc.ep.TargetBaseURL(tc.account, k); got != tc.img {
				t.Errorf("%s of %q goes to %s, want %s", k, tc.account, got, tc.img)
			}
		}
	}
}

func TestFormsKeepTheirOrder(t *testing.T) {
	a := Authorization{State: "s", Verifier: "v", RedirectURI: "http://127.0.0.1:50000/callback"}
	const callback, id = "http%3A%2F%2F127.0.0.1%3A50000%2Fcallback", "client_id=" + ClientID
	for got, want := range map[string]string{
		RefreshForm("r t+~*", "", "").Encode():       "grant_type=refresh_token&refresh_token=r+t%2B%7E*&" + id,
		RefreshForm("rt", "Team", "team-1").Encode(): "grant_type=refresh_token&refresh_token=rt&" + id + "&principal_type=Team&principal_id=team-1",
		a.CodeForm("c").Encode():                     "grant_type=authorization_code&code=c&redirect_uri=" + callback + "&" + id + "&code_verifier=v",
		DeviceTokenForm("dc").Encode():               "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code&device_code=dc&" + id,
	} {
		if got != want {
			t.Errorf("form = %s\nwant   %s", got, want)
		}
	}
	if got := DeviceCodeForm(false).Encode(); !strings.HasPrefix(got, id+"&scope=openid+profile+") || !strings.HasSuffix(got, "&referrer=grok-build") {
		t.Errorf("device form = %s", got)
	}
}

func TestAuthorizeURL(t *testing.T) {
	ports := map[string]bool{}
	for range 20 {
		a, page := OfficialEndpoints().NewAuthorization("", true)
		_, query, _ := strings.Cut(page, "?")
		var order []string
		for part := range strings.SplitSeq(query, "&") {
			name, _, _ := strings.Cut(part, "=")
			order = append(order, name)
		}
		want := []string{"response_type", "client_id", "redirect_uri", "scope", "code_challenge", "code_challenge_method", "state", "nonce", "principal_type", "referrer"}
		if !slices.Equal(order, want) || strings.Contains(query, "+") {
			t.Fatalf("authorize query = %s", query)
		}
		values, err := url.ParseQuery(query)
		if err != nil || values.Get("scope") != TeamScope || values.Get("redirect_uri") != a.RedirectURI || values.Get("state") != a.State {
			t.Fatalf("authorize query = %v, %v", values, err)
		}
		for _, field := range []string{"state", "nonce"} {
			if id, err := uuid.Parse(values.Get(field)); err != nil || id.Version() != 7 {
				t.Errorf("%s = %s", field, values.Get(field))
			}
		}
		u, err := url.Parse(a.RedirectURI)
		if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/callback" || !ValidRedirectURI(a.RedirectURI) {
			t.Fatalf("redirect = %s", a.RedirectURI)
		}
		if port, _ := strconv.Atoi(u.Port()); port < 49152 || port > 65535 {
			t.Errorf("port = %d", port)
		}
		ports[u.Port()] = true
	}
	if len(ports) < 2 {
		t.Error("the port is not random")
	}
	if a, _ := OfficialEndpoints().NewAuthorization("http://localhost:1/x", false); a.RedirectURI != "http://localhost:1/x" {
		t.Errorf("a given redirect became %s", a.RedirectURI)
	}
}

func TestConversationGroupID(t *testing.T) {
	// The first is a test vector of the official client.
	for conv, want := range map[string]string{"root-session-123": "111fc242-925b-5a7d-826e-2974daad239f", "": ""} {
		if got := ConversationGroupID(conv); got != want {
			t.Errorf("ConversationGroupID(%q) = %q, want %q", conv, got, want)
		}
	}
}

func TestAgentIDs(t *testing.T) {
	id := NewAgentID()
	if parsed, err := uuid.Parse(id); err != nil || parsed.Version() != 5 || parsed.Variant() != uuid.RFC4122 || id != strings.ToLower(id) || id == NewAgentID() {
		t.Errorf("new agent ID = %s", id)
	}
	for raw, want := range map[string]string{
		id: id, " 0A4E7D0C-3F0F-4A53-9D5E-0D1B6A4B9C11 ": "0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c11",
		"0a4e7d0c3f0f4a539d5e0d1b6a4b9c11": "", "{0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c11}": "", "00000000-0000-0000-0000-000000000000": "", "x": "", "": "",
	} {
		if got, ok := NormalizeAgentID(raw); got != want || ok != (want != "") {
			t.Errorf("NormalizeAgentID(%q) = %q, %v", raw, got, ok)
		}
	}
}
