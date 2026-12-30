package httpapi_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

const budgetMessage = "in-flight request body budget exceeded"

// serveWithBodyBudget serves env's hub as hubmain does, within a budget of 1 MB.
func serveWithBodyBudget(t *testing.T, env *hubTestEnv) {
	t.Helper()
	cfg := &subhubconfig.Config{MaxBodyMB: subhubconfig.DefaultMaxBodyMB, MaxInflightBodyMB: 1}
	env.httpSrv = httptest.NewServer(hubhttp.LimitInflightBodies(env.apiSrv.Handler(), cfg))
	t.Cleanup(env.httpSrv.Close)
}

func assertBudgetError(t *testing.T, raw []byte) {
	t.Helper()
	e := gjson.GetBytes(raw, "error")
	if e.Get("message").Str != budgetMessage || e.Get("type").Str != "server_error" || e.Get("code").Str != "service_unavailable" {
		t.Fatalf("error = %s", raw)
	}
}

func TestBodyBudgetOnHTTP(t *testing.T) {
	env := bootHubTestEnv(t)
	serveWithBodyBudget(t, env)
	_, ak := importTestAccount(t, env, loginTestAdmin(t, env), nil)
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("prompt", strings.Repeat("x", 2<<20))
	_ = mw.Close()
	big := `{"model":"gpt-5.4-codex","stream":true,"input":"` + strings.Repeat("x", 2<<20) + `"}`
	for path, body := range map[string]struct{ contentType, data string }{
		"/v1/responses":          {"application/json", big},
		"/v1/images/generations": {"application/json", big},
		"/v1/images/edits":       {mw.FormDataContentType(), form.String()},
	} {
		for _, declared := range []bool{true, false} {
			req, _ := http.NewRequest(http.MethodPost, env.httpSrv.URL+path, strings.NewReader(body.data))
			req.Header.Set("Authorization", "Bearer "+ak)
			req.Header.Set("Content-Type", body.contentType)
			if !declared {
				req.ContentLength = -1
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var raw bytes.Buffer
			_, _ = raw.ReadFrom(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" {
				t.Fatalf("%s declared=%v: %d %v %s", path, declared, resp.StatusCode, resp.Header, raw.Bytes())
			}
			assertBudgetError(t, raw.Bytes())
		}
	}
	for range 3 {
		if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
			"model": "gpt-5.4-codex", "stream": true, "input": strings.Repeat("x", 700<<10)}); st != http.StatusOK {
			t.Fatalf("within the budget: %d %s", st, raw)
		}
	}
}

// A turn without room is refused with an error event, on the first frame and later ones, and the connection goes on.
// Each turn holds its bytes until it is sent: more than one budget passes through a connection.
func TestBodyBudgetOnWebSocket(t *testing.T) {
	for name, seed := range map[string]string{"direct": "", "pre-init": preInitTurn} {
		t.Run(name, func(t *testing.T) {
			env := bootHubTestEnv(t)
			serveWithBodyBudget(t, env)
			_, ak := enableTierWS(t, env)
			c := dialTierWS(t, env, ak, seed)
			c.conn.SetReadLimit(-1)
			refuse := func() {
				t.Helper()
				c.send(convTurn("conv-a", strings.Repeat("x", 2<<20), ""))
				raw := c.until("error")
				if gjson.GetBytes(raw, "status").Int() != http.StatusServiceUnavailable {
					t.Fatalf("error event = %s", raw)
				}
				assertBudgetError(t, raw)
			}
			refuse()
			for range 2 {
				c.send(convTurn("conv-a", strings.Repeat("y", 700<<10), ""))
				c.until("response.completed")
			}
			refuse()
			c.send(convTurn("conv-a", "three", ""))
			c.until("response.completed")
			if frames, _ := env.upstream.recordedWSFrames(); len(frames) != 3 {
				t.Fatalf("%d turns reached the upstream, want 3", len(frames))
			}
		})
	}
}
