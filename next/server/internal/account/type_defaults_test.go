package account

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A create leaving a field out gets the account type's default of it
// (CONTRACTS §158); one sent, [] and null included, is the caller's; an
// update never applies them.
func TestCreateAppliesTypeDefaults(t *testing.T) {
	e := setup(t)
	prio, weight, maxc, rpm := 7, 3, 4, 60
	tpm := int64(1000)
	at := &e.gen.types[0].Type
	// later.chat no conversion serves: dropped without an error, like the
	// rule left without a protocol.
	at.SuggestedProtocols = []string{"later.chat", "openai.chat"}
	at.SuggestedModelProtocols = []manifest.ModelProtocolRule{
		{Models: []string{"claude-image-1"}, Protocols: []string{"later.chat", "openai.chat"}},
		{Models: []string{"claude-later"}, Protocols: []string{"later.chat"}},
	}
	at.DefaultModels = []string{"claude-sonnet-4-5", "claude-image-1"}
	at.DefaultModelMapping = map[string]string{"claude-sonnet-4-5": "claude-sonnet-4-5-20260101"}
	at.DefaultLimits = &manifest.AccountDefaultLimits{Priority: &prio, Weight: &weight, MaxConcurrency: &maxc, RPMLimit: &rpm, TPMLimit: &tpm,
		ModelLimits: []manifest.DefaultModelLimit{{Models: []string{"claude-image-1"}, RPMLimit: 5}}}
	create := func(name string, fields map[string]any) map[string]any {
		t.Helper()
		body := map[string]any{"name": name, "plugin_key": "anthropic", "type": "apikey", "credentials": map[string]any{"api_key": "sk-good-key-123"}}
		for k, v := range fields {
			body[k] = v
		}
		code, out := e.do("POST", "/accounts", body)
		require.Equal(t, 201, code, fmt.Sprint(out))
		return data(out)
	}

	acc := create("defaults", nil)
	require.Equal(t, []any{"openai.chat"}, acc["extra_protocols"])
	require.Equal(t, []any{map[string]any{"models": []any{"claude-image-1"}, "protocols": []any{"openai.chat"}}}, acc["model_protocols"])
	require.Equal(t, []any{"claude-sonnet-4-5", "claude-image-1"}, acc["models"])
	require.Equal(t, map[string]any{"claude-sonnet-4-5": "claude-sonnet-4-5-20260101"}, acc["model_mapping"])
	require.Equal(t, []any{7.0, 3.0, 4.0, 60.0, 1000.0, 0.0}, []any{acc["priority"], acc["weight"], acc["max_concurrency"], acc["rpm_limit"], acc["tpm_limit"], acc["spm_limit"]})
	limits := acc["model_limits"].([]any)
	require.Len(t, limits, 1)
	require.Equal(t, []any{"claude-image-1"}, limits[0].(map[string]any)["models"])
	require.Equal(t, 5.0, limits[0].(map[string]any)["rpm_limit"])
	id := int64(acc["id"].(float64))

	// A PATCH without the fields keeps them; one with them replaces them.
	code, out := e.do("PATCH", fmt.Sprintf("/accounts/%d", id), map[string]any{"name": "renamed"})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{"openai.chat"}, data(out)["extra_protocols"])
	require.Len(t, data(out)["model_protocols"], 1)
	require.Equal(t, 7.0, data(out)["priority"])

	// Explicit values, [] and null win.
	acc = create("explicit", map[string]any{"extra_protocols": []string{}, "model_protocols": nil, "models": nil, "model_mapping": map[string]string{},
		"priority": 1, "weight": nil, "model_limits": []any{}})
	require.Equal(t, []any{}, acc["extra_protocols"])
	require.Equal(t, []any{}, acc["model_protocols"])
	require.Equal(t, []any{}, acc["models"])
	require.Equal(t, map[string]any{}, acc["model_mapping"])
	require.Equal(t, []any{1.0, 1.0, 4.0}, []any{acc["priority"], acc["weight"], acc["max_concurrency"]}, "null takes the core default")
	require.Equal(t, []any{}, acc["model_limits"])

	// A commonControls default of a field wins over defaultLimits.
	at.CommonControls = map[string]manifest.AccountCommonControl{"priority": {Default: json.RawMessage(`9`)}}
	require.Equal(t, 9.0, create("control", nil)["priority"])
	at.CommonControls = nil

}

// The account type view lists the suggested model rules, [] when none.
func TestTypeViewSuggestedModelProtocols(t *testing.T) {
	g := testGen(&fakePlatform{})
	b := g.types[0]
	raw, _ := json.Marshal(typeView(context.Background(), g, b, nil))
	require.Contains(t, string(raw), `"suggested_model_protocols":[]`)
	b.Type.SuggestedModelProtocols = []manifest.ModelProtocolRule{{Models: []string{"gpt-image-2"}, Protocols: []string{"openai.images"}}}
	v := typeView(context.Background(), g, b, nil)
	require.Equal(t, []core.ModelProtocolRule{{Models: []string{"gpt-image-2"}, Protocols: []string{"openai.images"}}}, v.SuggestedModelProtocols)
}

// A codex account created with its type's defaults serves gpt-image-2 on the
// image protocol only, other models not on it, and every model on the
// suggested chat protocols.
func TestCodexDefaultsSchedule(t *testing.T) {
	g, plain, withModel := imageGen()
	ctx := context.Background()
	defaults := func(b core.AccountTypeBinding) *core.ProtocolRules {
		b.Type.SuggestedProtocols = []string{"anthropic.messages", "gemini.generate", "openai.chat"}
		b.Type.SuggestedModelProtocols = []manifest.ModelProtocolRule{{Models: []string{"gpt-image-2"}, Protocols: []string{"openai.images"}}}
		ts := typeServing{protocols: typeProtocols(g, b, imageConverters{}), nativeOnly: nativeOnlyProtocols(g)}
		in := input{sent: map[string]bool{}}
		in.applyTypeDefaults(b.Type, controlPlan{}, ts)
		require.Empty(t, in.checkProtocols(ctx, ts, nil))
		var extra []string
		var rules []core.ModelProtocolRule
		if in.ExtraProtocols != nil {
			extra = *in.ExtraProtocols
		}
		if in.ModelProtocols != nil {
			rules = *in.ModelProtocols
		}
		// gemini.generate is not on the test generation: dropped.
		require.Equal(t, []string{"anthropic.messages", "openai.chat"}, extra)
		return core.NewProtocolRules(nil, extra, rules)
	}
	rules := defaults(withModel)
	for _, q := range []struct {
		model, protocol string
		cross           bool
		want            string
	}{
		{"gpt-image-2", "openai.images", true, ""},
		{"gpt-6", "openai.images", true, core.SchedConversionNotEnabled},
		{"gpt-6", "anthropic.messages", true, ""},
		{"gpt-6", "openai.chat", true, ""},
		{"gpt-6", "openai.responses", false, ""},
	} {
		reason, _ := rules.Serves(q.model, q.protocol, q.cross)
		require.Equal(t, q.want, reason, "%s on %s", q.model, q.protocol)
	}
	// A type the image converter cannot serve (no model option) drops the
	// rule: gpt-image-2 is not singled out.
	rules = defaults(plain)
	reason, _ := rules.Serves("gpt-image-2", "openai.images", true)
	require.Equal(t, core.SchedConversionNotEnabled, reason)
	reason, _ = rules.Serves("gpt-image-2", "openai.responses", false)
	require.Equal(t, "", reason)
}
