package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestSaveAccountState(t *testing.T) {
	ctx, st := context.Background(), openTestStore(t)
	created, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name: "x", Status: store.StatusAuthExpired, Tokens: store.TokenPayload{AccessToken: "at-1", RefreshToken: "rt-1", ExpiresAt: 2_000_000_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Account.ID
	load := func() *store.AccountRuntime {
		t.Helper()
		rt, err := st.GetAccountRuntime(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return rt
	}

	// The refresh token stays the same; everything else is new.
	full := store.AccountStateUpdate{
		AccessToken: "at-2", ExpiresAt: 2_000_003_600, Email: "a@example.com",
		AccountProfile: store.AccountProfile{ProjectID: "proj-1", PlanType: "g1-pro-tier", PlanLabel: "Google AI Pro"},
	}
	if err := st.SaveAccountState(ctx, id, "rt-other", full); !errors.Is(err, hubcore.ErrCredentialsChanged) {
		t.Fatalf("with a foreign refresh token: %v", err)
	}
	if got := load(); got.Tokens.AccessToken != "at-1" || got.Account.Email != "" || got.Account.PlanType != "" {
		t.Fatalf("a refused update left traces: %+v", got)
	}
	if err := st.SaveAccountState(ctx, id, "rt-1", full); err != nil {
		t.Fatal(err)
	}
	got := load()
	if got.Tokens.AccessToken != "at-2" || got.Tokens.RefreshToken != "rt-1" || got.Tokens.ExpiresAt != 2_000_003_600 || got.Account.TokenExpiresAt.Unix() != 2_000_003_600 {
		t.Fatalf("tokens %+v", got.Tokens)
	}
	if a := got.Account; a.Email != "a@example.com" || a.ProjectID != "proj-1" || a.PlanType != "g1-pro-tier" || a.PlanLabel != "Google AI Pro" || a.Status != store.StatusActive {
		t.Fatalf("account %+v", a)
	}

	// An access token that ends earlier is an older one. The profile follows Google.
	if err := st.SaveAccountState(ctx, id, "rt-1", store.AccountStateUpdate{AccessToken: "at-old", ExpiresAt: 2_000_000_001, Email: "b@example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := load(); got.Tokens.AccessToken != "at-2" || got.Account.Email != "b@example.com" || got.Account.ProjectID != "proj-1" {
		t.Fatalf("after an older token: %+v", got)
	}
	// With a new refresh token its access token counts whenever it ends.
	if err := st.SaveAccountState(ctx, id, "rt-1", store.AccountStateUpdate{RefreshToken: "rt-2", AccessToken: "at-3", ExpiresAt: 2_000_000_002}); err != nil {
		t.Fatal(err)
	}
	if got := load(); got.Tokens.RefreshToken != "rt-2" || got.Tokens.AccessToken != "at-3" || got.Tokens.ExpiresAt != 2_000_000_002 {
		t.Fatalf("after a rotation: %+v", got.Tokens)
	}
}

func TestFindAccountByEmailAndKeepSubject(t *testing.T) {
	ctx, st := context.Background(), openTestStore(t)
	add := func(name, email, subject string) int64 {
		t.Helper()
		acc, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
			Name: name, Email: email, AccountProfile: store.AccountProfile{SubjectID: subject}, Tokens: store.TokenPayload{RefreshToken: "rt-" + name},
		})
		if err != nil {
			t.Fatal(err)
		}
		return acc.Account.ID
	}
	id := add("one", "One@Example.com", "sub-1")
	add("twin-a", "twin@example.com", "")
	add("twin-b", "TWIN@example.com", "")
	for email, want := range map[string]int64{" one@example.COM ": id, "twin@example.com": 0, "nobody@example.com": 0, "": 0} {
		if got, err := st.FindAccountByEmail(ctx, email); err != nil || got != want {
			t.Errorf("%q = %d, %v, want %d", email, got, err, want)
		}
	}
	// agy names no subject. An access token alone keeps the refresh token of the same account.
	if _, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{AccountID: id, Email: "one@example.com", Tokens: store.TokenPayload{AccessToken: "at"}}); err != nil {
		t.Fatal(err)
	}
	rt, err := st.GetAccountRuntime(ctx, id)
	if err != nil || rt.Account.SubjectID != "sub-1" || rt.Tokens.RefreshToken != "rt-one" || rt.Tokens.AccessToken != "at" {
		t.Fatalf("after another authorization: %+v, %v", rt, err)
	}
	if _, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{AccountID: id, Email: "else@example.com", Tokens: store.TokenPayload{AccessToken: "at"}}); err != nil {
		t.Fatal(err)
	}
	if rt, err = st.GetAccountRuntime(ctx, id); err != nil || rt.Account.SubjectID != "" || rt.Tokens.RefreshToken != "" {
		t.Fatalf("after a switch to another account: %+v, %v", rt, err)
	}
}
