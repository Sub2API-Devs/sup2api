package e2e

import (
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"testing"
)

// AC 42: a plugin's account type that declares images_generations and
// images_edits of the openai platform (answer: "passthrough") beside a
// stream-only Responses forwards POST /v1/images/generations (JSON and
// stream) and POST /v1/images/edits (JSON) as they are,
// with the account's proxy for the hub to use, billing image input and output tokens apart at
// the model's expression price times the group rate. An unpriced image model
// is refused with 403 model_price_not_configured before any upstream call.
func TestAC42_HubImages(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()
	model := fmt.Sprintf("gpt-image-e2e-%s-hub", e.RunID)
	e.CreatePrice(admin, map[string]any{"model": model, "mode": "expression", "expression": imagePrice, "note": "e2e hub image price"})
	rated := func(c *big.Rat) *big.Rat { return new(big.Rat).Mul(c, new(big.Rat).SetFloat64(imageRate)) }

	e.InstallRemoteHub(admin)
	tn, k := e.imageTenant(admin, "hub-images", AccountSpec{
		PluginKey: RemoteHubPlugin,
		Type:      RemoteHubType,
		Extra:     map[string]any{"proxy_url": e.MockInternalURL},
	})
	accountID := tn.Accounts[0].ID
	editImage := []any{map[string]any{"image_url": "data:image/png;base64,iVBORw0KGgo="}}
	body := func(prompt string, stream bool, edit bool) map[string]any {
		b := map[string]any{"model": model, "prompt": prompt + " " + e.Name("p"), "size": "1024x1024", "stream": stream}
		if edit {
			b["images"] = editImage
		}
		return b
	}

	for _, c := range []struct {
		name, path, completed string
		stream, edit          bool
		input, output         int64
		cost                  *big.Rat
	}{
		{name: "generations json", path: "/v1/images/generations", input: 50, output: 4200, cost: imageJSONCost},
		{name: "generations stream", path: "/v1/images/generations", stream: true, completed: "image_generation.completed", input: 50, output: 4000, cost: imageStreamCost},
		{name: "edits json", path: "/v1/images/edits", edit: true, input: 50, output: 4200, cost: imageJSONCost},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := e.With(t)
			mark := m.Mark(t)
			g := e.OpenAI(tn.APIKey, c.path, body("a small red dot", c.stream, c.edit))
			if g.Status != http.StatusOK {
				t.Fatalf("HTTP %d %s", g.Status, g.Body)
			}
			if c.stream {
				types := g.EventTypes()
				if len(types) == 0 || types[len(types)-1] != c.completed {
					t.Fatalf("events %v", types)
				}
			} else if g.JSON().Get("data.0.b64_json").String() != "bW9jaw==" {
				t.Fatalf("image answer: %s", g.Body)
			}
			r := oneMockCall(t, m, mark, k, c.name)
			if r.Path != c.path || r.Header(hubProxyHeader) != e.MockInternalURL || r.Header("authorization") != "Bearer "+k || r.Header("x-hub-client-protocol") != "openai.images" {
				t.Fatalf("%s: upstream %s headers=%s", c.name, r.Path, r.Headers.Raw)
			}
			u := e.UsageByRequest(admin, tn.User.UserID, g.RequestID)
			if u.Get("account_id").Int() != accountID || u.Get("billing_status").String() != "billed" || u.Get("stream").Bool() != c.stream ||
				u.Get("protocol").String() != "openai.images" || u.Get("upstream_protocol").String() != "openai.images" ||
				u.Get("input_tokens").Int() != c.input || u.Get("output_tokens").Int() != c.output ||
				u.Get("image_input_tokens").Int() != 40 || u.Get("image_output_tokens").Int() != 4000 {
				t.Fatalf("%s: usage %s", c.name, u.Raw)
			}
			want := rated(c.cost)
			AssertMoney(t, c.name+" total_cost", u.Get("total_cost").String(), want)
			e.expectOneDebit(admin, tn.User.UserID, g.RequestID, want)
		})
	}

	t.Run("no price", func(t *testing.T) {
		e := e.With(t)
		mark := m.Mark(t)
		g := e.OpenAI(tn.APIKey, "/v1/images/generations", map[string]any{"model": model + "-unpriced", "prompt": "no price"})
		if g.Status != http.StatusForbidden || !strings.Contains(string(g.Body), "model_price_not_configured") {
			t.Fatalf("unpriced: HTTP %d %s", g.Status, g.Body)
		}
		if calls := mockCallsOf(t, m, mark, k); len(calls) != 0 {
			t.Fatalf("unpriced reached the backend: %+v", calls)
		}
	})
}
