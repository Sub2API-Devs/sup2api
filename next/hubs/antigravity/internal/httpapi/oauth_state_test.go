package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A code alone does not prove that it answers the authorization it is pasted into.
func TestExchangeRequiresTheStateAndWorksOnce(t *testing.T) {
	env := setupTestHub(t, "")
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/start", env.adminKey, nil, map[string]any{})
	var doc struct {
		Data struct {
			SessionID    string `json:"session_id"`
			AuthorizeURL string `json:"authorize_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || st != http.StatusOK {
		t.Fatalf("start = %d %s", st, raw)
	}
	page, err := url.Parse(doc.Data.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	exchange := func(callback string) (int, string) {
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/exchange", env.adminKey, nil,
			map[string]any{"session_id": doc.Data.SessionID, "callback_url": callback})
		return st, string(raw)
	}
	for _, callback := range []string{"", "4/0Abare-code", "http://localhost:8085/callback?code=c1", "code=c1&state=", "http://localhost:8085/callback?state=s"} {
		if st, raw := exchange(callback); st != http.StatusBadRequest || !strings.Contains(raw, `"invalid_request"`) {
			t.Errorf("%q = %d %s", callback, st, raw)
		}
	}
	// None of these mistakes used up the authorization, and only one of several requests gets to use it.
	var done, expired atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			switch st, raw := exchange("http://localhost:8085/callback?code=c1&state=" + url.QueryEscape(page.Query().Get("state"))); {
			case st == http.StatusOK:
				done.Add(1)
			case st == http.StatusBadRequest && strings.Contains(raw, `"invalid_oauth_session"`):
				expired.Add(1)
			default:
				t.Errorf("exchange = %d %s", st, raw)
			}
		})
	}
	wg.Wait()
	if done.Load() != 1 || expired.Load() != 3 {
		t.Errorf("%d exchanges succeeded, %d were refused", done.Load(), expired.Load())
	}
}

func TestDataplaneWithoutAKey(t *testing.T) {
	env := setupTestHub(t, "")
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", "", nil, map[string]any{})
	if st != http.StatusUnauthorized || !strings.Contains(string(raw), `"unauthorized"`) || !strings.Contains(string(raw), `"authentication_error"`) {
		t.Errorf("no key = %d %s", st, raw)
	}
}
