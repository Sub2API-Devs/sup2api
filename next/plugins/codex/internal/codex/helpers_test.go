package codex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

const (
	authClaim               = "https://api.openai.com/auth"
	codeStrongSession       = "daybreak_red_strong_session_required"
	usageLimitReason        = acctpkg.UsageLimitReason
	usagePath               = acctpkg.UsagePath
	resetCreditsPath        = acctpkg.ResetCreditsPath
	resetConsumePath        = acctpkg.ResetConsumePath
	kvDevice                = acctpkg.KVDeviceNamespace
	kvCodex                 = acctpkg.KVCodexNamespace
	kvResetCount            = acctpkg.KVResetCountNamespace
	pollDone                = "done"
	pollPending             = "pending"
	pollExpired             = "expired"
	pollError               = "error"
	maxInterval             = 60
	deviceTTL               = 15 * time.Minute
	outcomeReset            = "reset"
	outcomeAlreadyRedeemed  = "already_redeemed"
	maxFutureUUIDv7SkewMs   = codexprim.MaxFutureUUIDv7SkewMs
	wsResponsesLiteKey      = "ws_request_header_x_openai_internal_codex_responses_lite"
	wsStreamRequestStartKey = "x-codex-ws-stream-request-start-ms"
)

type (
	Credentials = acctpkg.Credentials
	credentials = acctpkg.Credentials
	identity    = acctpkg.JWTIdentity
)

type agent struct {
	UserAgent  string
	Originator string
}

type formPair struct {
	key, val string
}

type codexSession struct {
	State    string `json:"state"`
	Verifier string `json:"code_verifier"`
}

type consumeBody struct {
	RedeemRequestID string `json:"redeem_request_id"`
	CreditID        string `json:"credit_id,omitempty"`
}

var (
	// testNow is the fixed clock of the tests.
	testNow = time.Unix(1_800_000_000, 0)

	isUUIDv4                   = codexprim.IsUUIDv4
	installationID             = codexprim.AccountInstallationID
	parseUUIDBytes             = codexprim.ParseUUIDBytes
	formatUUIDBytes            = codexprim.FormatUUID
	putUUIDv7TimestampMs       = codexprim.PutUUIDv7UnixMs
	threadContentUUIDv5        = wiredisguise.ThreadContentUUIDv5
	formatCodexUserAgent       = persona.FormatCodexUserAgent
	isLegacyDefaultUserAgent   = persona.IsLegacyDefaultUserAgent
	upgradeFirstPartyUserAgent = persona.UpgradeFirstPartyUserAgent
	pkceChallenge              = acctpkg.PKCEChallenge
	parseCallback              = acctpkg.ParseCallback
	pollLockName               = acctpkg.PollLockName
	resetLockName              = acctpkg.ResetLockName
	parseResetCredits          = acctpkg.ParseResetCredits
	liftUsageLimit             = acctpkg.LiftUsageLimit
	parseIdentity              = acctpkg.ParseJWTIdentity
	tokenExpiry                = acctpkg.TokenExpiry
)

var legacyDefaultUserAgents = func() map[string]bool {
	m := make(map[string]bool)
	for _, ua := range persona.LegacyDefaultUserAgents() {
		m[ua] = true
	}
	return m
}()

func defaultUserAgent() string { return persona.DefaultUserAgent }

func isLinuxUserAgent(ua string) bool { return codexprim.IsLinuxUserAgent(ua) }

func encodeOrderedForm(pairs []formPair) []byte {
	conv := make([]acctpkg.FormPair, len(pairs))
	for i, p := range pairs {
		conv[i] = acctpkg.FormPair{Key: p.key, Val: p.val}
	}
	return acctpkg.EncodeOrderedForm(conv)
}

func explicitSandboxForUserAgent(ua string) string {
	_, exp := wiredisguise.SandboxForUserAgent(ua)
	return exp
}

func legacyInstallationID(acc *pluginv1.Account) string {
	c, _ := acctpkg.ParseCredentials(acc.GetCredentialsJson())
	return c.EffectiveInstallationID(acc.GetId())
}

func extractUUIDv7TimestampMs(b [16]byte) int64 {
	return int64(b[0])<<40 | int64(b[1])<<32 | int64(b[2])<<24 |
		int64(b[3])<<16 | int64(b[4])<<8 | int64(b[5])
}

func canonicalUUIDv7(s string) (string, bool) {
	b, ver, ok := codexprim.ParseUUIDBytes(s)
	if !ok || ver != 7 || extractUUIDv7TimestampMs(b) < codexprim.MinPlausibleUUIDv7Ms {
		return "", false
	}
	return codexprim.FormatUUID(b), true
}

func splitClientItemID(raw string) (string, string, bool) {
	trimmed := strings.TrimSpace(raw)
	for _, pfx := range []string{"msg_input_", "msg_subagent_", "msg_", "fco_", "ctco_", "mtco_", "lsco_", "tso_", "lsh_", "at_"} {
		if after, ok := strings.CutPrefix(trimmed, pfx); ok {
			if _, ver, valid := codexprim.ParseUUIDBytes(after); valid && (ver == 5 || ver == 7) {
				return pfx, strings.ToLower(after), true
			}
		}
	}
	return "", "", false
}

func resetCountKey(id int64) string { return strconv.FormatInt(id, 10) }

func (p *Plugin) agent(c credentials) agent {
	a := c.ResolveAgent(p.Settings())
	return agent{UserAgent: a.UserAgent, Originator: a.Originator}
}

func (p *Plugin) usedUpUntil(in *pluginv1.ClassifyErrorRequest, now time.Time) (time.Time, bool) {
	return acctpkg.UsedUpUntil(p.quota, in, now)
}

func (p *Plugin) loadResetCounts(ctx context.Context, ids []int64) map[string]ResetCount {
	counts, _ := p.acct.LoadResetCounts(ctx, ids)
	return counts
}

func (p *Plugin) storeResetCount(ctx context.Context, id int64, n int) {
	p.acct.StoreResetCount(ctx, id, n)
}

func (p *Plugin) buildResponsesPayload(c credentials, accountID, apiKeyID int64, rawBody []byte) (map[string]string, []byte, error) {
	return p.buildResponsesPayloadWithHeaders(c, accountID, apiKeyID, nil, rawBody)
}

func (p *Plugin) buildResponsesPayloadWithHeaders(
	c credentials,
	accountID, apiKeyID int64,
	inboundHeaders map[string]string,
	rawBody []byte,
) (map[string]string, []byte, error) {
	return p.buildResponsesPayloadForClient(c, accountID, apiKeyID, "", inboundHeaders, rawBody, true)
}

func (p *Plugin) buildResponsesPayloadForClient(
	c credentials,
	accountID, apiKeyID int64,
	clientProtocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
	emulateClient bool,
) (map[string]string, []byte, error) {
	return p.buildPayloadWithForceSalted(c, accountID, apiKeyID, clientProtocol, inboundHeaders, rawBody, emulateClient, false, false)
}

func (p *Plugin) buildPayloadWithForceSalted(
	c credentials,
	accountID, apiKeyID int64,
	clientProtocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
	emulateClient, ws, forceSalted bool,
) (map[string]string, []byte, error) {
	u, err := p.sim.SimulateUpstream(context.Background(), clientsim.UpstreamInput{
		Credentials:    c,
		AccountID:      accountID,
		ApiKeyID:       apiKeyID,
		ClientProtocol: clientProtocol,
		InboundHeaders: inboundHeaders,
		RawBody:        rawBody,
		EmulateClient:  emulateClient,
		WebSocket:      ws,
		ForceSalted:    forceSalted,
	})
	if err != nil {
		return nil, nil, err
	}
	built, err := u.Build()
	if err != nil {
		return nil, nil, err
	}
	hdrs := make(map[string]string, len(built.GetHeaders()))
	for k, v := range built.GetHeaders() {
		if v != "" {
			hdrs[k] = v
		}
	}
	return hdrs, built.GetBody(), nil
}

// fakeJWT builds an unsigned JWT with the given claims (the plugin never
// verifies signatures).
func fakeJWT(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"none"}`)) + "." + enc.EncodeToString(b) + ".sig"
}

// idToken is an id_token with email, account id and plan.
func idToken(email, accountID, plan string) string {
	return fakeJWT(map[string]any{
		"email": email,
		authClaim: map[string]any{
			"chatgpt_account_id": accountID,
			"chatgpt_plan_type":  plan,
		},
	})
}

// testEndpoints point every service root at base.
func testEndpoints(base string) Endpoints { return Endpoints{Auth: base, ChatGPT: base} }

// startPlugin runs p in the SDK harness with a fake host (in-memory KV)
// that knows the plugin's manifest.
func startPlugin(t *testing.T, p *Plugin) *pluginsdktest.Harness {
	t.Helper()
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: testManifest, SDK: []pluginsdk.Option{pluginsdk.WithInfo("codex", Version)}})
	h.Host.ExternalServices = []string{"auth.openai.com", "chatgpt.com", "ab.chatgpt.com", "127.0.0.1", "auth.example"}
	h.Host.ExecuteHTTPFunc = sendFetch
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

const testTicket = "sealed-proxy-ticket"

var startBody = map[string]string{"proxy_ticket": testTicket}

var testManifest = func() []byte {
	b, err := os.ReadFile("../../manifest.json")
	if err != nil {
		panic(err)
	}
	return b
}()

func mustPlugin(ep Endpoints) *Plugin {
	p, err := NewWithEndpoints(ep, testManifest)
	if err != nil {
		panic(err)
	}
	return p
}

func newTestPlugin(ep Endpoints) *Plugin {
	p := mustPlugin(ep)
	p.now = func() time.Time { return testNow }
	return p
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
