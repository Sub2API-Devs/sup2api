package acp

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func logDir(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gw"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acpLogPath(dir), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLogClassification(t *testing.T) {
	const failed = "E1229 10:00:00.123456 77 planner.go:42] Run: attempt 1 failed ("
	for _, tc := range []struct {
		line   string
		status int
		code   string
		retry  int
	}{
		{failed + `PermissionDenied: HTTP 403 {"reason":"SOMETHING_NEW"})`, 502, "UNKNOWN", 0},
		{failed + `PermissionDenied: HTTP 403 {"reason":"UNKNOWN"})`, 502, "UNKNOWN", 0},
		{failed + `HTTP 403: this feature is disabled)`, 502, "UNKNOWN", 0},
		{failed + `HTTP 403: You do not have a valid license (#3501))`, 403, "INELIGIBLE_ACCOUNT", 0},
		{failed + `HTTP 403: User location is not supported)`, 403, "UNSUPPORTED_LOCATION", 0},
		{failed + `HTTP 403: Verify your account to continue)`, 403, "VALIDATION_REQUIRED", 0},
		{failed + `HTTP 403: blocked due to the account restrictions for Prohibited Use Policy (PUP) violations)`, 403, "PUP_ACCOUNT_RESTRICTED", 0},
		{failed + `HTTP 401 Unauthenticated: token expired)`, 401, "AUTH_EXPIRED", 0},
		{failed + `HTTP 400: blocked by content safety filters)`, 400, "", 0},
		{`Run: attempt 2 failed (HTTP 429 RESOURCE_EXHAUSTED: Individual quota reached. Resets in 4h32m10s)`, 429, "ACCOUNT_QUOTA_EXHAUSTED", 4*3600 + 32*60 + 10 + 5},
		{`Run: attempt 2 failed (HTTP 429: Individual quota reached)`, 429, "ACCOUNT_QUOTA_EXHAUSTED", 1800},
		{`Run: attempt 2 failed (HTTP 429: exhausted your capacity on this model. Your quota will reset after 1h2m3s.)`, 429, "RATE_LIMIT_EXCEEDED", 3600 + 120 + 3 + 5},
		{`Run: attempt 12 failed (HTTP 429: MODEL_CAPACITY_EXHAUSTED)`, 429, "", 30},
		{`Run: attempt 2 failed (HTTP 429: {"quotaResetDelay":"90.5s"})`, 429, "RATE_LIMIT_EXCEEDED", 95},
	} {
		got := InspectLogDelta(logDir(t, "I1229 agent home=/secret/path started", tc.line), 0)
		if got == nil || got.Status != tc.status || got.ReasonCode != tc.code || got.RetryAfterSec != tc.retry || got.AuthRevoked {
			t.Errorf("%s\n  got %+v", tc.line, got)
			continue
		}
		if strings.Contains(got.Message, "/secret/path") || strings.Contains(got.Message, "planner.go") {
			t.Errorf("internal log content leaked: %q", got.Message)
		}
	}
	for _, code := range reasonCodes[:len(reasonCodes)-1] {
		got := InspectLogDelta(logDir(t, failed+`PermissionDenied: HTTP 403 {"reason":"`+code+`"})`), 0)
		if got == nil || got.ReasonCode != code {
			t.Errorf("%s: got %+v", code, got)
		}
	}
	for _, line := range []string{
		`I1229 model answered: Request is blocked due to the account restrictions`,
		`I1229 took 403 tokens`,
		`Run: attempt 1 failed (HTTP 429 RESOURCE_EXHAUSTED), retrying in 2s`,
		`Run: attempt 1 failed (HTTP 503), retrying in 2s`,
	} {
		if got := InspectLogDelta(logDir(t, line), 0); got != nil {
			t.Errorf("%s: unexpected verdict %+v", line, got)
		}
	}
	revoked := InspectLogDelta(logDir(t, `token refresh: oauth2: "invalid_grant" "Bad Request"`), 0)
	if revoked == nil || revoked.Status != 401 || !revoked.AuthRevoked {
		t.Errorf("invalid_grant: got %+v", revoked)
	}
}

func TestEscapedURLsKeepTheirParameters(t *testing.T) {
	dir := logDir(t, `Run: attempt 1 failed (HTTP 403 {\"reason\":\"VALIDATION_REQUIRED\",\"url\":\"https://accounts.google.com/v3/x?a\u003d1\u0026b\u003d2\"})`)
	if got := InspectLogDelta(dir, 0); got == nil || got.VerifyURL != "https://accounts.google.com/v3/x?a=1&b=2" {
		t.Errorf("verify URL: %+v", got)
	}
	if got := ExtractVerifyURLFromLog(dir, "", 0); got != "https://accounts.google.com/v3/x?a=1&b=2" {
		t.Errorf("ExtractVerifyURLFromLog: %q", got)
	}
	dir = logDir(t, `Run: attempt 1 failed (HTTP 403 TOS_VIOLATION, appeal at https://support.google.com/accounts?p\u003ddisabled\u0026hl=en.)`)
	if got := InspectLogDelta(dir, 0); got == nil || got.AppealURL != "https://support.google.com/accounts?p=disabled&hl=en" {
		t.Errorf("appeal URL: %+v", got)
	}
}

func TestTextClassification(t *testing.T) {
	for msg, want := range map[string]ACPError{
		"rpc error: code = InvalidArgument desc = invalid argument: contents": {Status: 400},
		"Bad Request": {Status: 400},
		"oauth2: \"invalid_grant\" \"Bad Request\"": {Status: 401, ReasonCode: "AUTH_EXPIRED", AuthRevoked: true},
		"Unauthenticated: access token expired":     {Status: 401, ReasonCode: "AUTH_EXPIRED"},
		"PermissionDenied: nope":                    {Status: 502, ReasonCode: "UNKNOWN"},
		"The model is overloaded":                   {Status: 429, RetryAfterSec: 30},
		"quota exceeded, resets in 2 hours":         {Status: 429, ReasonCode: "RATE_LIMIT_EXCEEDED", RetryAfterSec: 7205},
		"model not found":                           {Status: 404},
		"HTTP 429":                                  {Status: 429, RetryAfterSec: 30},
		`{"error":{"code":429}}`:                    {Status: 429, RetryAfterSec: 30},
		"too many requests (code 429)":              {Status: 429, RetryAfterSec: 30},
		// The 429 of a port is no status.
		`Post "https://localhost:42991/token": proxyconnect tcp: dial tcp 127.0.0.1:1: connect: connection refused`:           {Status: 502, ReasonCode: "PROXY_UNREACHABLE", RetryAfterSec: 120},
		`Post "https://oauth2.googleapis.com/token": proxyconnect tcp: dial tcp 127.0.0.1:14290: connect: connection refused`: {Status: 502, ReasonCode: "PROXY_UNREACHABLE", RetryAfterSec: 120},
		`Post "https://oauth2.googleapis.com/token": proxyconnect tcp: dial tcp 127.0.0.1:42900: connect: connection refused`: {Status: 502, ReasonCode: "PROXY_UNREACHABLE", RetryAfterSec: 120},
	} {
		got := ClassifyACPTextError(msg, "", 0)
		if got.Status != want.Status || got.ReasonCode != want.ReasonCode || got.AuthRevoked != want.AuthRevoked || got.RetryAfterSec != want.RetryAfterSec {
			t.Errorf("%s: got %+v", msg, got)
		}
	}
}

func TestSoftErrorNeedsMatchingEvidence(t *testing.T) {
	const denied = `Run: attempt 1 failed (PermissionDenied: HTTP 403)`
	for _, tc := range []struct {
		text, log string
		status    int
		code      string
	}{
		{"Verification Required", "", 0, ""},
		{"Verification Required", denied, 403, "VALIDATION_REQUIRED"},
		{"Request is blocked due to the account restrictions", denied, 403, "PUP_ACCOUNT_RESTRICTED"},
		{"Verification Required", `Run: attempt 2 failed (HTTP 429)`, 0, ""},
		{"⚠ Note: this is a normal answer", `Run: attempt 1 failed (HTTP 429), retrying`, 0, ""},
		{"⚠ API error (attempt 1): too many requests", `Run: attempt 1 failed (HTTP 429), retrying`, 429, ""},
		{"⚠ API error (attempt 8): internal", `Run: attempt 8 failed (HTTP 500)`, 502, ""},
		{"V", `Run: attempt 2 failed (HTTP 429)`, 0, ""},
		{"The prompt could not be submitted because it contains sensitive words.", "", 400, ""},
		{"I explain: Verification Required means...", denied, 0, ""},
	} {
		got := DetectSoftError(tc.text, logDir(t, tc.log), 0)
		if tc.status == 0 {
			if got != nil {
				t.Errorf("%q with log %q: unexpected %+v", tc.text, tc.log, got)
			}
		} else if got == nil || got.Status != tc.status || got.ReasonCode != tc.code {
			t.Errorf("%q with log %q: got %+v", tc.text, tc.log, got)
		}
	}
}

// Sessions of one account share acp.log: a line counts for a turn only when it names its session, even if the turn
// that wrote it has ended by the time the other one looks.
func TestLogLinesOfConcurrentTurnsAreNotMixedUp(t *testing.T) {
	t.Parallel()
	p := newFakePool(t, PoolConfig{})
	const denied = `Run: attempt 1 failed (HTTP 403 TOS_VIOLATION)`
	var wg sync.WaitGroup
	wg.Go(func() {
		if text, _, err := p.run(p.input("MODE:slow 0.8")); err != nil || text != "begin end" {
			t.Errorf("healthy turn: %q %v", text, err)
		}
	})
	waitFor(t, "the healthy turn", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.workers[1] != nil && p.workers[1].inFlight.Load() == 1
	})
	_, _, err := p.run(p.input("MODE:logfail " + denied))
	wantACPError(t, err, 502, "")
	_, _, err = p.run(p.input("MODE:logfail session=$SID " + denied))
	wantACPError(t, err, 403, "TOS_VIOLATION")
	wg.Wait()

	slot := &accountSlot{}
	first, second := &worker{slot: slot, home: &AccountHome{HomeDir: logDir(t, "start")}}, &worker{slot: slot}
	first.lease()
	scope := first.logScope("sess_first")
	second.lease()
	if err := os.WriteFile(acpLogPath(scope.dir), []byte("start\n"+denied+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slot.active.Add(-1)
	if got := scope.failure(); got != nil {
		t.Fatalf("a finished neighbor's error was attributed to this turn: %+v", got)
	}
}

func TestClipTextKeepsUTF8Valid(t *testing.T) {
	for limit := range 12 {
		if got := clipText("a汉字é⚠", limit); !utf8.ValidString(got) || len(got) > limit {
			t.Errorf("limit %d: %q", limit, got)
		}
	}
	if got := clipText("ok\xff", 10); got != "ok" {
		t.Errorf("invalid input survived: %q", got)
	}
}

func TestLogScanSkipsOrdinaryLinesCheaply(t *testing.T) {
	dir := logDir(t, strings.Repeat("I1229 nothing to see here\n", 200_000))
	start := time.Now()
	InspectLogDelta(dir, 0)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("scanning a large log took %s", d)
	}
}
