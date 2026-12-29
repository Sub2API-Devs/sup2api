package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	defaultHubURL        = "https://hub.codex.test"
	defaultHubAdminKey   = "cxh_adm_test_secret_key"
	deviceCreds          = `{"account_api_key":"cxh_ak_device_test_key","remote_account_id":101,"email":"dev@example.com","plan_type":"pro","chatgpt_account_id":"acct-1"}`
	codeStrongSession    = "daybreak_red_strong_session_required"
	usageLimitReason     = acctpkg.UsageLimitReason
	usagePath            = subhubclient.HubAccountUsagePath
	resetCreditsPath     = acctpkg.HubResetCreditsPath
	resetConsumePath     = acctpkg.HubResetConsumePath
	kvResetCount         = acctpkg.KVResetCountNamespace
	pollDone             = "done"
	pollPending          = "pending"
	pollExpired          = "expired"
	pollError            = "error"
	maxInterval          = 60
	outcomeReset         = "reset"
	outcomeAlreadyRedeem = "already_redeemed"
)

var (
	accountTypes = []string{TypeOAuth, TypeDevice}
	testNow      = time.Unix(1_800_000_000, 0)

	resetLockName     = acctpkg.ResetLockName
	parseResetCredits = acctpkg.ParseResetCredits
	liftUsageLimit    = acctpkg.LiftUsageLimit
)

type consumeBody struct {
	RedeemRequestID string `json:"redeem_request_id"`
	CreditID        string `json:"credit_id,omitempty"`
}

var testManifest = func() []byte {
	b, err := os.ReadFile("../../manifest.json")
	if err != nil {
		panic(err)
	}
	return b
}()

func mustPlugin(hubBase string) *Plugin {
	p, err := New(testManifest)
	if err != nil {
		panic(err)
	}
	st := persona.DefaultSettings()
	st.HubBaseURL = hubBase
	st.HubAPIKey = defaultHubAdminKey
	p.settings.Store(st)
	return p
}

func newTestPlugin(hubBase string) *Plugin {
	p := mustPlugin(hubBase)
	p.now = func() time.Time { return testNow }
	return p
}

func startPlugin(t *testing.T, p *Plugin) *pluginsdktest.Harness {
	t.Helper()
	st := p.Settings()
	cfg := map[string]any{}
	if st.HubBaseURL != "" {
		cfg["hub_base_url"] = st.HubBaseURL
	}
	if st.HubAPIKey != "" {
		cfg["hub_api_key"] = st.HubAPIKey
	}
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Manifest: testManifest,
		Config:   cfg,
		SDK:      []pluginsdk.Option{pluginsdk.WithInfo("codex", Version)},
	})
	h.Host.ExecuteHTTPFunc = sendFetch
	h.Host.SendPluginRequestFunc = func(ctx context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return sendFetch(ctx, &pluginv1.ExecutionHTTPRequest{
			Method:  in.GetMethod(),
			Url:     in.GetUrl(),
			Headers: in.GetHeaders(),
			Body:    in.GetBody(),
		})
	}
	return h
}

func sendFetch(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	req, err := http.NewRequestWithContext(ctx, in.GetMethod(), in.GetUrl(), bytes.NewReader(in.GetBody()))
	if err != nil {
		return nil, err
	}
	for k, v := range in.GetHeaders() {
		req.Header.Set(k, v)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return &pluginv1.ExecutionHTTPResponse{TransportError: "execution HTTP request failed"}, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return &pluginv1.ExecutionHTTPResponse{Status: int32(resp.StatusCode), Body: body}, nil
}

func wsTurn(rawBody []byte) []byte {
	model := gjson.GetBytes(rawBody, "model").Str
	if model == "" {
		model = "gpt-6-sol"
	}
	b, _ := json.Marshal(map[string]any{
		"type":             "response.create",
		"model":            model,
		"prompt_cache_key": "ws-conv-1",
		"input":            []map[string]any{{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": "hello"}}}},
	})
	return b
}

func resetCountKey(id int64) string { return strconv.FormatInt(id, 10) }

func (p *Plugin) usedUpUntil(in *pluginv1.ClassifyErrorRequest, now time.Time) (time.Time, bool) {
	quota, err := acctpkg.QuotaHeadersFromManifest(testManifest)
	if err != nil {
		panic(err)
	}
	return acctpkg.UsedUpUntil(quota, in, now)
}

func (p *Plugin) loadResetCounts(ctx context.Context, ids []int64) map[string]ResetCount {
	counts, _ := p.acct.LoadResetCounts(ctx, ids)
	return counts
}

func (p *Plugin) storeResetCount(ctx context.Context, id int64, n int) {
	p.acct.StoreResetCount(ctx, id, n)
}

func account(typ, creds string) *pluginv1.Account {
	return &pluginv1.Account{Id: 7, Platform: "openai", Type: typ, CredentialsJson: creds}
}

func mustJSON(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
}

func mustData(t *testing.T, raw []byte, v any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	mustJSON(t, raw, &env)
	if len(env.Data) == 0 {
		t.Fatalf("no data in %s", raw)
	}
	mustJSON(t, env.Data, v)
}

// loggingHost is a host with a logger of its own.
type loggingHost struct {
	pluginsdk.Host
	log *slog.Logger
}

func (h loggingHost) Logger() *slog.Logger { return h.log }

// doWithProxyTicket is h.Do with a proxy ticket the host answers with the proxy at 127.0.0.1:port.
func doWithProxyTicket(t *testing.T, h *pluginsdktest.Harness, path string, port int32, body any) *pluginv1.HTTPResponse {
	t.Helper()
	h.Host.ProxyTickets = map[string]*pluginv1.AccountProxy{"ticket-1": {Id: 1, Protocol: "http", Host: "127.0.0.1", Port: port}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Host.Serve(1)()
	e := h.Host.BeginRoute()
	defer e.End()
	r, err := h.HTTP.HandleHTTP(context.Background(), &pluginv1.HTTPRequest{
		Caller: &pluginv1.Caller{UserId: 1}, Method: http.MethodPost, Path: path, RoutePath: path, Body: raw, ExecutionToken: e.Token(),
		Headers: map[string]*pluginv1.HeaderValues{subhubclient.HeaderProxyTicket: {Values: []string{"ticket-1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
