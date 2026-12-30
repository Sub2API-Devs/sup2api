package store_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	schema := "gkhub_store_" + hex.EncodeToString(suffix[:])
	cipher, err := crypto.NewCipher("synthetic-store-master-key-0123456789ab")
	must(t, err)
	st, err := store.Open(store.Options{DatabaseURL: testpg.URL(t), Schema: schema, MaxConns: 4, Cipher: cipher})
	must(t, err)
	t.Cleanup(func() {
		_ = pgdbtool.DropSchema(context.Background(), st.DB(), schema)
		_ = st.Close()
	})
	must(t, st.Migrate(t.Context()))
	must(t, st.Migrate(t.Context())) // starting again changes nothing
	return st
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func login(user string) store.UpsertInput {
	return store.UpsertInput{
		Email: user + "@example.com", Profile: store.Profile{UserID: user},
		Tokens: store.Tokens{AccessToken: "at-" + user, RefreshToken: "rt-" + user, IDToken: "id-" + user, ExpiresAt: time.Now().Add(time.Hour).Unix()},
	}
}

func save(t *testing.T, st *store.Store, in store.UpsertInput) *store.UpsertResult {
	t.Helper()
	res, err := st.UpsertAccount(t.Context(), in)
	must(t, err)
	return res
}

func load(t *testing.T, st *store.Store, id int64) *store.AccountRuntime {
	t.Helper()
	acc, err := st.GetAccountRuntime(t.Context(), id)
	must(t, err)
	return acc
}

func TestReauthorization(t *testing.T) {
	st := newStore(t)
	in := login("one")
	in.ProxyURL = "http://u:p@127.0.0.1:3128"
	created := save(t, st, in)
	id := created.Account.ID
	if !created.Created || created.Account.AgentID == "" {
		t.Fatalf("created = %+v", created)
	}

	same := login("one")
	same.AccountID, same.Tokens.RefreshToken, same.Tokens.IDToken = id, "", ""
	res := save(t, st, same)
	acc := load(t, st, id)
	if res.Created || res.SessionReset || res.AccountAPIKey != created.AccountAPIKey || acc.Tokens.RefreshToken != "rt-one" || acc.Tokens.IDToken != "id-one" ||
		acc.ProxyURL != in.ProxyURL || acc.AgentID != created.Account.AgentID {
		t.Errorf("same login = %+v %+v", res, acc)
	}

	other := login("two")
	other.AccountID, other.Tokens.RefreshToken = id, ""
	if res := save(t, st, other); !res.SessionReset {
		t.Error("another user on the account keeps its sessions")
	}
	if acc := load(t, st, id); acc.Tokens.RefreshToken != "" || acc.UserID != "two" {
		t.Errorf("the previous user's tokens stayed: %+v", acc.Profile)
	}
	other.ClearProxy = true
	if res := save(t, st, other); !res.SessionReset || load(t, st, id).ProxyURL != "" {
		t.Error("removing the proxy did not reset the sessions")
	}
	missing := login("x")
	missing.AccountID = 999
	if _, err := st.UpsertAccount(t.Context(), missing); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown account = %v", err)
	}
}

func TestUpsertByIdentity(t *testing.T) {
	st := newStore(t)
	personal := login("one")
	personal.UpsertByIdentity = true
	first := save(t, st, personal)
	if again := save(t, st, personal); again.Created || again.Account.ID != first.Account.ID {
		t.Error("the same login made a second account")
	}
	team := personal
	team.Profile.PrincipalID, team.Profile.TeamID = "team-1", "team-1"
	save(t, st, team) // the principal of the first one was unknown until now
	team.Profile.PrincipalID, team.Profile.TeamID = "team-2", "team-2"
	if other := save(t, st, team); !other.Created {
		t.Error("another team of the user took over the account")
	}
	plain := login("one")
	if res := save(t, st, plain); !res.Created {
		t.Error("without the flag an account was updated")
	}
	plain.Client.AgentID = first.Account.AgentID
	if _, err := st.UpsertAccount(t.Context(), plain); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("a second account with one agent = %v", err)
	}
}

func TestSaveRefreshedTokens(t *testing.T) {
	st := newStore(t)
	ctx := t.Context()
	id := save(t, st, login("one")).Account.ID
	next := store.Tokens{AccessToken: "at-2", RefreshToken: "rt-2", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := st.SaveRefreshedTokens(ctx, id, "rt-stale", next, "", store.Profile{}); !errors.Is(err, hubcore.ErrCredentialsChanged) {
		t.Errorf("stale refresh = %v", err)
	}
	_, err := st.TransitionAccountStatus(ctx, id, store.StatusAuthExpired, "gone")
	must(t, err)
	must(t, st.SaveRefreshedTokens(ctx, id, "rt-one", next, "", store.Profile{TeamID: "t"}))
	acc := load(t, st, id)
	if acc.Status != store.StatusActive || acc.Tokens.AccessToken != "at-2" || acc.Tokens.IDToken != "id-one" || acc.UserID != "one" || acc.TeamID != "t" {
		t.Errorf("refreshed = %+v", acc)
	}
	_, err = st.TransitionAccountStatus(ctx, id, store.StatusError, "banned")
	must(t, err)
	must(t, st.SaveRefreshedTokens(ctx, id, "rt-2", next, "", store.Profile{}))
	if load(t, st, id).Status != store.StatusError {
		t.Error("a refresh lifted a ban")
	}
}

func TestRefreshCandidatesSkipDeadLogins(t *testing.T) {
	st := newStore(t)
	ctx := t.Context()
	ids := map[string]int64{}
	for _, status := range []string{store.StatusActive, store.StatusRateLimited, store.StatusAuthExpired, store.StatusError} {
		ids[status] = save(t, st, login(status)).Account.ID
		if status != store.StatusActive {
			_, err := st.TransitionAccountStatus(ctx, ids[status], status, "")
			must(t, err)
		}
	}
	got, err := st.ListRefreshCandidates(ctx, time.Now().Add(2*time.Hour))
	must(t, err)
	slices.Sort(got)
	if !slices.Equal(got, []int64{ids[store.StatusActive], ids[store.StatusRateLimited]}) {
		t.Errorf("candidates = %v of %v", got, ids)
	}
	if got, err := st.ListRefreshCandidates(ctx, time.Now()); err != nil || len(got) != 0 {
		t.Errorf("nothing expires yet, got %v, %v", got, err)
	}
}

func TestSearchTreatsWildcardsAsText(t *testing.T) {
	st := newStore(t)
	in := login("one")
	in.Name = "100%_done"
	save(t, st, in)
	save(t, st, login("two"))
	for search, want := range map[string]int64{"%": 1, "_": 1, "0%_d": 1, "EXAMPLE": 2} {
		if _, total, err := st.ListAccounts(t.Context(), store.ListFilter{Search: search, Page: 1, PageSize: 10}); err != nil || total != want {
			t.Errorf("search %q = %d, %v; want %d", search, total, err, want)
		}
	}
}

func TestImportedTokensAreRecognized(t *testing.T) {
	st := newStore(t)
	ctx := t.Context()
	in := login("one")
	in.IsImport, in.UpsertByIdentity = true, true
	id := save(t, st, in).Account.ID
	next := store.Tokens{AccessToken: "at-2", RefreshToken: "rt-2", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	must(t, st.SaveRefreshedTokens(ctx, id, "rt-one", next, "", store.Profile{}))
	_, err := st.TransitionAccountStatus(ctx, id, store.StatusAuthExpired, "gone")
	must(t, err)

	res := save(t, st, in)
	if acc := load(t, st, id); !res.KeptExistingTokens || res.Created || acc.Tokens.RefreshToken != "rt-2" || acc.Status != store.StatusAuthExpired || acc.StatusReason != "gone" {
		t.Errorf("the same import = %+v, %+v %s", res, acc.Tokens, acc.Status)
	}
	bare := in
	bare.Tokens.RefreshToken = ""
	if res := save(t, st, bare); !res.KeptExistingTokens {
		t.Error("the same access token alone is not recognized")
	}
	// The refresh token decides: with another one it is another import.
	bare.Tokens.RefreshToken = "rt-3"
	if res := save(t, st, bare); res.KeptExistingTokens || load(t, st, id).Tokens.RefreshToken != "rt-3" {
		t.Error("a new refresh token was not taken")
	}

	// A new login wins over the import, also when the import is repeated after it.
	fresh := login("one")
	fresh.AccountID, fresh.Tokens.RefreshToken, fresh.Tokens.AccessToken = id, "rt-login", "at-login"
	if res := save(t, st, fresh); res.KeptExistingTokens {
		t.Error("a login kept the old tokens")
	}
	if res := save(t, st, bare); !res.KeptExistingTokens || load(t, st, id).Tokens.RefreshToken != "rt-login" {
		t.Error("an old import replaced a newer login")
	}
	// Without the flag nothing is an import.
	again := login("one")
	again.UpsertByIdentity, again.Tokens = true, bare.Tokens
	if res := save(t, st, again); res.KeptExistingTokens || load(t, st, id).Tokens.RefreshToken != "rt-3" {
		t.Error("a login was taken for an import")
	}
}

func TestSessionSealer(t *testing.T) {
	st := newStore(t)
	seal := st.SessionSealer()
	sealed, err := seal.Seal("cookie:7", []byte("PLAIN"))
	must(t, err)
	if got, err := seal.Unseal("cookie:7", sealed); err != nil || string(got) != "PLAIN" || bytes.Contains(sealed, []byte("PLAIN")) || !bytes.HasPrefix(sealed, []byte("enc:v1:")) {
		t.Errorf("sealed %s, opened %q, %v", sealed, got, err)
	}
	if _, err := seal.Unseal("cookie:8", sealed); err == nil {
		t.Error("a value opened under another key")
	}
	for _, bad := range []string{"PLAIN", "", "enc:v1:", "enc:v1:!!", string(sealed[:len(sealed)-2])} {
		if _, err := seal.Unseal("cookie:7", []byte(bad)); err == nil {
			t.Errorf("%q opened", bad)
		}
	}
}

func TestBillingKeepsWhatWasNotAskedFor(t *testing.T) {
	st := newStore(t)
	id := save(t, st, login("one")).Account.ID
	limit, used, percent := int64(15000), int64(1200), 40.0
	must(t, st.SaveBilling(t.Context(), id, store.BillingUpdate{Plan: "SuperGrok", MonthlyReadable: true,
		Billing: store.Billing{MonthlyLimitCents: &limit, MonthlyUsedCents: &used}}))
	must(t, st.SaveBilling(t.Context(), id, store.BillingUpdate{CreditsReadable: true, Billing: store.Billing{QuotaUsedPercent: &percent}}))
	acc := load(t, st, id)
	if acc.MonthlyLimitCents == nil || *acc.MonthlyLimitCents != limit || acc.MonthlyUsedCents == nil || *acc.MonthlyUsedCents != used || acc.PlanType != "SuperGrok" {
		t.Errorf("the monthly bill is lost: %+v", acc.Billing)
	}
	if acc.QuotaUsedPercent == nil || *acc.QuotaUsedPercent != percent {
		t.Errorf("the credits are not saved: %+v", acc.Billing)
	}
	// A month that was read and has no amounts any more is no gap.
	must(t, st.SaveBilling(t.Context(), id, store.BillingUpdate{MonthlyReadable: true}))
	if acc := load(t, st, id); acc.MonthlyLimitCents != nil || acc.MonthlyUsedCents != nil || acc.QuotaUsedPercent == nil {
		t.Errorf("after an empty month: %+v", acc.Billing)
	}
}
