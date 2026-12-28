package codex

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// The hub judges the tier from the seed before it dials the upstream, so a value
// it would refuse must not get lost on the way.
func TestWSInitSeedKeepsServiceTier(t *testing.T) {
	seedOf := func(t *testing.T, model, tier string) gjson.Result {
		t.Helper()
		body := `{"type":"response.create","input":"hi"}`
		if tier != "" {
			body = fmt.Sprintf(`{"type":"response.create","input":"hi","service_tier":%s}`, tier)
		}
		raw, err := base64.RawURLEncoding.DecodeString(encodeWSInitHeader([]byte(body), gjson.Parse(body), model))
		if err != nil || len(raw) > maxWSSeedJSONBytes || !gjson.ValidBytes(raw) {
			t.Fatalf("seed of tier %.40s: %d bytes, err %v: %s", tier, len(raw), err, raw)
		}
		return gjson.GetBytes(raw, "service_tier")
	}
	long := strings.Repeat("9", 4000)
	for _, model := range []string{
		"gpt-6-sol",
		strings.Repeat("\"\x01\x02\\", 1024), // only the last-resort seed fits
	} {
		for _, tc := range []struct{ tier, want string }{
			{"", ""},
			{"null", ""},
			{`""`, ""},
			{`" ultrafast "`, `"ultrafast"`},
			{"5", "5"},
			{"false", "false"},
			{"true", "true"},
			{long, "0"},
			{`["fast"]`, "0"},
			{`{"tier":"` + long + `"}`, "0"},
			{`"` + long + `"`, `"` + long[:maxWSShortTokenBytes] + `"`},
		} {
			if got := seedOf(t, model, tc.tier).Raw; got != tc.want {
				t.Errorf("model %.8q, tier %.40s: seed carries %q, want %q", model, tc.tier, got, tc.want)
			}
		}
		if got := seedOf(t, model, `"`+strings.Repeat(`\u0001`, 4000)+`"`); got.Type != gjson.String || got.Str == "" {
			t.Errorf("model %.8q: an escaped tier is lost: %s", model, got.Raw)
		}
	}
}
