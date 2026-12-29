package engine_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestClassifyFailureAllReasonCodesAndTiers(t *testing.T) {
	// 1) Proxy HTML 403 -> 502 proxy_error (never locks account)
	html403 := engine.ClassifyFailure(engine.FailureInput{
		Status:      http.StatusForbidden,
		ContentType: "text/html; charset=utf-8",
		Body:        []byte("<!DOCTYPE html><html><body><h1>403 Forbidden - Squid</h1></body></html>"),
	})
	if html403.HubErr.HTTPStatus != http.StatusBadGateway || html403.HubErr.Code != hubcore.CodeProxyError || html403.NextStatus != "" {
		t.Fatalf("proxy HTML 403 misclassified: %+v / %+v", html403, html403.HubErr)
	}

	// 2) Proxy / location reasonCodes -> 502 proxy_error
	for _, code := range []string{"PROXY_UNREACHABLE", "RESTRICTED_NETWORK", "UNSUPPORTED_LOCATION", "UNKNOWN_LOCATION"} {
		cf := engine.ClassifyFailure(engine.FailureInput{
			Status: http.StatusForbidden,
			Body:   []byte(`{"error":{"message":"egress issue","details":[{"reason":"` + code + `"}]}}`),
		})
		if cf.HubErr.HTTPStatus != http.StatusBadGateway || cf.HubErr.Code != hubcore.CodeProxyError {
			t.Fatalf("%s expected 502 proxy_error, got %d %s", code, cf.HubErr.HTTPStatus, cf.HubErr.Code)
		}
		if cf.HubErr.RetryAfterSec <= 0 || cf.NextStatus != "" {
			t.Fatalf("%s expected Retry-After > 0 and unchanged account status, got ra=%d next=%q", code, cf.HubErr.RetryAfterSec, cf.NextStatus)
		}
	}

	// 3) Client version / unknown 403 -> 502 upstream_bad_gateway (Retry-After: 60)
	for _, code := range []string{"GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT", "UNSUPPORTED_CLIENT", "UNKNOWN", ""} {
		body := `{"error":{"message":"client check"}}`
		if code != "" {
			body = `{"error":{"message":"client check","details":[{"reasonCode":"` + code + `"}]}}`
		}
		cf := engine.ClassifyFailure(engine.FailureInput{
			Status:      http.StatusForbidden,
			ContentType: "application/json",
			Body:        []byte(body),
		})
		if cf.HubErr.HTTPStatus != http.StatusBadGateway || cf.HubErr.Code != hubcore.CodeUpstreamBadGateway || cf.HubErr.RetryAfterSec != 60 {
			t.Fatalf("code=%q expected 502 upstream_bad_gateway ra=60, got %+v", code, cf.HubErr)
		}
	}

	// 4) 11 confirmed ban reasonCodes -> 403 account_banned + appeal_url
	banCodes := []string{
		"TOS_VIOLATION",
		"PUP_ACCOUNT_RESTRICTED",
		"ACCOUNT_DISABLED",
		"SERVICE_DISABLED",
		"CONSUMER_SUSPENDED",
		"INELIGIBLE_ACCOUNT",
		"NON_USER_ACCOUNT",
		"RESTRICTED_AGE",
		"DASHER_USER",
		"RESTRICTED_DASHER_USER",
		"BYOID_USER",
	}
	for _, bc := range banCodes {
		cf := engine.ClassifyFailure(engine.FailureInput{
			Status: http.StatusForbidden,
			Body:   []byte(`{"error":{"message":"restricted","details":[{"reasonCode":"` + bc + `","metadata":{"appeal_url":"https://support.google.com/legal/troubleshooter/1114905"}}]}}`),
		})
		if cf.HubErr.HTTPStatus != http.StatusForbidden || cf.HubErr.Code != hubcore.CodeAccountBanned {
			t.Fatalf("%s expected 403 account_banned, got %d %s", bc, cf.HubErr.HTTPStatus, cf.HubErr.Code)
		}
		if cf.BanCode != bc || cf.AppealURL != "https://support.google.com/legal/troubleshooter/1114905" || cf.NextStatus != "error" {
			t.Fatalf("%s expected ban metadata persisted, got %+v", bc, cf)
		}
	}

	// 5) VALIDATION_REQUIRED -> 403 verification_required + sanitized https:// verify_url
	ver := engine.ClassifyFailure(engine.FailureInput{
		Status: http.StatusForbidden,
		Body:   []byte(`{"error":{"message":"Verify your account","details":[{"reason":"VALIDATION_REQUIRED","metadata":{"validation_url":"https://accounts.google.com/signin/continue?sarp=1\u0026scc=1"}}]}}`),
	})
	if ver.HubErr.HTTPStatus != http.StatusForbidden || ver.HubErr.Code != hubcore.CodeVerificationRequired {
		t.Fatalf("VALIDATION_REQUIRED misclassified: %+v", ver.HubErr)
	}
	if ver.VerifyURL != "https://accounts.google.com/signin/continue?sarp=1&scc=1" || ver.HubErr.VerifyURL != ver.VerifyURL {
		t.Fatalf("unexpected verify_url: %q", ver.VerifyURL)
	}

	// 6) Content safety 400 -> 400 content_policy_violation & IsClientFault=true
	cs := engine.ClassifyFailure(engine.FailureInput{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"The prompt was blocked by content safety filters (PROHIBITED_CONTENT)"}}`),
	})
	if cs.HubErr.HTTPStatus != http.StatusBadRequest || cs.HubErr.Code != hubcore.CodeContentPolicyViolation || !cs.IsClientFault {
		t.Fatalf("content safety 400 misclassified: %+v / %+v", cs, cs.HubErr)
	}

	// 7) 429 model_quota_exhausted echoes X-Antigravity-Hub-Upstream-Model verbatim
	mq := engine.ClassifyFailure(engine.FailureInput{
		Status:        http.StatusTooManyRequests,
		UpstreamModel: "gemini-2.5-pro-preview-custom",
		Body:          []byte(`{"error":{"message":"Quota exceeded for quota metric","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"quotaResetDelay":"42s"}}]}}`),
	})
	if mq.HubErr.HTTPStatus != http.StatusTooManyRequests || mq.HubErr.Code != hubcore.CodeModelQuotaExhausted {
		t.Fatalf("expected 429 model_quota_exhausted, got %+v", mq.HubErr)
	}
	if mq.HubErr.Model != "gemini-2.5-pro-preview-custom" || mq.HubErr.RetryAfterSec != 42 {
		t.Fatalf("expected verbatim upstreamModel & ra=42, got model=%q ra=%d", mq.HubErr.Model, mq.HubErr.RetryAfterSec)
	}
}

func TestFamilyGroupSameSecondResetAndPreFlightGate(t *testing.T) {
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	sharedReset := now.Add(5 * 24 * time.Hour).UTC().Truncate(time.Second)
	sharedUnix := sharedReset.Unix()

	peers := []engine.AccountPeer{
		{ID: 1, Email: "a@example.com", WeeklyResetUnix: sharedUnix},
		{ID: 2, Email: "b@example.com", WeeklyResetUnix: sharedUnix, BanCode: "TOS_VIOLATION"},
		{ID: 3, Email: "c@example.com", WeeklyResetUnix: sharedUnix + 1},
	}
	idx := engine.BuildWeeklyQuotaIndex(peers)

	fg1 := idx.FamilyGroupFor(1, sharedUnix)
	if fg1 == nil || !fg1.HasBannedPeer || fg1.Severity != "blocked" || len(fg1.PeerIDs) != 1 || fg1.PeerIDs[0] != 2 {
		t.Fatalf("expected blocked family group with peer #2, got %+v", fg1)
	}
	if fg3 := idx.FamilyGroupFor(3, sharedUnix+1); fg3 != nil {
		t.Fatalf("account #3 differs by 1 second and must not share family_group: %+v", fg3)
	}

	settings := engine.DefaultSettings("", "")
	acc1 := engine.AccountRecord{ID: 1, WeeklyResetUnix: sharedUnix}

	// Non-probe data plane call is blocked pre-flight with 429 account_quota_exhausted to prevent collateral ban.
	gateErr := engine.CheckPreFlightQuotaGate(acc1, "gemini-2.5-flash", "gemini-2.5-flash", false, settings, idx, now)
	if gateErr == nil || gateErr.HTTPStatus != http.StatusTooManyRequests || gateErr.Code != hubcore.CodeAccountQuotaExhausted {
		t.Fatalf("expected 429 account_quota_exhausted pre-flight block, got %+v", gateErr)
	}

	// Probe call (IsProbe=true) is NEVER blocked by pre-flight quota gate!
	if probeErr := engine.CheckPreFlightQuotaGate(acc1, "gemini-2.5-flash", "gemini-2.5-flash", true, settings, idx, now); probeErr != nil {
		t.Fatalf("IsProbe=true must bypass pre-flight gate, got %+v", probeErr)
	}
}

func TestEgressSubnet24AndASNClassification(t *testing.T) {
	peers := []engine.AccountPeer{
		{ID: 1, EgressJSON: `{"ip":"198.51.100.11","checked_at":"2026-12-29T14:00:00Z"}`},
		{ID: 2, BanCode: "TOS_VIOLATION", EgressJSON: `{"ip":"198.51.100.25","checked_at":"2026-12-29T14:00:00Z"}`},
	}
	idx := engine.BuildEgressPeerIndex(peers)
	settings := engine.DefaultSettings("", "")

	rep := engine.EvaluateEgressReport(engine.EgressReport{
		IP:      "198.51.100.25",
		Country: "US",
		Org:     "AS14061 DigitalOcean, LLC",
	}, "socks5h://u:p@198.51.100.25:1080", 3, idx, settings)

	if rep.ASNKind != "idc" || rep.ASNRisk != "high" {
		t.Fatalf("expected idc/high for DigitalOcean, got %s/%s", rep.ASNKind, rep.ASNRisk)
	}
	if rep.Subnet24 != "198.51.100.0/24" || len(rep.SubnetPeers) != 2 || rep.SubnetPeers[0] != 1 || rep.SubnetPeers[1] != 2 {
		t.Fatalf("expected subnet_peers=[1,2], got %s %v", rep.Subnet24, rep.SubnetPeers)
	}
	if rep.TaintedBy != "#2 (TOS_VIOLATION)" || rep.Verdict != "warn" {
		t.Fatalf("expected tainted_by=#2 (TOS_VIOLATION) verdict=warn, got tainted=%q verdict=%q", rep.TaintedBy, rep.Verdict)
	}

	settings.BlockDatacenterASN = true
	blocked := engine.EvaluateEgressReport(rep, "", 3, idx, settings)
	if blocked.Verdict != "blocked" {
		t.Fatalf("expected blocked verdict when BlockDatacenterASN=true, got %q", blocked.Verdict)
	}
}

func TestCodeBlockProtectedSanitizationAndStreamIdentityStripper(t *testing.T) {
	settings := engine.DefaultSettings("", "")
	codeSample := "```http\nx-anthropic-billing-header: keep-me-inside-code\n<identity>You are Antigravity</identity>\n```"
	rawReq := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []any{map[string]any{
				"text": "x-anthropic-billing-header: drop-me\nYou are Claude Code, Anthropic's official CLI for Claude.\n" + codeSample,
			}},
		},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Hello"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "ls", "args": map[string]any{}}}}},
		},
	}

	prep := engine.PrepareUpstreamRequest(rawReq, "gemini-2.5-pro", settings, false, 1)
	sysText := prep["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(sysText, "drop-me") {
		t.Fatalf("billing header outside code block should be stripped: %s", sysText)
	}
	if !strings.Contains(sysText, "keep-me-inside-code") {
		t.Fatalf("billing header inside fenced code block must be preserved: %s", sysText)
	}
	modelParts := prep["contents"].([]any)[1].(map[string]any)["parts"].([]any)
	if sig, _ := modelParts[0].(map[string]any)["thoughtSignature"].(string); sig != engine.DummyThoughtSignature {
		t.Fatalf("expected missing thoughtSignature filled with %q, got %q", engine.DummyThoughtSignature, sig)
	}

	// StreamTextSanitizer strips <identity>...</identity> across chunk boundaries while keeping ```...``` intact.
	san := &engine.StreamTextSanitizer{}
	chunks := []string{
		"<iden",
		"tity>You are Antigravity</identity>\nReal answer: ```xml\n<iden",
		"tity>kept in code</identity>\n``` done!",
	}
	var out strings.Builder
	for _, ch := range chunks {
		out.WriteString(san.Feed(ch))
	}
	out.WriteString(san.Flush())
	got := out.String()
	if strings.Contains(got, "You are Antigravity") || !strings.Contains(got, "<identity>kept in code</identity>") {
		t.Fatalf("unexpected stream sanitizer output: %q", got)
	}
}

func TestParseAndValidateSettingsIgnoresUnknownFields(t *testing.T) {
	base := engine.DefaultSettings("", "")
	if base.SessionIdleTimeoutSec != 900 || base.SessionRecycleTurns != 250 || base.MaxActiveSessions != 0 || base.GzipRequestMinBytes != 0 || base.MinRemainingFraction != 0 {
		t.Fatalf("unexpected DefaultSettings defaults: %+v", base)
	}

	// Explicit 0s on session_idle_timeout_sec, session_recycle_turns, max_active_sessions, gzip_request_min_bytes,
	// and min_remaining_fraction must be preserved verbatim (0 = unlimited / disabled), and unknown fields ignored.
	parsed, _, err := engine.ParseAndValidateSettings(base, []byte(`{
		"utls_profile":"chrome",
		"gzip_request_min_bytes":0,
		"max_active_sessions":0,
		"session_idle_timeout_sec":0,
		"session_recycle_turns":0,
		"min_remaining_fraction":0,
		"unknown_future_ui_field":123
	}`), false)
	if err != nil {
		t.Fatalf("ParseAndValidateSettings failed on explicit zeros & unknown field: %v", err)
	}
	if parsed.UTLSProfile != "chrome" || parsed.SessionIdleTimeoutSec != 0 || parsed.SessionRecycleTurns != 0 || parsed.MaxActiveSessions != 0 || parsed.GzipRequestMinBytes != 0 {
		t.Fatalf("expected explicit 0 values preserved, got %+v", parsed)
	}

	// Upper/lower boundary successes: 128MiB gzip, 10000 max_active_sessions, 60..86400 idle, 20..100000 turns, 1.0 min_remaining_fraction.
	edgeOK, _, err := engine.ParseAndValidateSettings(base, []byte(`{
		"gzip_request_min_bytes":134217728,
		"max_active_sessions":10000,
		"session_idle_timeout_sec":60,
		"session_recycle_turns":20,
		"min_remaining_fraction":1
	}`), false)
	if err != nil || edgeOK.GzipRequestMinBytes != 134217728 || edgeOK.MaxActiveSessions != 10000 || edgeOK.SessionIdleTimeoutSec != 60 || edgeOK.SessionRecycleTurns != 20 || edgeOK.MinRemainingFraction != 1 {
		t.Fatalf("boundary valid values rejected: err=%v parsed=%+v", err, edgeOK)
	}
	edgeHighOK, _, err := engine.ParseAndValidateSettings(base, []byte(`{
		"session_idle_timeout_sec":86400,
		"session_recycle_turns":100000
	}`), false)
	if err != nil || edgeHighOK.SessionIdleTimeoutSec != 86400 || edgeHighOK.SessionRecycleTurns != 100000 {
		t.Fatalf("upper boundary valid values rejected: err=%v parsed=%+v", err, edgeHighOK)
	}

	// Out-of-range values must fail validation cleanly.
	invalidPayloads := []string{
		`{"gzip_request_min_bytes":-1}`,
		`{"gzip_request_min_bytes":134217729}`,
		`{"max_active_sessions":-1}`,
		`{"max_active_sessions":10001}`,
		`{"session_idle_timeout_sec":59}`,
		`{"session_idle_timeout_sec":86401}`,
		`{"session_idle_timeout_sec":-1}`,
		`{"session_recycle_turns":19}`,
		`{"session_recycle_turns":100001}`,
		`{"session_recycle_turns":-1}`,
		`{"min_remaining_fraction":-0.01}`,
		`{"min_remaining_fraction":1.01}`,
	}
	for _, bad := range invalidPayloads {
		if _, _, bErr := engine.ParseAndValidateSettings(base, []byte(bad), false); bErr == nil {
			t.Fatalf("expected validation error for out-of-range payload %s", bad)
		}
	}

	var m map[string]any
	b, _ := json.Marshal(parsed)
	_ = json.Unmarshal(b, &m)
	if len(m) != 25 {
		t.Fatalf("expected 25 HubSettings JSON fields, got %d", len(m))
	}
}
