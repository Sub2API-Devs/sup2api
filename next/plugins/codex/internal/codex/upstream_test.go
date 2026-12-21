package codex

import (
	"context"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	deviceCreds = `{"access_token":"at-device","refresh_token":"rt-device","chatgpt_account_id":"acct-1"}`
)

var accountTypes = []string{TypeDevice, TypeOAuth}

func TestBuildTestRequest(t *testing.T) {
	h := startPlugin(t, mustPlugin(DefaultEndpoints))
	for _, tc := range []struct {
		typ, model, wantModel string
	}{
		{TypeDevice, "", DefaultTestModel},
		{TypeOAuth, "gpt-6-sol", "gpt-6-sol"},
	} {
		r, err := h.Platform.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
			Account:   account(tc.typ, deviceCreds),
			Model:     tc.model,
			Protocols: []string{ProtocolResponses, ProtocolImages},
		})
		if err != nil {
			t.Fatal(err)
		}
		hd := r.GetHeaders()
		if r.GetMethod() != "POST" ||
			r.GetUrl() != "https://chatgpt.com/backend-api/codex/responses" ||
			hd["chatgpt-account-id"] != "acct-1" ||
			hd["originator"] != Originator ||
			hd["user-agent"] != UserAgent ||
			hd["version"] != OfficialVersion ||
			hd["accept"] != "text/event-stream" ||
			hd["content-type"] != "application/json" ||
			hd["x-codex-beta-features"] != OfficialBetaFeatures ||
			hd["x-codex-routing-hint"] != "model="+tc.wantModel ||
			hd["x-codex-exclude"] != OfficialExclude ||
			hd["x-codex-exclude-stream-fields"] != OfficialExcludeStreamFields ||
			hd["session-id"] == "" ||
			hd["thread-id"] == "" ||
			hd["x-codex-turn-metadata"] == "" ||
			r.GetModel() != tc.wantModel ||
			r.GetUsageProtocol() != ProtocolResponses {
			t.Fatalf("%s: unexpected test request %v", tc.typ, r)
		}
		doc := gjson.Parse(r.GetBodyJson())
		tm := gjson.Parse(hd["x-codex-turn-metadata"])
		if doc.Get("model").Str != tc.wantModel ||
			doc.Get("store").Raw != "false" ||
			doc.Get("stream").Raw != "true" ||
			doc.Get("instructions").Exists() ||
			doc.Get("input.#").Int() != 1 ||
			doc.Get("tool_choice").Str != "auto" ||
			doc.Get("parallel_tool_calls").Raw != "false" ||
			doc.Get("reasoning.summary").Str != "auto" ||
			doc.Get("reasoning.context").Str != "all_turns" ||
			doc.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
			doc.Get("text.verbosity").Str != "low" ||
			hd["x-openai-internal-codex-responses-lite"] != "true" ||
			tm.Get("analytics_enabled").Type != gjson.False ||
			doc.Get("include.0").Str != "reasoning.encrypted_content" ||
			doc.Get("prompt_cache_key").Str != hd["session-id"] ||
			doc.Get("client_metadata.thread_id").Str != hd["thread-id"] {
			t.Fatalf("%s test body = %s (hdr=%v)", tc.typ, r.GetBodyJson(), hd)
		}
		r2, err := h.Platform.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
			Account:   account(tc.typ, deviceCreds),
			Model:     tc.model,
			Protocols: []string{ProtocolResponses, ProtocolImages},
		})
		if err != nil {
			t.Fatal(err)
		}
		if r2.GetHeaders()["thread-id"] == hd["thread-id"] ||
			gjson.Get(r2.GetBodyJson(), "client_metadata.turn_id").Str == doc.Get("client_metadata.turn_id").Str {
			t.Fatalf("BuildTestRequest must generate fresh CSPRNG UUIDv7 thread_id/turn_id on each call")
		}
	}
}

func TestBuildTestRequestByProtocol(t *testing.T) {
	h := startPlugin(t, mustPlugin(DefaultEndpoints))
	build := func(model string, protocols ...string) (*pluginv1.BuildTestRequestResponse, error) {
		return h.Platform.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
			Account: account(TypeDevice, deviceCreds), Model: model, Protocols: protocols})
	}
	r, err := build("gpt-6-sol", ProtocolChat)
	if err != nil || gjson.Get(r.GetBodyJson(), "model").Str != "gpt-6-sol" || gjson.Get(r.GetBodyJson(), "tools").Exists() {
		t.Fatalf("chat: %v %v", r, err)
	}
	r, err = build("gpt-image-2", "openai.embeddings", ProtocolImages, ProtocolResponses)
	if err != nil {
		t.Fatal(err)
	}
	body := gjson.Parse(r.GetBodyJson())
	if body.Get("model").Str != ImageChatModel || body.Get("tools.0.type").Str != "image_generation" || body.Get("tools.0.model").Str != "gpt-image-2" ||
		body.Get("tool_choice.type").Str != "image_generation" || body.Get("stream").Raw != "true" || body.Get("store").Raw != "false" ||
		body.Get("instructions").Exists() || body.Get("input.0.content.0.type").Str != "input_text" ||
		r.GetModel() != "gpt-image-2" || r.GetUsageProtocol() != ProtocolResponses {
		t.Fatalf("image test = %v", r)
	}
	if _, err := build("gpt-6-sol", "openai.embeddings"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no protocol to test: %v", err)
	}
	if r, err := build("gpt-6-sol"); err != nil || gjson.Get(r.GetBodyJson(), "tools").Exists() {
		t.Fatalf("no protocols: %v %v", r, err)
	}
}

func TestNoModelList(t *testing.T) {
	h := startPlugin(t, mustPlugin(DefaultEndpoints))
	for _, typ := range accountTypes {
		if _, err := h.Platform.BuildModelsRequest(context.Background(), &pluginv1.BuildModelsRequestRequest{Account: account(typ, deviceCreds)}); status.Code(err) != codes.Unimplemented {
			t.Fatalf("%s models: %v", typ, err)
		}
	}
}

func TestValidateCredentials(t *testing.T) {
	h := startPlugin(t, mustPlugin(DefaultEndpoints))
	validate := func(typ, creds string) *pluginv1.ValidateCredentialsResponse {
		t.Helper()
		r, err := h.Platform.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{AccountType: typ, CredentialsJson: creds})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	tok := idToken("me@example.com", "acct-7", "plus")
	for _, typ := range accountTypes {
		r := validate(typ, `{"access_token":" at ","id_token":"`+tok+`","expires_at":"1800000123"}`)
		if len(r.GetErrors()) != 0 {
			t.Fatalf("%s errors = %v", typ, r.GetErrors())
		}
		var norm map[string]any
		mustJSON(t, []byte(r.GetNormalizedCredentialsJson()), &norm)
		if norm["access_token"] != "at" || norm["email"] != "me@example.com" || norm["chatgpt_account_id"] != "acct-7" ||
			norm["plan_type"] != "plus" || norm["expires_at"] != float64(1800000123) || len(norm["installation_id"].(string)) != 36 {
			t.Fatalf("%s normalized = %v", typ, norm)
		}
	}
	// Saving without installation_id auto-fills a fresh UUIDv4; saving with an existing installation_id leaves credentials unchanged.
	rAutoInst := validate(TypeOAuth, deviceCreds)
	if len(rAutoInst.GetErrors()) != 0 || !gjson.Get(rAutoInst.GetNormalizedCredentialsJson(), "installation_id").Exists() {
		t.Fatalf("auto installation_id = %v", rAutoInst)
	}
	const withInstCreds = `{"access_token":"at-device","refresh_token":"rt-device","chatgpt_account_id":"acct-1","installation_id":"550e8400-e29b-41d4-a716-446655440000"}`
	if r := validate(TypeOAuth, withInstCreds); len(r.GetErrors()) != 0 || r.GetNormalizedCredentialsJson() != "" {
		t.Fatalf("normal with installation_id = %v", r)
	}
	r := validate(TypeOAuth, `{"access_token":"at","email":"kept@example.com","chatgpt_account_id":"kept","id_token":"`+tok+`"}`)
	var norm map[string]any
	mustJSON(t, []byte(r.GetNormalizedCredentialsJson()), &norm)
	if norm["email"] != "kept@example.com" || norm["chatgpt_account_id"] != "kept" || norm["plan_type"] != "plus" {
		t.Fatalf("kept = %v", norm)
	}
	for _, tc := range []struct {
		typ, creds, field, code string
	}{
		{"apikey", `{"access_token":"x"}`, "account_type", "unsupported"},
		{TypeDevice, `{}`, "access_token", "required"},
		{TypeDevice, `{"access_token":"  "}`, "access_token", "required"},
		{TypeDevice, `{"access_token":5}`, "access_token", "pattern"},
		{TypeDevice, `[1]`, "access_token", "invalid"},
		{TypeDevice, `{"access_token":"x","expires_at":"soon"}`, "expires_at", "pattern"},
		{TypeDevice, `{"access_token":"x","expires_at":"-1"}`, "expires_at", "pattern"},
		{TypeDevice, `{"access_token":"x","expires_at":-1}`, "expires_at", "pattern"},
		{TypeDevice, `{"access_token":"x","expires_at":1.5}`, "expires_at", "pattern"},
		{TypeDevice, `{"access_token":"x","expires_at":1e19}`, "expires_at", "pattern"},
		{TypeDevice, `{"access_token":"x","expires_at":true}`, "expires_at", "pattern"},
		{TypeDevice, `{"access_token":"x","refresh_token":1}`, "refresh_token", "pattern"},
		{"codex_other", `{"access_token":"x"}`, "account_type", "unsupported"},
		{TypeOAuth, `{"access_token":"x","email":1}`, "email", "pattern"},
		{TypeDevice, `{"access_token":"x","user_agent":1}`, "user_agent", "pattern"},
		{TypeOAuth, `{"access_token":"x","originator":"a\u0001b"}`, "originator", "pattern"},
		{TypeOAuth, `{"access_token":"x","user_agent":"a\nb"}`, "user_agent", "pattern"},
		{TypeOAuth, `{"access_token":"x","installation_id":123}`, "installation_id", "pattern"},
		{TypeOAuth, `{"access_token":"x","installation_id":"id\nbad"}`, "installation_id", "pattern"},
	} {
		r := validate(tc.typ, tc.creds)
		if len(r.GetErrors()) != 1 || r.GetErrors()[0].GetField() != tc.field || r.GetErrors()[0].GetCode() != tc.code {
			t.Errorf("%s %s: errors = %v, want %s/%s", tc.typ, tc.creds, r.GetErrors(), tc.field, tc.code)
		}
	}
	if r := validate(TypeDevice, `{"access_token":"x","expires_at":1800000000,"installation_id":"550e8400-e29b-41d4-a716-446655440000"}`); len(r.GetErrors()) != 0 || r.GetNormalizedCredentialsJson() != "" {
		t.Errorf("numeric expires_at: %v", r)
	}
}

func TestIdentity(t *testing.T) {
	at := fakeJWT(map[string]any{"exp": 1800003600, authClaim: map[string]any{"chatgpt_account_id": "acct-at", "chatgpt_plan_type": "pro"}})
	id := parseIdentity(fakeJWT(map[string]any{"email": "a@b.c"}), at)
	if id.Email != "a@b.c" || id.AccountID != "acct-at" || id.PlanType != "pro" {
		t.Fatalf("identity = %+v", id)
	}
	if tokenExpiry(at) != 1800003600 || tokenExpiry("opaque") != 0 {
		t.Fatal("token expiry")
	}
	if parseIdentity("not.a.jwt!", "x") != (identity{}) {
		t.Fatal("garbage token must yield nothing")
	}
}
