package engine_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestClassifyFailureEdges(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		in     engine.FailureInput
		status int
		code   string
		retry  int
		next   string
		ban    string
	}{
		"400 that quotes a ban code": {
			in:     engine.FailureInput{Status: 400, Body: []byte(`{"error":{"message":"Invalid value: PUP_ACCOUNT_RESTRICTED, account restrictions for Prohibited Use Policy"}}`)},
			status: 400, code: hubcore.CodeInvalidRequest,
		},
		"400 with a ban reason": {
			in:     engine.FailureInput{Status: 400, Body: []byte(`{"error":{"message":"no","details":[{"reason":"PUP_ACCOUNT_RESTRICTED"}]}}`)},
			status: 403, code: hubcore.CodeAccountBanned, next: "error", ban: "PUP_ACCOUNT_RESTRICTED",
		},
		"HTML 403 naming a ban code": {
			in:     engine.FailureInput{Status: 403, ContentType: "text/html", Body: []byte(`<html>ACCOUNT_DISABLED by proxy</html>`)},
			status: 502, code: hubcore.CodeProxyError, retry: 60,
		},
		"JSON challenge naming a ban code": {
			in:     engine.FailureInput{Status: 403, ContentType: "application/json", Headers: http.Header{"Cf-Mitigated": {"challenge"}}, Body: []byte(`{"error":{"details":[{"reason":"ACCOUNT_DISABLED"}]}}`)},
			status: 502, code: hubcore.CodeProxyError, retry: 60,
		},
		"400 for the location": {
			in:     engine.FailureInput{Status: 400, Body: []byte(`{"error":{"message":"User location is not supported for the API use."}}`)},
			status: 502, code: hubcore.CodeProxyError, retry: 1800,
		},
		"API not enabled": {
			in:     engine.FailureInput{Status: 403, Body: []byte(`{"error":{"message":"Cloud Code API has not been used in project 1 before","details":[{"reason":"SERVICE_DISABLED"}]}}`)},
			status: 502, code: hubcore.CodeUpstreamBadGateway, retry: 60,
		},
		"compound wait": {
			in:     engine.FailureInput{Status: 429, Now: now, Body: []byte(`{"error":{"message":"q","details":[{"reason":"RATE_LIMIT_EXCEEDED","metadata":{"quotaResetDelay":"1h2m3s"}}]}}`)},
			status: 429, code: hubcore.CodeModelQuotaExhausted, retry: 3723,
		},
		"reset time": {
			in:     engine.FailureInput{Status: 429, Now: now, Body: []byte(`{"error":{"message":"q","details":[{"metadata":{"quotaResetTimeStamp":"2026-12-29T13:00:00Z"}}]}}`)},
			status: 429, code: hubcore.CodeModelQuotaExhausted, retry: 3600,
		},
		"no capacity": {
			in:     engine.FailureInput{Status: 429, Now: now, Body: []byte(`{"error":{"message":"No capacity available","details":[{"reason":"MODEL_CAPACITY_EXHAUSTED"},{"retryDelay":"9s"}]}}`)},
			status: 429, code: hubcore.CodeRateLimited, retry: 9, next: "rate_limited",
		},
		"other 4xx": {
			in:     engine.FailureInput{Status: 404, Body: []byte(`{"error":{"message":"model not found"}}`)},
			status: 404, code: hubcore.CodeInvalidRequest,
		},
	} {
		cf := engine.ClassifyFailure(tc.in)
		he := cf.HubErr
		if he.HTTPStatus != tc.status || he.Code != tc.code || he.RetryAfterSec != tc.retry || cf.NextStatus != tc.next || cf.BanCode != tc.ban {
			t.Errorf("%s: %d %s retry %d next %q ban %q, want %+v", name, he.HTTPStatus, he.Code, he.RetryAfterSec, cf.NextStatus, cf.BanCode, tc)
		}
	}
}

func TestClassifyFailureAppealAndCharacters(t *testing.T) {
	tos := engine.ClassifyFailure(engine.FailureInput{Status: 403, ExplicitReason: "TOS_VIOLATION"})
	if tos.AppealURL != "https://forms.gle/hGzM9MEUv2azZsrb9" {
		t.Errorf("TOS_VIOLATION without a link has appeal_url %q", tos.AppealURL)
	}
	explicit := engine.ClassifyFailure(engine.FailureInput{Status: 403, ExplicitReason: "TOS_VIOLATION", ExplicitAppeal: "https://example.com/appeal"})
	if explicit.AppealURL != "https://example.com/appeal" {
		t.Errorf("explicit appeal_url is lost: %q", explicit.AppealURL)
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "a" + strings.Repeat("封", 400)}})
	long := engine.ClassifyFailure(engine.FailureInput{Status: http.StatusBadGateway, Body: body})
	if !utf8.ValidString(long.HubErr.Message) || len(long.HubErr.Message) > 300 {
		t.Errorf("message of %d bytes, valid UTF-8 %v", len(long.HubErr.Message), utf8.ValidString(long.HubErr.Message))
	}
}

func TestQuotaGateKeepsFamiliesApart(t *testing.T) {
	now := time.Now()
	reset := now.Add(3 * time.Hour).UTC().Format(time.RFC3339)
	settings := engine.DefaultSettings("", "")
	settings.QuotaGateEnabled = true
	acc := engine.AccountRecord{ID: 1, QuotaJSON: `{"fetched_at":"` + now.UTC().Format(time.RFC3339) + `",
		"windows":[{"key":"5h","used_percent":100,"resets_at":"` + reset + `"}],
		"models":[{"model":"claude-sonnet-4-5","used_percent":10,"resets_at":"` + reset + `"},{"model":"gemini-2.5-flash","used_percent":20,"resets_at":"` + reset + `"}]}`}
	for model, wantCode := range map[string]string{
		"claude-sonnet-4-5": "",
		"claude-opus-4-5":   "",
		"gemini-2.5-flash":  "",
		"gemini-3-pro":      hubcore.CodeModelQuotaExhausted,
	} {
		code := ""
		if err := engine.CheckPreFlightQuotaGate(acc, model, model, false, settings, engine.BuildWeeklyQuotaIndex(nil), now); err != nil {
			code = err.Code
		}
		if code != wantCode {
			t.Errorf("%s: gate says %q, want %q", model, code, wantCode)
		}
	}
}
