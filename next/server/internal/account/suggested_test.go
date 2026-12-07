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

// The type's suggestions are the console's prefill only (CONTRACTS §158): a
// create through the API leaving the fields out gets none of them.
func TestCreateDoesNotApplySuggestions(t *testing.T) {
	e := setup(t)
	prio := 7
	at := &e.gen.types[0].Type
	at.SuggestedProtocols = []string{"openai.chat"}
	at.SuggestedModelProtocols = []manifest.ModelProtocolRule{{Models: []string{"claude-image-1"}, Protocols: []string{"openai.chat"}}}
	at.DefaultModels = []string{"claude-sonnet-4-5"}
	at.DefaultModelMapping = map[string]string{"claude-sonnet-4-5": "claude-sonnet-4-5-20260101"}
	at.DefaultLimits = &manifest.AccountDefaultLimits{Priority: &prio}
	code, out := e.do("POST", "/accounts", map[string]any{"name": "plain", "plugin_key": "anthropic", "type": "apikey",
		"credentials": map[string]any{"api_key": "sk-good-key-123"}})
	require.Equal(t, 201, code, fmt.Sprint(out))
	acc := data(out)
	require.Equal(t, []any{}, acc["extra_protocols"])
	require.Equal(t, []any{}, acc["model_protocols"])
	require.Equal(t, []any{}, acc["models"])
	require.Equal(t, map[string]any{}, acc["model_mapping"])
	require.Equal(t, 10.0, acc["priority"])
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

// A codex account saved with the console's prefill (codex's suggestions)
// serves gpt-image-2 on the image protocol only, other models not on it,
// and every model on the suggested chat protocols.
func TestCodexSuggestionsSchedule(t *testing.T) {
	g, _, withModel := imageGen()
	ctx := context.Background()
	ts := typeServing{protocols: typeProtocols(g, withModel, imageConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	extra := []string{"anthropic.messages", "openai.chat"}
	rules := []core.ModelProtocolRule{{Models: []string{"gpt-image-2"}, Protocols: []string{"openai.images"}}}
	in := input{ExtraProtocols: &extra, ModelProtocols: &rules}
	require.Empty(t, in.checkProtocols(ctx, ts, nil))
	compiled := core.NewProtocolRules(nil, *in.ExtraProtocols, *in.ModelProtocols)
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
		reason, _ := compiled.Serves(q.model, q.protocol, q.cross)
		require.Equal(t, q.want, reason, "%s on %s", q.model, q.protocol)
	}
}
