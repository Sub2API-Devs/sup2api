package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestNewAccountState(t *testing.T) {
	t.Parallel()
	soon, later := time.Now().Add(time.Hour).Truncate(time.Second), time.Now().Add(2*time.Hour)
	acc := AccountRecord{Email: "User@example.com", ProjectID: "proj-1", PlanType: "free-tier", Tokens: AccountTokens{AccessToken: "at-1", RefreshToken: "rt-1", ExpiresAt: soon}}
	unknownExpiry := acc
	unknownExpiry.Tokens.ExpiresAt = time.Time{}
	for name, tc := range map[string]struct {
		acc   AccountRecord
		state acp.AccountState
		want  AccountStateUpdate
	}{
		"nothing known":      {acc: acc},
		"all the same":       {acc, acp.AccountState{AccessToken: "at-1", ExpiresAt: soon.Add(time.Second / 2), DiscoveredEmail: "user@example.com", ProjectID: "proj-1", PlanType: "free-tier"}, AccountStateUpdate{}},
		"access token":       {acc, acp.AccountState{AccessToken: "at-2", ExpiresAt: later}, AccountStateUpdate{AccessToken: "at-2", ExpiresAt: later}},
		"expiry alone":       {acc, acp.AccountState{AccessToken: "at-1", ExpiresAt: later}, AccountStateUpdate{AccessToken: "at-1", ExpiresAt: later}},
		"older access token": {acc, acp.AccountState{AccessToken: "at-0", ExpiresAt: soon.Add(-time.Minute)}, AccountStateUpdate{}},
		"date for unknown":   {unknownExpiry, acp.AccountState{AccessToken: "at-1", ExpiresAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}, AccountStateUpdate{}},
		"refused token":      {acc, acp.AccountState{ExpiresAt: later}, AccountStateUpdate{}},
		"rotation":           {acc, acp.AccountState{RotatedRefresh: "rt-2", AccessToken: "at-2", ExpiresAt: soon.Add(-time.Minute)}, AccountStateUpdate{RefreshToken: "rt-2", AccessToken: "at-2", ExpiresAt: soon.Add(-time.Minute)}},
		"profile": {
			acc, acp.AccountState{DiscoveredEmail: "new@example.com", ProjectID: "proj-2", PlanType: "g1-pro-tier"},
			AccountStateUpdate{Email: "new@example.com", ProjectID: "proj-2", PlanType: "g1-pro-tier", PlanLabel: TierLabelFor("g1-pro-tier")},
		},
	} {
		if got := newAccountState(tc.acc, tc.state); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

type leftStateBackend struct {
	*recordingBackend
	err error
}

func (*leftStateBackend) GetAccountRecord(context.Context, int64) (*AccountRecord, error) {
	return &AccountRecord{ID: 1, Tokens: AccountTokens{RefreshToken: "rt-0"}}, nil
}

func (b *leftStateBackend) SaveAccountState(context.Context, int64, string, AccountStateUpdate) error {
	return b.err
}

// A rotated refresh token exists nowhere else until it is saved, so only a database that failed keeps the directory.
func TestProxyChangeKeepsOnlyAnUnsavedRotation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		kept bool
	}{
		"saved": {}, "other credentials stored": {err: hubcore.ErrCredentialsChanged}, "database down": {err: errors.New("down"), kept: true},
	} {
		e, backend, _ := newACPTestEngine(t)
		e.accounts = &leftStateBackend{recordingBackend: backend, err: tc.err}
		home, err := acp.PrepareAccountHome(e.stateDir, 1, acp.TokenSync{RefreshToken: "rt-0"})
		if err != nil {
			t.Fatal(err)
		}
		token := filepath.Join(home.GeminiDir, "antigravity-cli", "antigravity-oauth-token")
		if err := os.WriteFile(token, []byte(`{"token":{"refresh_token":"rt-1"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		e.OnAccountProxyChanged(1)
		if _, err := os.Stat(home.HomeDir); (err == nil) != tc.kept {
			t.Errorf("%s: directory %v, want kept %v", name, err, tc.kept)
		}
	}
}
