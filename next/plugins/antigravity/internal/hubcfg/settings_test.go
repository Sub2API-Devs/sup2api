package hubcfg

import (
	"math"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestParseAndValidateRemoteSettingsAlignedWithHubEngine(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantOK    bool
		wantField string
		check     func(t *testing.T, s RemoteSettings)
	}{
		{
			name:   "defaults on empty object",
			raw:    `{}`,
			wantOK: true,
			check: func(t *testing.T, s RemoteSettings) {
				if s.ClientPersona != "cli" || s.UTLSProfile != "golang" || s.UpstreamEngine != "auto" {
					t.Fatalf("unexpected defaults: %+v", s)
				}
			},
		},
		{
			name:   "valid non-default enums and upper bounds",
			raw:    `{"upstream_engine":"acp","client_persona":"hub","utls_profile":"randomized","max_active_sessions":10000,"gzip_request_min_bytes":134217728,"session_idle_timeout_sec":60,"session_recycle_turns":20,"min_remaining_fraction":1}`,
			wantOK: true,
			check: func(t *testing.T, s RemoteSettings) {
				if s.UpstreamEngine != "acp" || s.ClientPersona != "hub" || s.UTLSProfile != "randomized" {
					t.Fatalf("enums = %+v", s)
				}
				if s.MaxActiveSessions != 10000 || s.GzipRequestMinBytes != 134217728 ||
					s.SessionIdleTimeoutSec != 60 || s.SessionRecycleTurns != 20 || s.MinRemainingFraction != 1 {
					t.Fatalf("numbers = %+v", s)
				}
			},
		},
		{
			name:   "zero disables idle timeout and recycle turns",
			raw:    `{"session_idle_timeout_sec":0,"session_recycle_turns":0,"max_active_sessions":0,"gzip_request_min_bytes":0,"min_remaining_fraction":0}`,
			wantOK: true,
		},
		{
			name:   "max session_idle_timeout_sec 86400 and session_recycle_turns 100000",
			raw:    `{"session_idle_timeout_sec":86400,"session_recycle_turns":100000}`,
			wantOK: true,
		},
		{
			name:   "canonicalizes hub enum aliases",
			raw:    `{"upstream_engine":"v1internal","utls_profile":"random"}`,
			wantOK: true,
			check: func(t *testing.T, s RemoteSettings) {
				if s.UpstreamEngine != "utls" || s.UTLSProfile != "randomized" {
					t.Fatalf("aliases not normalized: %+v", s)
				}
			},
		},
		{
			name:      "rejects legacy client_persona ide",
			raw:       `{"client_persona":"ide"}`,
			wantOK:    false,
			wantField: "client_persona",
		},
		{
			name:      "rejects legacy utls_profile firefox",
			raw:       `{"utls_profile":"firefox"}`,
			wantOK:    false,
			wantField: "utls_profile",
		},
		{
			name:      "rejects legacy utls_profile safari",
			raw:       `{"utls_profile":"safari"}`,
			wantOK:    false,
			wantField: "utls_profile",
		},
		{
			name:      "rejects invalid upstream_engine",
			raw:       `{"upstream_engine":"unknown"}`,
			wantOK:    false,
			wantField: "upstream_engine",
		},
		{
			name:      "rejects session_idle_timeout_sec 1..59 gap (1)",
			raw:       `{"session_idle_timeout_sec":1}`,
			wantOK:    false,
			wantField: "session_idle_timeout_sec",
		},
		{
			name:      "rejects session_idle_timeout_sec 1..59 gap (59)",
			raw:       `{"session_idle_timeout_sec":59}`,
			wantOK:    false,
			wantField: "session_idle_timeout_sec",
		},
		{
			name:      "rejects session_idle_timeout_sec > 86400",
			raw:       `{"session_idle_timeout_sec":86401}`,
			wantOK:    false,
			wantField: "session_idle_timeout_sec",
		},
		{
			name:      "rejects session_idle_timeout_sec negative",
			raw:       `{"session_idle_timeout_sec":-1}`,
			wantOK:    false,
			wantField: "session_idle_timeout_sec",
		},
		{
			name:      "rejects session_recycle_turns 1..19 gap (1)",
			raw:       `{"session_recycle_turns":1}`,
			wantOK:    false,
			wantField: "session_recycle_turns",
		},
		{
			name:      "rejects session_recycle_turns 1..19 gap (19)",
			raw:       `{"session_recycle_turns":19}`,
			wantOK:    false,
			wantField: "session_recycle_turns",
		},
		{
			name:      "rejects session_recycle_turns > 100000",
			raw:       `{"session_recycle_turns":100001}`,
			wantOK:    false,
			wantField: "session_recycle_turns",
		},
		{
			name:      "rejects max_active_sessions > 10000",
			raw:       `{"max_active_sessions":10001}`,
			wantOK:    false,
			wantField: "max_active_sessions",
		},
		{
			name:      "rejects gzip_request_min_bytes > 134217728",
			raw:       `{"gzip_request_min_bytes":134217729}`,
			wantOK:    false,
			wantField: "gzip_request_min_bytes",
		},
		{
			name:      "rejects min_remaining_fraction > 1",
			raw:       `{"min_remaining_fraction":1.01}`,
			wantOK:    false,
			wantField: "min_remaining_fraction",
		},
		{
			name:      "rejects min_remaining_fraction < 0",
			raw:       `{"min_remaining_fraction":-0.01}`,
			wantOK:    false,
			wantField: "min_remaining_fraction",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseAndValidateRemoteSettings([]byte(tc.raw))
			if tc.wantOK {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if tc.check != nil {
					tc.check(t, got)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.raw, got)
			}
			fe, ok := pluginsdk.AsFieldErrors(err)
			if !ok || len(fe) == 0 {
				t.Fatalf("expected FieldErrors, got %v", err)
			}
			if fe[0].Field != tc.wantField {
				t.Fatalf("field = %q, want %q (err=%v)", fe[0].Field, tc.wantField, err)
			}
			if !strings.Contains(fe[0].Message, " / ") {
				t.Fatalf("expected bilingual error message, got %q", fe[0].Message)
			}
		})
	}
}

func TestValidateRemoteNumbersRejectsNaNAndInfAndParseHubDataNormalizesAliases(t *testing.T) {
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		s := DefaultRemoteSettings()
		s.MinRemainingFraction = bad
		fc := validateRemoteNumbers(nil, s)
		if len(fc) != 1 || fc[0].Field != "min_remaining_fraction" {
			t.Fatalf("validateRemoteNumbers(%v) = %+v, want min_remaining_fraction error", bad, fc)
		}
	}

	parsed := ParseRemoteSettingsFromHubData(gjson.Parse(`{"client_persona":" HUB ","utls_profile":"chrome_auto","upstream_engine":"HTTP"}`))
	if parsed.ClientPersona != "hub" || parsed.UTLSProfile != "chrome" || parsed.UpstreamEngine != "utls" {
		t.Fatalf("ParseRemoteSettingsFromHubData = %+v", parsed)
	}
}
