package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

// A call that is on its way when its account becomes another client must leave nothing behind on it.
func TestOldCallsDoNotTouchAChangedAccount(t *testing.T) {
	const completed = `{"type":"response.completed","response":{"id":"resp_old"}}`
	changes := map[string]func(*env, account) reply{
		"another login": func(e *env, acc account) reply {
			return e.do("POST", "/api/v1/accounts/import", e.admin, `{"access_token":"at-2","refresh_token":"rt-2","user_id":"user-2","email":"two@example.com","account_api_key":"`+acc.key+`"}`)
		},
		"another proxy": func(e *env, acc account) reply {
			return e.do("PATCH", fmt.Sprintf("/api/v1/accounts/%d", acc.id), e.admin, `{"proxy_url":"http://127.0.0.1:1"}`)
		},
		"another agent": func(e *env, acc account) reply {
			return e.do("PATCH", fmt.Sprintf("/api/v1/accounts/%d", acc.id), e.admin, `{"agent_id":"`+legacyAgent+`"}`)
		},
		"deleted": func(e *env, acc account) reply {
			return e.do("DELETE", fmt.Sprintf("/api/v1/accounts/%d", acc.id), e.admin, "")
		},
	}
	answers := map[string]http.HandlerFunc{
		"completed": answer(200, "data: "+completed+"\n\n", "Content-Type", "text/event-stream", "Set-Cookie", "old=1; Path=/"),
		"banned":    answer(403, `{"code":"account_banned","error":"Your account has been banned."}`, "Set-Cookie", "old=1; Path=/"),
	}
	for change, apply := range changes {
		for ending, end := range answers {
			t.Run(change+"/"+ending, func(t *testing.T) {
				e := newEnv(t)
				acc := e.importAccount(nil)
				arrived, release := make(chan struct{}), make(chan struct{})
				e.xai.on("/v1/responses", func(w http.ResponseWriter, r *http.Request) {
					close(arrived)
					<-release
					end(w, r)
				})
				var old sync.WaitGroup
				old.Go(func() { e.do("POST", "/v1/responses", acc.key, responsesBody) })
				<-arrived
				e.want(apply(e, acc), 200)
				var before *store.AccountView
				if change != "deleted" {
					var err error
					before, err = e.st.GetAccountView(t.Context(), acc.id)
					must(t, err)
				}
				close(release)
				old.Wait()

				for _, key := range e.mr.DB(1).Keys() {
					for _, kind := range []string{"resp", "cookie", "pool"} {
						if strings.Contains(key, fmt.Sprintf(":%s:%d", kind, acc.id)) {
							t.Errorf("the old call left %s", key)
						}
					}
				}
				if change == "deleted" {
					return
				}
				after, err := e.st.GetAccountView(t.Context(), acc.id)
				must(t, err)
				if after.Status != before.Status || after.LastError != before.LastError || !after.UpdatedAt.Equal(before.UpdatedAt) {
					t.Errorf("the old call changed the account from %s %q to %s %q", before.Status, before.LastError, after.Status, after.LastError)
				}
			})
		}
	}
}

// The refusal of a refresh token that was replaced meanwhile says nothing about the new login.
func TestAnOldRefreshDoesNotExpireTheNewLogin(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	e.xai.on("/v1/models", answer(401, `{"error":"expired"}`))
	arrived, release := make(chan struct{}), make(chan struct{})
	e.xai.on("/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
		answer(400, `{"error":"invalid_grant"}`)(w, r)
	})
	var old sync.WaitGroup
	old.Go(func() { e.do("GET", "/v1/models", acc.key, "") })
	<-arrived
	e.want(e.do("POST", "/api/v1/accounts/import", e.admin, `{"access_token":"at-2","refresh_token":"rt-2","user_id":"user-1","account_api_key":"`+acc.key+`"}`), 200)
	close(release)
	old.Wait()
	if status, _ := e.status(acc.id); status != store.StatusActive {
		t.Errorf("status = %s", status)
	}
}

// Neither may its success replace the new login, and Shutdown waits until a rotated refresh token is stored.
func TestALateRefreshIsSavedOnlyForItsLogin(t *testing.T) {
	for name, meanwhile := range map[string]func(e *env, key string) (wait func()){
		"authorized again": func(e *env, key string) func() {
			e.want(e.do("POST", "/api/v1/accounts/import", e.admin, `{"access_token":"at-new","refresh_token":"rt-new","user_id":"user-1","account_api_key":"`+key+`"}`), 200)
			return func() {}
		},
		"shutdown": func(e *env, _ string) func() {
			stopped := make(chan error, 1)
			go func() { stopped <- e.eng.Shutdown(context.Background()) }()
			select {
			case err := <-stopped:
				e.t.Fatalf("Shutdown returned during a refresh: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			return func() { must(e.t, <-stopped) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			acc := e.importAccount(nil)
			e.xai.on("/v1/models", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer at-1" {
					answer(401, `{"error":"expired"}`)(w, r)
					return
				}
				answer(200, `{"data":[]}`)(w, r)
			})
			arrived, release := make(chan struct{}, 8), make(chan struct{})
			e.xai.on("/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
				arrived <- struct{}{}
				<-release
				answer(200, `{"access_token":"at-late","refresh_token":"rt-late","expires_in":3600}`)(w, r)
			})
			var old sync.WaitGroup
			old.Go(func() { e.do("GET", "/v1/models", acc.key, "") })
			<-arrived
			wait := meanwhile(e, acc.key)
			close(release)
			wait()
			old.Wait()
			want := map[string]string{"authorized again": "rt-new", "shutdown": "rt-late"}[name]
			rt, err := e.st.GetAccountRuntime(context.Background(), acc.id)
			if err != nil || rt.Tokens.RefreshToken != want || rt.Status != store.StatusActive {
				t.Errorf("after the refresh: %q %s, %v; want %s", rt.Tokens.RefreshToken, rt.Status, err, want)
			}
		})
	}
}

func TestCallsRaceWithChanges(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	var calls sync.WaitGroup
	for range 8 {
		calls.Go(func() {
			for range 5 {
				if r := e.do("POST", "/v1/responses", acc.key, responsesBody); r.Status != 200 {
					t.Errorf("call = %d %s", r.Status, r.Body)
				}
			}
		})
	}
	for i := range 10 {
		e.want(e.do("PATCH", fmt.Sprintf("/api/v1/accounts/%d", acc.id), e.admin, fmt.Sprintf(`{"agent_id":"0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c%02d"}`, i)), 200)
	}
	calls.Wait()
	if status, lastError := e.status(acc.id); status != store.StatusActive || lastError != "" {
		t.Errorf("status = %s %q", status, lastError)
	}
}
