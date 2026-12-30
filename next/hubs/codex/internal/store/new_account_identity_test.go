package store_test

import (
	"context"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

func TestNewAccountIdentityIsStoredOnlyForNewAccounts(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	save := func(in store.UpsertAccountInput) store.AccountView {
		t.Helper()
		in.Tokens = store.TokenPayload{AccessToken: "at"}
		saved, err := st.CreateOrUpdateOAuthAccount(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return saved.Account
	}
	check := func(step string, acc store.AccountView, originator, userAgent string, pinned bool) {
		t.Helper()
		if acc.Originator != originator || acc.UserAgent != userAgent || acc.PinUserAgentVersion != pinned {
			t.Fatalf("%s: %q %q pinned=%v", step, acc.Originator, acc.UserAgent, acc.PinUserAgentVersion)
		}
	}

	old := save(store.UpsertAccountInput{Name: "old"})
	check("before the choice is set", old, "", "", false)

	st.SetNewAccountIdentity(func(installationID string) (string, string) { return "tui", "linux/" + installationID })

	acc := save(store.UpsertAccountInput{Name: "plain", PinUserAgentVersion: true})
	check("plain", acc, "tui", "linux/"+acc.InstallationID, false)
	acc = save(store.UpsertAccountInput{Name: "form without a choice", ClearClientIdentity: true})
	check("cleared", acc, "tui", "linux/"+acc.InstallationID, false)
	acc = save(store.UpsertAccountInput{Name: "custom", UserAgent: "mine/1", PinUserAgentVersion: true})
	check("custom", acc, "", "mine/1", true)

	check("login of an old account", save(store.UpsertAccountInput{AccountID: old.ID}), "", "", false)
	empty := ""
	patched, err := st.UpdateAccountFields(ctx, acc.ID, store.AccountPatch{UserAgent: &empty, ClearClientIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	check("cleared by an edit", *patched, "", "", false)

	st.SetNewAccountIdentity(func(string) (string, string) { return "", "" })
	check("hub-wide identity", save(store.UpsertAccountInput{Name: "global"}), "", "", false)
}
