package engine

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestSynthesizeWSHandshakeSeedReadsOnlyTheRoutingHintModel(t *testing.T) {
	for _, tc := range []struct{ name, header, hint, want string }{
		{"no header", "", "", "gpt-6-sol"},
		{"model only", "x-codex-routing-hint", "model=gpt-6.3-astra", "gpt-6.3-astra"},
		{"tier ignored", "X-Codex-Routing-Hint", "model=gpt-6.3-astra;tier=priority", "gpt-6.3-astra"},
		{"unsupported tier ignored", "x-codex-routing-hint", "model=gpt-6.3-astra;tier=ultrafast", "gpt-6.3-astra"},
		{"spaces and order", "x-codex-routing-hint", " tier=priority ; model = gpt-5.5 ;", "gpt-5.5"},
		{"empty model", "x-codex-routing-hint", "model=;tier=priority", "gpt-6-sol"},
		{"tier only", "x-codex-routing-hint", "tier=priority", "gpt-6-sol"},
		{"other key", "x-codex-routing-hint", "submodel=gpt-5.5", "gpt-6-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{}
			if tc.header != "" {
				headers[tc.header] = tc.hint
			}
			seed := gjson.ParseBytes(synthesizeWSHandshakeSeed(headers))
			if got := seed.Get("model").Str; got != tc.want {
				t.Fatalf("model = %q, want %q", got, tc.want)
			}
			if seed.Get("service_tier").Exists() || seed.Get("type").Str != "response.create" || seed.Get("generate").Bool() {
				t.Fatalf("unexpected seed %s", seed.Raw)
			}
		})
	}
}
