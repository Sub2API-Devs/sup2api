package grokbuild

import (
	"cmp"
	"maps"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest/conformance"
)

func conformanceCases() []conformance.Case {
	thin := func(id int64, typ, key string) *pluginv1.Account {
		return &pluginv1.Account{Id: id, Type: typ, CredentialsJson: `{"account_api_key":"` + key + `","remote_account_id":12}`}
	}
	oauthAcc, deviceAcc, ssoAcc := thin(101, TypeOAuth, "gkh_ak_oauth"), thin(102, TypeDevice, "gkh_ak_device"), thin(103, TypeSSO, "gkh_ak_sso")
	return []conformance.Case{
		{
			Name:    "oauth responses stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ApiKeyId: 5, UserId: 6, Model: "grok-4.6", Stream: true},
			Body:    []byte(`{"model":"grok-4.6","input":"hi","stream":true}`),
		},
		{
			Name:    "device responses non-stream",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ApiKeyId: 5, UserId: 6, Model: "grok-4.6", Stream: false},
			Body:    []byte(`{"model":"grok-4.6","input":"hi","stream":false}`),
		},
		{
			Name:    "oauth chat stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolChat, ApiKeyId: 5, UserId: 6, Model: "grok-4.6", Stream: true},
			Body:    []byte(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		},
		{
			Name:    "device chat non-stream",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolChat, ApiKeyId: 5, UserId: 6, Model: "grok-4.6", Stream: false},
			Body:    []byte(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			Name:    "oauth images non-stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-image"},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"a cat"}`),
		},
		{
			Name:    "oauth images stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-image", Stream: true},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"a cat","stream":true}`),
		},
		{
			Name:    "device images edit non-stream",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, ApiKeyId: 5, UserId: 6, UpstreamEndpoint: "images_edits", Model: "grok-imagine-image"},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"edit cat"}`),
		},
		{
			Name:    "oauth images edit stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, ApiKeyId: 5, UserId: 6, UpstreamEndpoint: "images_edits", Model: "grok-imagine-image", Stream: true},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"edit cat","stream":true}`),
		},
		{
			Name:    "oauth videos generations",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosGenerations, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-video"},
			Body:    []byte(`{"model":"grok-imagine-video","prompt":"ocean waves"}`),
		},
		{
			Name:    "sso videos edits",
			Account: ssoAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosEdits, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-video"},
			Body:    []byte(`{"model":"grok-imagine-video","prompt":"add sunset"}`),
		},
		{
			Name:    "device videos extensions",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosExtensions, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-video"},
			Body:    []byte(`{"model":"grok-imagine-video","prompt":"continue panning"}`),
		},
		{
			Name:    "oauth videos status non-stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosStatus, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-video", PathParams: map[string]string{"id": "vid_123"}},
			Body:    []byte(`{}`),
		},
		{
			Name:    "oauth videos status stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosStatus, ApiKeyId: 5, UserId: 6, Model: "grok-imagine-video", Stream: true, PathParams: map[string]string{"id": "vid_123"}},
			Body:    []byte(`{}`),
		},
		{
			Name:    "sso audio tts non-stream",
			Account: ssoAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, ApiKeyId: 5, UserId: 6, Model: "grok-voice"},
			Body:    []byte(`{"model":"grok-voice","input":"hello","voice":"ara"}`),
		},
		{
			Name:    "sso audio tts stream",
			Account: ssoAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, ApiKeyId: 5, UserId: 6, Model: "grok-voice", Stream: true},
			Body:    []byte(`{"model":"grok-voice","input":"hello","voice":"ara","stream":true}`),
		},
		{
			Name:    "oauth audio stt non-stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioSTT, ApiKeyId: 5, UserId: 6, Model: "grok-voice"},
			Body:    []byte(`{"model":"grok-voice","audio":"base64data"}`),
		},
		{
			Name:    "oauth audio stt stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioSTT, ApiKeyId: 5, UserId: 6, Model: "grok-voice", Stream: true},
			Body:    []byte(`{"model":"grok-voice","audio":"base64data","stream":true}`),
		},
	}
}

func TestConformance(t *testing.T) {
	manifestJSON := readManifest(t)
	plg, err := New(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	var exceptions []conformance.Exception
	for _, c := range conformanceCases() {
		exceptions = append(exceptions, conformance.Exception{
			Check: "07_failover", Case: c.Name,
			Reason: "x-grok-hub-request-id passes on the request id, which the check changes between the two builds; TestFailoverBuildsFromScratch compares them with one id",
		})
		if c.Meta.GetProtocol() == ProtocolVideosStatus {
			exceptions = append(exceptions, conformance.Exception{Check: "03_body", Case: c.Name, Reason: "GET /v1/videos/:id has no body"})
		}
	}
	conformance.Run(t, conformance.Plugin{
		Platform: plg,
		Manifest: manifestJSON,
		Config:   map[string]any{"hub_base_url": testHubURL, "hub_api_key": testAdminKey},
		Protocols: []string{
			ProtocolResponses, ProtocolChat, ProtocolImages,
			ProtocolVideosGenerations, ProtocolVideosEdits, ProtocolVideosExtensions, ProtocolVideosStatus,
			ProtocolAudioTTS, ProtocolAudioSTT,
		},
		Credentials: []string{"authorization", "x-grok-hub-gateway-sig"},
		Authoritative: map[string]string{
			"x-grok-hub-api-key-id": "covered by the gateway signature: another value would not verify",
			"x-grok-hub-user-id":    "covered by the gateway signature: another value would not verify",
			"x-grok-hub-is-probe":   "covered by the gateway signature: no client request may pass for a probe",
		},
		Exceptions: exceptions,
		FixClock:   func(now time.Time) { plg.fixedNowUnixNano.Store(now.UnixNano()) },
	}, conformanceCases()...)
}

func configured(t *testing.T) *Plugin {
	t.Helper()
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	p.connection.Store(&Connection{HubBaseURL: testHubURL, HubAPIKey: testAdminKey})
	return p
}

// A retry on another account is what a first attempt on it would be.
func TestFailoverBuildsFromScratch(t *testing.T) {
	p := configured(t)
	for _, c := range conformanceCases() {
		build := func(acc *pluginv1.Account, attempt int32) *pluginv1.UpstreamRequest {
			t.Helper()
			meta := proto.Clone(c.Meta).(*pluginv1.RequestMeta)
			meta.RequestId = "req-1"
			up, err := p.BuildUpstream(t.Context(), &pluginv1.ExecuteRequest{Account: acc, Meta: meta, Body: c.Body, Attempt: attempt})
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			return up
		}
		other := &pluginv1.Account{Id: 900, Type: c.Account.GetType(), CredentialsJson: `{"account_api_key":"gkh_ak_other"}`}
		fresh, first := build(other, 0), build(c.Account, 0)
		if proto.Equal(fresh, first) || !proto.Equal(fresh, build(other, 1)) {
			t.Errorf("%s: the retry differs from a fresh request", c.Name)
		}
	}
}

func TestUpstreamRoutesAndBodies(t *testing.T) {
	p := configured(t)
	acc := &pluginv1.Account{Id: 7, Type: TypeOAuth, CredentialsJson: thinCreds}
	for name, tc := range map[string]struct {
		meta             *pluginv1.RequestMeta
		body             string
		path, sent, mode string // mode: the model reported
	}{
		"responses":     {&pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6"}, `{"model":"alias","input":"hi"}`, "POST /v1/responses", `{"model":"grok-4.6","input":"hi"}`, "grok-4.6"},
		"chat stream":   {&pluginv1.RequestMeta{Protocol: ProtocolChat, Model: "grok-4.6", Stream: true}, `{"model":"grok-4.6","stream":true}`, "POST /v1/chat/completions", `{"model":"grok-4.6","stream":true,"stream_options":{"include_usage":true}}`, "grok-4.6"},
		"images":        {&pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: "images_generations", Model: "m"}, `{"prompt":"x"}`, "POST /v1/images/generations", `{"prompt":"x","model":"m"}`, "m"},
		"image edits":   {&pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: "images_edits", Model: "m"}, `{"model":"m"}`, "POST /v1/images/edits", `{"model":"m"}`, "m"},
		"video":         {&pluginv1.RequestMeta{Protocol: ProtocolVideosGenerations, Model: "v"}, `{"model":"v"}`, "POST /v1/videos/generations", `{"model":"v"}`, "v"},
		"video edits":   {&pluginv1.RequestMeta{Protocol: ProtocolVideosEdits, Model: "v"}, `{"model":"v"}`, "POST /v1/videos/edits", `{"model":"v"}`, "v"},
		"video extends": {&pluginv1.RequestMeta{Protocol: ProtocolVideosExtensions, Model: "v"}, `{"model":"v"}`, "POST /v1/videos/extensions", `{"model":"v"}`, "v"},
		"video status":  {&pluginv1.RequestMeta{Protocol: ProtocolVideosStatus, Model: "v", PathParams: map[string]string{"id": "a/b"}}, `{}`, "GET /v1/videos/a%2Fb", "", "v"},
		"tts default":   {&pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, Model: "grok-voice"}, `{"text":"hi"}`, "POST /v1/tts", `{"text":"hi"}`, "grok-voice"},
		"tts own model": {&pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, Model: "grok-voice"}, `{"model":"grok-tts-2"}`, "POST /v1/tts", `{"model":"grok-tts-2"}`, "grok-tts-2"},
		"tts mapped":    {&pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, Model: "mapped"}, `{"text":"hi"}`, "POST /v1/tts", `{"text":"hi","model":"mapped"}`, "mapped"},
		"stt not json":  {&pluginv1.RequestMeta{Protocol: ProtocolAudioSTT, Model: "grok-voice"}, "RIFF\x00", "POST /v1/stt", "RIFF\x00", "grok-voice"},
	} {
		up, err := p.BuildUpstream(t.Context(), &pluginv1.ExecuteRequest{Account: acc, Meta: tc.meta, Body: []byte(tc.body)})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := up.GetMethod() + " " + up.GetUrl(); got != tc.path[:len(tc.path)-len(pathOf(tc.path))]+testHubURL+pathOf(tc.path) {
			t.Errorf("%s: %s", name, got)
		}
		if string(up.GetBody()) != tc.sent {
			t.Errorf("%s: body = %s, want %s", name, up.GetBody(), tc.sent)
		}
		if up.GetUpstreamModel() != tc.mode {
			t.Errorf("%s: model = %q", name, up.GetUpstreamModel())
		}
	}
	for name, in := range map[string]*pluginv1.ExecuteRequest{
		"legacy account": {Account: &pluginv1.Account{Id: 7, Type: TypeOAuth, CredentialsJson: legacyCreds}, Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses}},
		"other type":     {Account: &pluginv1.Account{Id: 7, Type: "x", CredentialsJson: thinCreds}, Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses}},
		"other protocol": {Account: acc, Meta: &pluginv1.RequestMeta{Protocol: "x"}},
		"no video":       {Account: acc, Meta: &pluginv1.RequestMeta{Protocol: ProtocolVideosStatus}},
	} {
		if _, err := p.BuildUpstream(t.Context(), in); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	p.connection.Store(&Connection{})
	if _, err := p.BuildUpstream(t.Context(), &pluginv1.ExecuteRequest{Account: acc, Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses}}); err == nil {
		t.Error("a request without a hub passed")
	}
}

func pathOf(call string) string {
	for i, c := range call {
		if c == '/' {
			return call[i:]
		}
	}
	return ""
}

func TestClientHeadersCannotNameACaller(t *testing.T) {
	up, err := configured(t).BuildUpstream(t.Context(), &pluginv1.ExecuteRequest{
		Account: &pluginv1.Account{Id: 7, Type: TypeOAuth, CredentialsJson: thinCreds},
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", UserId: 6, ApiKeyId: 5},
		Body:    []byte(`{}`),
		InboundHeaders: map[string]string{
			"session-id": "s-1", "x-client-request-id": "r-1", "authorization": "Bearer client",
			"x-grok-hub-user-id": "1", "x-grok-hub-is-probe": "1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	all := maps.Clone(up.GetDefaultHeaders())
	maps.Copy(all, up.GetHeaders())
	for k, want := range map[string]string{
		"session-id": "s-1", "x-client-request-id": "r-1", "authorization": "Bearer " + testAcctKey,
		"x-grok-hub-user-id": "6", "x-grok-hub-api-key-id": "5", "x-grok-hub-is-probe": "",
	} {
		if all[k] != want {
			t.Errorf("%s = %q, want %q", k, all[k], want)
		}
	}
}

func TestTestAndModelsRequests(t *testing.T) {
	p := configured(t)
	acc := &pluginv1.Account{Id: 7, Type: TypeOAuth, CredentialsJson: thinCreds}
	req, err := p.BuildTestRequest(t.Context(), &pluginv1.BuildTestRequestRequest{Account: acc})
	if err != nil || req.GetUrl() != testHubURL+"/v1/responses" || req.GetModel() != DefaultTestModel || req.GetHeaders()["x-grok-hub-is-probe"] != "1" || req.GetHeaders()["x-grok-hub-gateway-sig"] == "" {
		t.Errorf("test = %v, %v", req, err)
	}
	req, err = p.BuildTestRequest(t.Context(), &pluginv1.BuildTestRequestRequest{Account: acc, Model: "m", Protocols: []string{ProtocolChat}})
	if err != nil || req.GetUrl() != testHubURL+"/v1/chat/completions" || req.GetUsageProtocol() != ProtocolChat {
		t.Errorf("chat test = %v, %v", req, err)
	}
	models, err := p.BuildModelsRequest(t.Context(), &pluginv1.BuildModelsRequestRequest{Account: acc})
	if err != nil || models.GetUrl() != testHubURL+"/v1/models" || models.GetHeaders()["authorization"] != "Bearer "+testAcctKey {
		t.Errorf("models = %v, %v", models, err)
	}
	for proto, want := range map[string]string{ProtocolVideosStatus: "grok-imagine-video", ProtocolAudioTTS: "grok-voice", ProtocolAudioSTT: "grok-voice", "": DefaultTestModel} {
		got, err := p.ResolveModel(t.Context(), &pluginv1.ResolveModelRequest{Meta: &pluginv1.RequestMeta{Protocol: proto}})
		if err != nil || got.GetModel() != want {
			t.Errorf("model of %q = %v, %v", proto, got, err)
		}
	}
}

// An uploaded recording keeps the boundary its body is written with.
func TestSTTKeepsMultipartContentType(t *testing.T) {
	p := configured(t)
	const form = "Multipart/Form-Data; boundary=----x7"
	for _, tc := range []struct {
		proto, header, value, want string
	}{
		{ProtocolAudioSTT, "Content-Type", form, form},
		{ProtocolAudioSTT, "content-type", form, form},
		{ProtocolAudioSTT, "content-type", "audio/wav", jsonType},
		{ProtocolAudioSTT, "x-other", form, jsonType},
		{ProtocolAudioTTS, "content-type", form, jsonType},
	} {
		body := []byte("------x7\r\ncontent-disposition: form-data; name=\"file\"\r\n\r\nRIFF\r\n------x7--\r\n")
		u, err := p.BuildUpstream(t.Context(), &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{Protocol: tc.proto}, Body: body, InboundHeaders: map[string]string{tc.header: tc.value},
			Account: &pluginv1.Account{Id: 1, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"gkh_ak_1"}`},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := cmp.Or(u.GetHeaders()["content-type"], u.GetDefaultHeaders()["content-type"]); got != tc.want || string(u.GetBody()) != string(body) {
			t.Errorf("%+v: content type %q, body %q", tc, got, u.GetBody())
		}
	}
}
