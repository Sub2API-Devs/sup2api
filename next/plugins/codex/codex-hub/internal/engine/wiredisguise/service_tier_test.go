package wiredisguise

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
)

const tierTestNowMs = int64(1_798_000_000_000)

// officialServiceTiers is service_tiers of rust-v0.180.0 models.json plus the
// ultrafast models of OpenAI's documentation, spelled out so that the check does
// not depend on the data it verifies nor on a checkout of the official source.
var officialServiceTiers = map[string][]string{
	"gpt-6.3-astra": {"priority"}, "gpt-6.2-sol": {"priority", "ultrafast"}, "gpt-6.2-astra": {"priority", "ultrafast"},
	"gpt-6-astra": {"priority", "ultrafast"}, "gpt-6.1-sol": {"priority", "ultrafast"}, "gpt-6.1-terra": {"priority"},
	"gpt-6-sol": {"priority"}, "gpt-6-luna": {"priority"}, "gpt-5.6-sol": {"priority"},
	"gpt-5.6-terra": {"priority"}, "gpt-5.6-luna": {"priority"}, "gpt-5.5": {"priority"},
	"codex-auto-review":        {"priority"},
	"gpt-daybreak-blue-latest": nil,
	"gpt-daybreak-red-latest":  nil,
}

// inspectAndShape runs a body carrying the raw service_tier JSON ("" = absent)
// through both stages, HTTP or WebSocket.
func inspectAndShape(t *testing.T, model, rawTier string, ws bool, headers map[string]string) (InboundEnvelope, ShapedRequest, error) {
	t.Helper()
	body := `{"type":"response.create","model":"` + model + `","input":"hi"}`
	if rawTier != "" {
		body = strings.TrimSuffix(body, "}") + `,"service_tier":` + rawTier + `}`
	}
	env, err := InspectInbound([]byte(body), headers, InspectOptions{ClientProtocol: ProtocolResponses, ApiKeyID: 7, UserID: 3, WebSocket: ws, EmulateClient: true, NowMs: tierTestNowMs})
	agent := persona.ResolveAgent("", "", false, "", "")
	// Shaping judges the tier itself: it must agree even with an empty envelope.
	shapeEnv := env
	if err != nil {
		shapeEnv = InboundEnvelope{InboundFlags: InboundFlags{WebSocket: ws, EmulateClient: true}}
	}
	ids := DeriveBaseIdentity(5, 7, "", "seatbelt", true, shapeEnv, tierTestNowMs)
	shaped, shapeErr := ShapeRequest([]byte(body), shapeEnv, ids, agent, ShapeOptions{InboundHeaders: headers, Auth: HeaderAuthInput{AccessToken: "at"}, NowMs: tierTestNowMs})
	if (err == nil) != (shapeErr == nil) || err != nil && err.Error() != shapeErr.Error() {
		t.Fatalf("inspect and shape disagree: %v / %v", err, shapeErr)
	}
	return env, shaped, err
}

func checkSentTier(t *testing.T, env InboundEnvelope, shaped ShapedRequest, model, want string) {
	t.Helper()
	field := gjson.GetBytes(shaped.Body, "service_tier")
	if field.Exists() != (want != "") || field.String() != want || env.ServiceTier != want || shaped.BodyInfo.ServiceTier != want {
		t.Fatalf("tier body=%s env=%q info=%q, want %q", field.Raw, env.ServiceTier, shaped.BodyInfo.ServiceTier, want)
	}
	if at := strings.Index(string(shaped.Body), `"service_tier"`); want != "" && at > strings.Index(string(shaped.Body), `"input"`) {
		t.Fatalf("service_tier must precede input: %s", shaped.Body)
	}
	wantHint := "model=" + model
	if want != "" {
		wantHint += ";tier=" + want
	}
	if got := shaped.Headers["x-codex-routing-hint"]; got != wantHint {
		t.Fatalf("routing hint = %q, want %q", got, wantHint)
	}
}

func TestServiceTierMatrixOverOfficialCatalog(t *testing.T) {
	cases := []struct{ name, raw, tier, code string }{ // tier: what is asked of the catalog, "" = not sent
		{"absent", "", "", ""},
		{"null", `null`, "", ""},
		{"empty", `" "`, "", ""},
		{"default", `"default"`, "", ""},
		{"auto", `"Auto"`, "", ""},
		{"flex", `"flex"`, "flex", ""},
		{"fast", `"fast"`, "priority", ""},
		{"priority", `" Priority "`, "priority", ""},
		{"ultrafast", `"ultrafast"`, "ultrafast", ""},
		{"unknown", `"scale"`, "scale", ""},
		{"number", `1`, "", "invalid_type"},
		{"bool", `true`, "", "invalid_type"},
		{"object", `{"id":"priority"}`, "", "invalid_type"},
		{"array", `["priority"]`, "", "invalid_type"},
	}
	for model, tiers := range officialServiceTiers {
		if got := ModelProfileFor(model).ServiceTiers; !slices.Equal(got, tiers) {
			t.Fatalf("%s ServiceTiers = %v, want %v", model, got, tiers)
		}
		for _, tc := range cases {
			for _, ws := range []bool{false, true} {
				wantCode := tc.code
				if tc.tier != "" && tc.tier != "flex" && !slices.Contains(tiers, tc.tier) {
					wantCode = "unsupported_service_tier"
				}
				env, shaped, err := inspectAndShape(t, model, tc.raw, ws, nil)
				if wantCode == "" {
					if err != nil {
						t.Fatalf("%s %s ws=%v: %v", model, tc.name, ws, err)
					}
					checkSentTier(t, env, shaped, model, tc.tier)
					continue
				}
				var paramErr *RequestParamError
				if !errors.As(err, &paramErr) || paramErr.Param != "service_tier" || paramErr.Code != wantCode || status.Code(err) != codes.InvalidArgument {
					t.Fatalf("%s %s ws=%v: error %#v, want code %s", model, tc.name, ws, err, wantCode)
				}
			}
		}
	}
}

func TestServiceTierErrorMessages(t *testing.T) {
	for _, tc := range []struct{ model, raw, want string }{
		{"gpt-6-sol", `"ultrafast"`, "Model 'gpt-6-sol' does not support service_tier 'ultrafast'. Supported service tiers: priority (fast), flex."},
		{"gpt-daybreak-red-latest", `"fast"`, "Model 'gpt-daybreak-red-latest' does not support service_tier 'fast'. Supported service tiers: flex."},
		{"gpt-6.2-sol", `"scale"`, "Model 'gpt-6.2-sol' does not support service_tier 'scale'. Supported service tiers: priority (fast), ultrafast, flex."},
		{"gpt-6-sol", `7`, "Invalid type for 'service_tier': expected a string."},
	} {
		if _, _, err := inspectAndShape(t, tc.model, tc.raw, false, nil); err == nil || err.Error() != tc.want {
			t.Fatalf("error = %v, want %s", err, tc.want)
		}
	}
	_, _, err := inspectAndShape(t, "gpt-6-sol", `"`+strings.Repeat("x", 5000)+`"`, false, nil)
	if err == nil || len(err.Error()) > 300 {
		t.Fatalf("a long tier is not clipped: %v", err)
	}
}

func TestServiceTierModelsOutsideTheCatalog(t *testing.T) {
	accepts := func(model, tier string) bool {
		_, _, err := inspectAndShape(t, model, strconv.Quote(tier), false, nil)
		return err == nil
	}
	check := func(models []string, priority bool) {
		for _, model := range models {
			if accepts(model, "fast") != priority || accepts(model, "priority") != priority || accepts(model, "ultrafast") || !accepts(model, "flex") {
				t.Fatalf("%s: want priority=%v, no ultrafast, flex", model, priority)
			}
		}
	}
	// Retired models get no paid tier; future ones may have priority.
	check([]string{
		"gpt-5", "gpt-5-codex", "gpt-5.1", "gpt-5.2-codex", "gpt-5.3-codex", "gpt-5.4", "gpt-5.4-codex",
		"o1", "o3", "o3-pro", "o4-mini", "gpt-4", "gpt-4o", "gpt-4.1", "gpt-3.5-turbo",
	}, false)
	check([]string{"gpt-7-preview", "gpt-9-unknown", "gpt-6.2-luna", "gpt-6.4-sol"}, true)
}

func TestServiceTierGuardianIsDroppedSilently(t *testing.T) {
	for _, raw := range []string{`"priority"`, `"ultrafast"`, `"flex"`, `42`} {
		env, shaped, err := inspectAndShape(t, "codex-auto-review", raw, false, map[string]string{"x-codex-guardian": "reviewer"})
		if err != nil {
			t.Fatalf("guardian with %s: %v", raw, err)
		}
		if env.ServiceTier != "" || gjson.GetBytes(shaped.Body, "service_tier").Exists() || shaped.Headers["x-codex-routing-hint"] != "" {
			t.Fatalf("guardian kept a tier: %s", shaped.Body)
		}
	}
}

func TestServiceTierUltrafastModels(t *testing.T) {
	for _, model := range []string{
		"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6-astra", "gpt-6.1-sol",
		" GPT-6.2-Sol ", "openai/gpt-6.1-sol", "models/GPT-6-Astra", // canonicalized spellings
	} {
		if got := ModelProfileFor(model).ServiceTiers; !slices.Equal(got, []string{"priority", "ultrafast"}) {
			t.Fatalf("%q ServiceTiers = %v", model, got)
		}
		for _, ws := range []bool{false, true} {
			env, shaped, err := inspectAndShape(t, model, `"ultrafast"`, ws, nil)
			if err != nil {
				t.Fatalf("%q ws=%v: %v", model, ws, err)
			}
			checkSentTier(t, env, shaped, strings.TrimSpace(model), "ultrafast")
		}
	}
	for _, model := range []string{
		"gpt-6.3-astra", "gpt-6.1-terra", "gpt-6-sol", "gpt-6-luna", "gpt-6", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-5.5",
		"codex-auto-review", "gpt-daybreak-blue-latest", "gpt-daybreak-red-latest",
		// Variants resolved by prefix, some extending an ultrafast slug.
		"gpt-6.2-luna", "gpt-6.2-sol-mini", "gpt-6.1-sol-2027", "gpt-6-astra-preview", "gpt-6.2", "gpt-6.1",
	} {
		if _, _, err := inspectAndShape(t, model, `"ultrafast"`, false, nil); err == nil {
			t.Fatalf("%s accepted ultrafast", model)
		}
	}
	if len(serverCatalogTiers) != 4 {
		t.Fatalf("serverCatalogTiers = %v, want the 4 documented models", serverCatalogTiers)
	}
}
