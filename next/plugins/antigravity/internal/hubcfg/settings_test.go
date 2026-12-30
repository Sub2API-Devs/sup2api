package hubcfg

import (
	"encoding/json"
	"maps"
	"math"
	"reflect"
	"slices"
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
				want := RemoteSettings{
					AgyBin:                 "/usr/local/bin/agy",
					SessionIdleTimeoutSec:  900,
					SessionRecycleTurns:    250,
					HighRiskProxyHosts:     []string{"isp.decodo.com", "accel.ipflygates.com"},
					QuotaGateEnabled:       true,
					BlockBannedFamilyGroup: true,
					NormalizeRequests:      true,
					StripBillingHeaders:    true,
				}
				if !reflect.DeepEqual(s, want) {
					t.Fatalf("defaults = %+v, want %+v", s, want)
				}
			},
		},
		{
			name:   "valid bounds",
			raw:    `{"max_active_sessions":10000,"session_idle_timeout_sec":60,"session_recycle_turns":20,"min_remaining_fraction":1}`,
			wantOK: true,
			check: func(t *testing.T, s RemoteSettings) {
				if s.MaxActiveSessions != 10000 ||
					s.SessionIdleTimeoutSec != 60 || s.SessionRecycleTurns != 20 || s.MinRemainingFraction != 1 {
					t.Fatalf("numbers = %+v", s)
				}
			},
		},
		{
			name:   "zero disables idle timeout and recycle turns",
			raw:    `{"session_idle_timeout_sec":0,"session_recycle_turns":0,"max_active_sessions":0,"min_remaining_fraction":0}`,
			wantOK: true,
		},
		{
			name:   "max session_idle_timeout_sec 86400 and session_recycle_turns 100000",
			raw:    `{"session_idle_timeout_sec":86400,"session_recycle_turns":100000}`,
			wantOK: true,
		},
		{
			name:   "cleans the proxy host list",
			raw:    `{"high_risk_proxy_hosts":[" ISP.example ","isp.example",""]}`,
			wantOK: true,
			check: func(t *testing.T, s RemoteSettings) {
				if !slices.Equal(s.HighRiskProxyHosts, []string{"isp.example"}) {
					t.Fatalf("hosts = %q", s.HighRiskProxyHosts)
				}
			},
		},
		{
			name:      "rejects a proxy host with a space",
			raw:       `{"high_risk_proxy_hosts":["bad host.test"]}`,
			wantOK:    false,
			wantField: "high_risk_proxy_hosts",
		},
		{
			name:      "rejects control characters in agy_bin",
			raw:       `{"agy_bin":"/usr/bin/\u0007agy"}`,
			wantOK:    false,
			wantField: "agy_bin",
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

func TestValidateRemoteNumbersRejectsNaNAndInf(t *testing.T) {
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		s := DefaultRemoteSettings()
		s.MinRemainingFraction = bad
		fc := validateRemoteNumbers(nil, s)
		if len(fc) != 1 || fc[0].Field != "min_remaining_fraction" {
			t.Fatalf("validateRemoteNumbers(%v) = %+v, want min_remaining_fraction error", bad, fc)
		}
	}
}

// The settings are a contract with antigravity-hub: exactly these fields.
func TestRemoteSettingsFields(t *testing.T) {
	raw, err := json.Marshal(DefaultRemoteSettings())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"agy_bin", "block_banned_family_group", "block_datacenter_asn", "block_same_subnet24", "block_shared_egress",
		"block_tainted_ip", "high_risk_proxy_hosts", "max_active_sessions", "min_remaining_fraction", "normalize_requests",
		"quota_gate_enabled", "require_proxy", "session_idle_timeout_sec", "session_recycle_turns", "strip_billing_headers",
	}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Fatalf("fields = %q, want %q", got, want)
	}
}

func TestHasHubSettingsFields(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"agy_bin":"/usr/local/bin/agy"}`: true,
		`{"session_idle_timeout_sec":0}`:   true,
		`{"quota_gate_enabled":false}`:     true,
		`{"require_proxy":false}`:          true,
		`{"status":"ok"}`:                  false,
		`{}`:                               false,
		`[]`:                               false,
		`"agy_bin"`:                        false,
	} {
		if got := HasHubSettingsFields(gjson.Parse(raw)); got != want {
			t.Errorf("HasHubSettingsFields(%s) = %v, want %v", raw, got, want)
		}
	}
}
