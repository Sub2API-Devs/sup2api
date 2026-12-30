package codex

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// TestAccountEventsInvalidateCaches: deleting an account or saving its
// credentials drops its cached plan and reset count; the core's own token
// renewal (account.updated without changed_fields) and other edits do not.
func TestAccountEventsInvalidateCaches(t *testing.T) {
	p := newTestPlugin("http://127.0.0.1:1")
	startPlugin(t, p)
	ctx := context.Background()
	seed := func(id int64) {
		p.acct.StoreSubscription(ctx, id, acctpkg.Subscription{Plan: "plus"})
		p.acct.StoreResetCount(ctx, id, 2)
		p.acct.StoreCredits(ctx, id, acctpkg.CreditsSnapshot{HasCredits: true, Balance: "5.00"})
	}
	cached := func(id int64) (sub, reset, cred bool) {
		t.Helper()
		kv := p.Host().KV()
		_, sub, err1 := kv.Get(ctx, acctpkg.KVSubscriptionNamespace, resetCountKey(id))
		_, reset, err2 := kv.Get(ctx, acctpkg.KVResetCountNamespace, resetCountKey(id))
		_, cred, err3 := kv.Get(ctx, acctpkg.KVCreditsNamespace, resetCountKey(id))
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatal(err1, err2, err3)
		}
		return sub, reset, cred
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
		if sub, reset, cred := cached(id); sub != want || reset != want || cred != want {
			t.Errorf("account %d cached = subscription %v, reset %v, credits %v; want %v", id, sub, reset, cred, want)
		}
	}
}

func TestPluginOnEventsPartialAckOnRetryableHubFailure(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	startPlugin(t, p)
	var logBuf bytes.Buffer
	p.acct.SetHost(loggingHost{Host: p.Host(), log: slog.New(slog.NewTextHandler(&logBuf, nil))})
	ctx := context.Background()

	p.acct.StoreHubBinding(ctx, 11, 9011, "cxh_ak_11")
	p.acct.StoreHubBinding(ctx, 12, 9012, "cxh_ak_12")

	fail9012 := true
	hub.on("/api/v1/accounts/9011", replyHub(200, `{"data":{"deleted":true}}`))
	hub.on("/api/v1/accounts/9012", func(w http.ResponseWriter, r *http.Request, body []byte) {
		if fail9012 {
			replyHub(502, `{"error":{"code":"bad_gateway","message":"proxy http://px_u:px_pw@10.0.0.1:8080 down"}}`)(w, r, body)
			return
		}
		replyHub(404, `{"error":{"code":"not_found"}}`)(w, r, body)
	})

	req := &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{
		{Id: 101, Type: "account.deleted", PayloadJson: `{"account_id":11,"plugin_key":"codex"}`},
		{Id: 102, Type: "account.deleted", PayloadJson: `{"account_id":12,"plugin_key":"codex"}`},
	}}
	// gRPC unary RPCs discard resp when err != nil; when acked > 0, OnEvents MUST return
	// (resp{AckedThroughId: 101}, nil) and log a redacted warning so core advances the cursor to 101 first.
	resp, err := p.OnEvents(ctx, req)
	if err != nil || resp.GetAckedThroughId() != 101 {
		t.Fatalf("expected gRPC-safe partial AckedThroughId=101 with err=nil, got resp=%v err=%v", resp, err)
	}
	if !strings.Contains(logBuf.String(), "acked_through_id=101") ||
		strings.Contains(logBuf.String(), "px_u") ||
		strings.Contains(logBuf.String(), "px_pw") {
		t.Fatalf("expected redacted partial-batch warning log, got %q", logBuf.String())
	}
	if _, ok := p.acct.LoadHubBinding(ctx, 12); !ok {
		t.Fatal("expected hub_binding/12 retained after 502 so retry can delete remote account")
	}

	// Next poll starts at the failing event (102): acked == 0 MUST return (nil, err) to trigger core retry backoff.
	respStillFailing, errStillFailing := p.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: req.Events[1:]})
	if errStillFailing == nil || respStillFailing != nil {
		t.Fatalf("expected acked==0 retry to return (nil, non-nil err), got resp=%v err=%v", respStillFailing, errStillFailing)
	}
	if strings.Contains(errStillFailing.Error(), "px_u") || strings.Contains(errStillFailing.Error(), "px_pw") {
		t.Fatalf("OnEvents error leaked proxy userinfo: %v", errStillFailing)
	}
	if _, ok := p.acct.LoadHubBinding(ctx, 12); !ok {
		t.Fatal("expected hub_binding/12 still retained after retry 502")
	}

	fail9012 = false
	resp2, err2 := p.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: req.Events[1:]})
	if err2 != nil || resp2.GetAckedThroughId() != 102 {
		t.Fatalf("expected retry to ACK 102 on terminal 404, got resp=%v err=%v", resp2, err2)
	}
	if _, ok := p.acct.LoadHubBinding(ctx, 12); ok {
		t.Fatal("expected hub_binding/12 deleted after terminal 404")
	}
}
