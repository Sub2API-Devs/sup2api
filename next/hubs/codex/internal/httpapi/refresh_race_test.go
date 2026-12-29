package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

// blockedRefresh starts a call of an account whose token has expired and holds the token endpoint until release.
func blockedRefresh(t *testing.T, env *hubTestEnv, status int, body string) (id int64, release func(), done <-chan int) {
	t.Helper()
	now := env.upstream.now.Unix()
	expired := makeSyntheticJWT("race@example.com", "org-race-1", "plus", "2027-08-01T00:00:00Z", "r1", now-7200, now-3600)
	id, ak := importTestAccount(t, env, loginTestAdmin(t, env), map[string]any{
		"name": "race", "access_token": expired, "id_token": expired, "refresh_token": "rt_old",
	})
	arrived, hold := make(chan struct{}, 8), make(chan struct{})
	answer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		<-hold
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	env.upstream.oauthOverride.Store(&answer)
	finished := make(chan int, 1)
	go func() {
		st, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, `{"model":"gpt-6-sol","input":"hi"}`)
		finished <- st
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("no refresh request")
	}
	return id, func() { close(hold) }, finished
}

func freshJWT(env *hubTestEnv, nonce string) string {
	now := env.upstream.now
	return makeSyntheticJWT("race@example.com", "org-race-1", "plus", "2027-08-01T00:00:00Z", nonce, now.Unix(), now.Add(5*time.Hour).Unix())
}

// A refresh that is under way when the account is authorized again changes nothing about the new login, whatever the
// upstream answers for the old one.
func TestLateRefreshKeepsTheNewAuthorization(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   func(env *hubTestEnv) string
	}{
		"refreshed": {http.StatusOK, func(env *hubTestEnv) string {
			tok := freshJWT(env, "late")
			return `{"access_token":"` + tok + `","id_token":"` + tok + `","refresh_token":"rt_late","expires_in":7200}`
		}},
		"refused": {http.StatusUnauthorized, func(*hubTestEnv) string { return `{"error":"invalid_grant"}` }},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			env := bootHubTestEnv(t)
			id, release, done := blockedRefresh(t, env, tc.status, tc.body(env))
			renewed := freshJWT(env, "new")
			if _, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
				AccountID: id, ChatGPTAccountID: "org-race-1", Email: "race@example.com",
				Tokens: store.TokenPayload{AccessToken: renewed, IDToken: renewed, RefreshToken: "rt_new", ExpiresAt: env.upstream.now.Add(5 * time.Hour).Unix()},
			}); err != nil {
				t.Fatal(err)
			}
			env.eng.OnAccountUpdated(ctx, id)
			release()
			<-done
			rt, err := env.st.GetAccountRuntimeByID(ctx, id)
			if err != nil || rt.Tokens.RefreshToken != "rt_new" || rt.Tokens.AccessToken != renewed {
				t.Fatalf("tokens after the late answer: refresh %q, err %v", rt.Tokens.RefreshToken, err)
			}
			if rt.Account.Status != store.StatusActive {
				t.Fatalf("status = %q (%s)", rt.Account.Status, rt.Account.StatusReason)
			}
			creds, err := env.eng.EnsureValidToken(ctx, id)
			if err != nil || creds.AccessToken != renewed {
				t.Fatalf("EnsureValidToken: %v", err)
			}
		})
	}
}

// Shutdown waits until a rotated refresh token is stored: the former one is worthless by then.
func TestShutdownSavesTheRunningRefresh(t *testing.T) {
	env := bootHubTestEnv(t)
	tok := freshJWT(env, "rotated")
	id, release, done := blockedRefresh(t, env, http.StatusOK, `{"access_token":"`+tok+`","id_token":"`+tok+`","refresh_token":"rt_rotated","expires_in":7200}`)
	stopped := make(chan error, 1)
	go func() { stopped <- env.eng.Shutdown(context.Background()) }()
	select {
	case err := <-stopped:
		t.Fatalf("Shutdown returned during a refresh: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	<-done
	rt, err := env.st.GetAccountRuntimeByID(context.Background(), id)
	if err != nil || rt.Tokens.RefreshToken != "rt_rotated" || rt.Tokens.AccessToken != tok {
		t.Fatalf("refresh token after Shutdown = %q, err %v", rt.Tokens.RefreshToken, err)
	}
}
