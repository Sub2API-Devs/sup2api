package codex

import (
	"context"
	"testing"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// TestAccountEventsInvalidateCaches: deleting an account or saving its
// credentials drops its cached plan and reset count; the core's own token
// renewal (account.updated without changed_fields) and other edits do not.
func TestAccountEventsInvalidateCaches(t *testing.T) {
	p := newTestPlugin(testEndpoints("http://127.0.0.1:1"))
	startPlugin(t, p)
	ctx := context.Background()
	seed := func(id int64) {
		p.acct.StoreSubscription(ctx, id, acctpkg.Subscription{Plan: "plus"})
		p.acct.StoreResetCount(ctx, id, 2)
	}
	cached := func(id int64) (sub, reset bool) {
		t.Helper()
		kv := p.Host().KV()
		_, sub, err1 := kv.Get(ctx, acctpkg.KVSubscriptionNamespace, resetCountKey(id))
		_, reset, err2 := kv.Get(ctx, acctpkg.KVResetCountNamespace, resetCountKey(id))
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		return sub, reset
	}
	for _, id := range []int64{1, 2, 3, 4, 5} {
		seed(id)
	}
	resp, err := p.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{
		{Id: 11, Type: "account.deleted", PayloadJson: `{"account_id":1,"plugin_key":"codex"}`},
		{Id: 12, Type: "account.updated", PayloadJson: `{"account_id":2,"plugin_key":"codex","changed_fields":["name","credentials"]}`},
		{Id: 13, Type: "account.updated", PayloadJson: `{"account_id":3,"plugin_key":"codex","type":"codex_oauth","name":"renewed"}`},
		{Id: 14, Type: "account.updated", PayloadJson: `{"account_id":4,"plugin_key":"codex","changed_fields":["name","proxy_id"]}`},
		{Id: 15, Type: "account.deleted", PayloadJson: `{"account_id":5,"plugin_key":"anthropic"}`},
	}})
	if err != nil || resp.GetAckedThroughId() != 15 {
		t.Fatalf("OnEvents = %v, %v", resp, err)
	}
	for id, want := range map[int64]bool{1: false, 2: false, 3: true, 4: true, 5: true} {
		if sub, reset := cached(id); sub != want || reset != want {
			t.Errorf("account %d cached = subscription %v, reset %v; want %v", id, sub, reset, want)
		}
	}
}
