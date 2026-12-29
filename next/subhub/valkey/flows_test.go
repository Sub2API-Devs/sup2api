package valkey_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

func TestSealedFlowStore(t *testing.T) {
	mr, client := openMiniValkey(t)
	cipher, err := crypto.NewCipher("synthetic-flow-master-key")
	if err != nil {
		t.Fatal(err)
	}
	flows := valkey.NewSealedFlowStore(client, crypto.NewOAuthSessionSealer(cipher, crypto.AADBuilderFor(codexIdentity())))
	ctx := t.Context()
	type state struct{ Verifier string }
	save := func(id string) {
		t.Helper()
		if err := flows.Save(ctx, "pkce", id, state{"secret-verifier"}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	save("s1")
	for _, key := range mr.DB(1).Keys() {
		if raw, _ := mr.DB(1).Get(key); strings.Contains(raw, "secret-verifier") {
			t.Errorf("%s is stored in the clear", key)
		}
	}
	var got state
	if err := flows.Load(ctx, "pkce", "s1", &got); err != nil || got.Verifier != "secret-verifier" {
		t.Fatalf("Load = %+v, %v", got, err)
	}

	// Of many callers one gets the state.
	var taken atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			var s state
			switch err := flows.Take(ctx, "pkce", "s1", &s); {
			case err == nil && s.Verifier == "secret-verifier":
				taken.Add(1)
			case !errors.Is(err, valkey.ErrNotFound):
				t.Errorf("Take = %+v, %v", s, err)
			}
		})
	}
	wg.Wait()
	if n := taken.Load(); n != 1 {
		t.Errorf("the state was taken %d times", n)
	}

	save("s2")
	mr.FastForward(2 * time.Minute)
	if err := flows.Load(ctx, "pkce", "s2", &got); !errors.Is(err, valkey.ErrNotFound) {
		t.Errorf("expired = %v", err)
	}
	save("s3")
	if err := flows.Delete(ctx, "pkce", "s3"); err != nil {
		t.Fatal(err)
	}
	if err := flows.Take(ctx, "pkce", "s3", &got); !errors.Is(err, valkey.ErrNotFound) {
		t.Errorf("deleted = %v", err)
	}
	// Somebody else's bytes are as good as none.
	if err := client.SaveOAuthSession(ctx, "pkce", "s4", []byte(`{"Verifier":"forged"}`), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := flows.Load(ctx, "pkce", "s4", &got); !errors.Is(err, valkey.ErrNotFound) {
		t.Errorf("forged = %v", err)
	}
	mr.Close()
	if err := flows.Take(ctx, "pkce", "s1", &got); err == nil || errors.Is(err, valkey.ErrNotFound) {
		t.Errorf("a store that is down = %v", err)
	}
}
