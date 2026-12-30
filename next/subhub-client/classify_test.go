package subhubclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const day = 24 * time.Hour

func classifyRequest(st int, body string, headers map[string]string) *pluginv1.ClassifyErrorRequest {
	return &pluginv1.ClassifyErrorRequest{
		Meta: &pluginv1.RequestMeta{Model: "req-model"}, Account: &pluginv1.Account{Id: 7},
		Status: int32(st), BodyPrefix: []byte(body), Headers: headers,
	}
}

func TestClassifierVerdicts(t *testing.T) {
	const (
		toClient = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
		failover = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
	)
	type want struct {
		action       pluginv1.ClassifyErrorResponse_Action
		cooldown     time.Duration
		disableFor   time.Duration
		disableUntil time.Duration
		clientStatus int
		message      string
		local        bool
	}
	retry := func(v string) map[string]string { return map[string]string{"retry-after": v} }
	for name, tc := range map[string]struct {
		status  int
		body    string
		headers map[string]string
		want    want
	}{
		"400":                      {400, errorBody(CodeInvalidRequest, "bad field"), nil, want{action: toClient, clientStatus: 400, message: "bad field"}},
		"400 content policy":       {400, errorBody(CodeContentPolicyViolation, "blocked"), nil, want{action: toClient, clientStatus: 400, message: "blocked"}},
		"400 with an account code": {400, errorBody(CodeAccountBanned, "m"), nil, want{action: toClient, clientStatus: 400, message: "m"}},
		"404":                      {404, errorBody("model_not_found", "no model"), nil, want{action: toClient, clientStatus: 404, message: "no model"}},
		"405":                      {405, ``, nil, want{action: toClient, clientStatus: 405}},
		"413":                      {413, `too large`, nil, want{action: toClient, clientStatus: 413}},
		"415":                      {415, ``, nil, want{action: toClient, clientStatus: 415}},
		"422":                      {422, ``, nil, want{action: toClient, clientStatus: 422}},
		"404 account":              {404, errorBody(CodeAccountNotFound, "gkh_ak_x"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: accountUnavailableMessage}},

		"401 rejected":    {401, errorBody(CodeUpstreamAuthRejected, "expired"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: "expired"}},
		"401 revoked":     {401, errorBody(CodeTokenRevoked, "revoked"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: "revoked"}},
		"401 key":         {401, errorBody(CodeInvalidAPIKey, "bad gkh_ak_1"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: accountUnavailableMessage}},
		"401 unknown":     {401, ``, nil, want{action: failover, cooldown: 5 * time.Minute}},
		"409 rejected":    {409, errorBody(CodeUpstreamAuthRejected, "expired"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: "expired"}},
		"409 alias":       {409, errorBody("auth_rejected", "expired"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: "expired"}},
		"409 other":       {409, ``, nil, want{action: toClient, clientStatus: 409}},
		"410":             {410, errorBody("gone", "file expired"), nil, want{action: toClient, clientStatus: 410, message: "file expired"}},
		"416 invalid":     {416, errorBody(CodeInvalidRequest, "range"), nil, want{action: toClient, clientStatus: 416, message: "range"}},
		"416":             {416, ``, nil, want{action: failover}},
		"402 invalid":     {402, errorBody(CodeInvalidRequest, "pay"), nil, want{action: failover, message: "pay"}},
		"408 invalid":     {408, errorBody(CodeInvalidRequest, "slow"), nil, want{action: failover, message: "slow"}},
		"403 invalid":     {403, errorBody(CodeInvalidRequest, "x"), nil, want{action: failover, message: "x"}},
		"403 banned":      {403, errorBody(CodeAccountBanned, "tos"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 365 * day, message: accountUnavailableMessage}},
		"403 verify":      {403, errorBody(CodeVerificationRequired, "verify"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: accountUnavailableMessage}},
		"403 no key":      {403, errorBody(CodeAccountKeyRequired, "x"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: accountUnavailableMessage}},
		"403 cross":       {403, errorBody(CodeCrossAccountDenied, "x"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, message: accountUnavailableMessage}},
		"403 unknown":     {403, `<html>`, nil, want{action: failover}},
		"426":             {426, ``, nil, want{action: failover, local: true}},
		"429 capacity":    {429, errorBody(CodeLocalCapacity, "full"), retry("9"), want{action: failover, local: true, message: "full"}},
		"503 capacity":    {503, errorBody(CodeLocalCapacity, "full"), retry("1"), want{action: failover, local: true, message: "full"}},
		"503 ws disabled": {503, errorBody(CodeWebSocketDisabled, "off"), nil, want{action: failover, local: true, message: "off"}},

		"429 account":           {429, errorBody(CodeAccountQuotaExhausted, "used up"), retry("7200"), want{action: failover, cooldown: 2 * time.Hour, disableUntil: 2 * time.Hour, message: "used up"}},
		"429 account default":   {429, errorBody(CodeAccountQuotaExhausted, "used up"), nil, want{action: failover, cooldown: time.Hour, disableUntil: time.Hour, message: "used up"}},
		"429 account body time": {429, `{"error":{"code":"account_quota_exhausted","resets_at":1800000600}}`, nil, want{action: failover, cooldown: 10 * time.Minute, disableUntil: 10 * time.Minute}},
		"429 account too long":  {429, errorBody(CodeAccountQuotaExhausted, ""), retry("99999999999999999999999"), want{action: failover, cooldown: 7 * day, disableUntil: 365 * day}},
		"429 model":             {429, errorBody(CodeModelQuotaExhausted, "model used up"), retry("60"), want{action: failover, local: true, message: "model used up"}},
		"429 rate":              {429, errorBody(CodeRateLimited, "slow"), nil, want{action: failover, cooldown: 15 * time.Second, message: "slow"}},
		"429 rate header":       {429, ``, retry("40"), want{action: failover, cooldown: 40 * time.Second}},

		"429 rate too long":    {429, errorBody(CodeRateLimited, "slow"), retry("31536000"), want{action: failover, cooldown: time.Hour, message: "slow"}},
		"429 unknown too long": {429, ``, retry("31536000"), want{action: failover, cooldown: time.Hour}},
		"502 proxy too long":   {502, errorBody(CodeProxyError, "proxy"), retry("31536000"), want{action: failover, cooldown: 30 * time.Minute, local: true, message: "proxy"}},
		"503 too long":         {503, errorBody(CodeUpstreamUnavailable, "down"), retry("31536000"), want{action: failover, cooldown: 10 * time.Minute, message: "down"}},
		"503 body too long":    {503, `{"error":{"code":"upstream_unavailable","resets_in_seconds":31536000}}`, nil, want{action: failover, cooldown: 10 * time.Minute}},

		"502 proxy":        {502, errorBody(CodeProxyError, "proxy"), nil, want{action: failover, cooldown: time.Minute, local: true, message: "proxy"}},
		"502 proxy header": {502, errorBody(CodeProxyError, "proxy"), retry("90"), want{action: failover, cooldown: 90 * time.Second, local: true, message: "proxy"}},
		"502 html":         {502, `<!doctype html>`, nil, want{action: failover, cooldown: 10 * time.Second}},
		"503":              {503, errorBody(CodeUpstreamUnavailable, "down"), retry("20"), want{action: failover, cooldown: 20 * time.Second, message: "down"}},
		"503 bridge":       {503, errorBody(CodeLocalBridgeUnavailable, "socket"), nil, want{action: failover, cooldown: 10 * time.Second, local: true, message: serviceUnavailableMessage}},
		"503 refresh":      {503, errorBody(CodeUpstreamRefreshTransient, "x"), nil, want{action: failover, cooldown: 10 * time.Second, local: true, message: serviceUnavailableMessage}},
		"503 load":         {503, errorBody(CodeAccountLoadFailed, "db"), nil, want{action: failover, cooldown: 10 * time.Second, local: true, message: serviceUnavailableMessage}},
		"503 service":      {503, errorBody(CodeServiceUnavailable, "db"), nil, want{action: failover, cooldown: 10 * time.Second, local: true, message: serviceUnavailableMessage}},
		"503 proxy sync":   {503, errorBody(CodeProxySyncRejected, "x"), nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 30 * day, local: true, message: accountUnavailableMessage}},
		"503 overloaded":   {503, errorBody(CodeServerOverloaded, "busy"), nil, want{action: failover, cooldown: 10 * time.Second, clientStatus: 529, message: "busy"}},
		"529":              {529, ``, nil, want{action: failover, cooldown: 10 * time.Second, clientStatus: 529}},
		"500":              {500, ``, nil, want{action: failover, cooldown: 10 * time.Second}},

		"no answer":           {0, ``, nil, want{action: failover, cooldown: 10 * time.Second, local: true, message: serviceUnavailableMessage}},
		"frame: banned":       {0, `{"response":{"error":{"code":"account_banned"}}}`, nil, want{action: failover, cooldown: 5 * time.Minute, disableFor: 365 * day, clientStatus: 403, message: accountUnavailableMessage}},
		"frame: load failed":  {0, errorBody(CodeAccountLoadFailed, "db"), nil, want{action: failover, cooldown: 10 * time.Second, local: true, clientStatus: 503, message: serviceUnavailableMessage}},
		"frame: policy":       {0, errorBody(CodeContentPolicyViolation, "blocked"), nil, want{action: toClient, clientStatus: 400, message: "blocked"}},
		"frame: capacity":     {0, errorBody(CodeLocalCapacity, "full"), nil, want{action: failover, local: true, clientStatus: 503, message: "full"}},
		"frame: ws capacity":  {0, errorBody(CodeLocalWSCapacity, "full"), nil, want{action: failover, local: true, clientStatus: 426, message: "full"}},
		"500 capacity":        {500, errorBody(CodeLocalCapacity, "full"), nil, want{action: failover, local: true, message: "full"}},
		"502 capacity":        {502, errorBody(CodeLocalCapacity, "full"), nil, want{action: failover, local: true, message: "full"}},
		"frame: rate limited": {0, errorBody(CodeRateLimited, "slow"), nil, want{action: failover, cooldown: 15 * time.Second, clientStatus: 429, message: "slow"}},
	} {
		t.Run(name, func(t *testing.T) {
			resp := (&Classifier{Identity: newID}).Classify(t.Context(), classifyRequest(tc.status, tc.body, tc.headers), testNow)
			got := want{action: resp.GetAction(), clientStatus: int(resp.GetClientStatus()), message: resp.GetClientMessage(), local: resp.GetLocalFailure()}
			switch resp.GetAccountEffect() {
			case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN:
				got.cooldown = time.Unix(resp.GetCooldownUntilUnix(), 0).Sub(testNow)
			case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE:
				t.Error("ACCOUNT_EFFECT_DISABLE is a mere cooldown to the core")
			}
			if st := resp.GetAutomaticState(); st != nil {
				if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE || st.GetReason() == "" {
					t.Errorf("automatic state %v", st)
				}
				got.disableFor = time.Duration(st.GetDurationSeconds()) * time.Second
				if until := st.GetUntilUnix(); until != 0 {
					got.disableUntil = time.Unix(until, 0).Sub(testNow)
				}
				// What the core accepts.
				if d := got.disableFor + got.disableUntil; d <= 0 || d > 366*day {
					t.Errorf("release %v from now", d)
				}
			}
			if got != tc.want {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			if resp.GetReason() == "" || len(resp.GetReason()) > 1000 {
				t.Errorf("reason %q", resp.GetReason())
			}
		})
	}
}

// The core reads a stream itself when it converts it (500) or collects it (502): an error frame is judged as the one of
// a stream that is passed on (0). A 5xx code, or none, keeps what the core said.
func TestClassifierJudgesFramesAlike(t *testing.T) {
	judge := func(st int, code string) *pluginv1.ClassifyErrorResponse {
		return (&Classifier{Identity: newID}).Classify(t.Context(), classifyRequest(st, errorBody(code, "m"), nil), testNow)
	}
	for _, code := range []string{CodeAccountBanned, CodeVerificationRequired, CodeUpstreamAuthRejected, CodeTokenRevoked, CodeAccountQuotaExhausted,
		CodeModelQuotaExhausted, CodeRateLimited, CodeInvalidRequest, CodeContentPolicyViolation, CodeAccountNotFound} {
		want := judge(0, code)
		for _, st := range []int{http.StatusInternalServerError, http.StatusBadGateway} {
			if got := judge(st, code); !proto.Equal(got, want) {
				t.Errorf("%s with %d\ngot  %v\nwant %v", code, st, got, want)
			}
		}
	}
	for _, code := range []string{CodeProxyError, CodeUpstreamBadGateway, "unheard_of"} {
		for _, st := range []int{http.StatusInternalServerError, http.StatusBadGateway} {
			if got := judge(st, code); got.GetClientStatus() != 0 || !strings.Contains(got.GetReason(), fmt.Sprintf("HTTP %d", st)) {
				t.Errorf("%s with %d: %v", code, st, got)
			}
		}
	}
	// 503 is no status the core makes up.
	if got := judge(http.StatusServiceUnavailable, CodeAccountBanned); got.GetAutomaticState() != nil {
		t.Errorf("503: %v", got)
	}
}

func TestClassifierDisablesUnknown401WhenAsked(t *testing.T) {
	c := &Classifier{Identity: newID, DisableUnknown401: true}
	if d := c.Classify(t.Context(), classifyRequest(401, ``, nil), testNow).GetAutomaticState().GetDurationSeconds(); d != int64(30*day/time.Second) {
		t.Fatalf("disabled for %d s", d)
	}
}

// A limit over within the current second must not be in the past already.
func TestClassifierRoundsReleaseUp(t *testing.T) {
	now := testNow.Add(900 * time.Millisecond)
	resp := (&Classifier{Identity: newID}).Classify(t.Context(), classifyRequest(429, errorBody(CodeAccountQuotaExhausted, ""), map[string]string{"Retry-After": "1"}), now)
	if until := resp.GetAutomaticState().GetUntilUnix(); until != testNow.Unix()+2 {
		t.Fatalf("until %d, want %d", until, testNow.Unix()+2)
	}
}

func TestClassifierRecordsModelCooldown(t *testing.T) {
	for name, tc := range map[string]struct{ body, model string }{
		"named by the hub": {`{"error":{"code":"model_quota_exhausted","model":"hub-model","message":"no gkh_ak_1"}}`, "hub-model"},
		"of the request":   {errorBody(CodeModelQuotaExhausted, "x"), "req-model"},
	} {
		h := newFakeHost()
		gate := NewModelGate(h.fn(), "")
		gate.now = func() time.Time { return testNow }
		c := &Classifier{Identity: newID, ModelGate: gate}
		c.Classify(t.Context(), classifyRequest(429, tc.body, nil), testNow)
		blocked, until, reason := gate.Check(t.Context(), 7, tc.model, 0)
		if !blocked || until != testNow.Add(5*time.Minute).Unix() || strings.Contains(reason, "gkh_ak_1") {
			t.Errorf("%s: blocked %v until %d: %s", name, blocked, until, reason)
		}
		if blocked, _, _ := gate.Check(t.Context(), 7, "another", 0); blocked {
			t.Errorf("%s: another model is blocked", name)
		}
	}
}

// The core asks about the model the account maps the client's to.
func TestClassifierRecordsMappedModelCooldown(t *testing.T) {
	quota := func(model string) string {
		return `{"error":{"code":"model_quota_exhausted","message":"x","model":"` + model + `"}}`
	}
	for name, tc := range map[string]struct {
		body    string
		mapping map[string]string
		blocked []string
		free    []string
	}{
		"not named":           {body: errorBody(CodeModelQuotaExhausted, "x")},
		"named as mapped":     {body: quota("mapped-b")},
		"named as the client": {body: quota(" client-a "), blocked: []string{"client-a"}},
		"named as mapped, which is mapped itself": {body: quota("mapped-b"),
			mapping: map[string]string{"client-a": "mapped-b", "mapped-b": "mapped-c"}, free: []string{"mapped-c"}},
		"another model": {body: quota("client-z"), mapping: map[string]string{"client-a": "mapped-b", "client-z": "mapped-z"},
			blocked: []string{"client-z", "mapped-z"}, free: []string{"mapped-b"}},
	} {
		h := newFakeHost()
		gate := NewModelGate(h.fn(), "")
		gate.now = func() time.Time { return testNow }
		in := classifyRequest(429, tc.body, nil)
		in.Meta.Model = "client-a"
		if tc.mapping == nil {
			tc.mapping = map[string]string{"client-a": "mapped-b"}
		}
		if name != "another model" {
			tc.blocked = append(tc.blocked, "mapped-b")
		}
		in.Account.Properties = &pluginv1.AccountProperties{ModelMapping: tc.mapping}
		(&Classifier{Identity: newID, ModelGate: gate}).Classify(t.Context(), in, testNow)

		want := map[string]pluginv1.ModelAvailability_State{"mapped-other": pluginv1.ModelAvailability_AVAILABLE}
		for _, m := range tc.blocked {
			want[m] = pluginv1.ModelAvailability_UNAVAILABLE
		}
		for _, m := range tc.free {
			want[m] = pluginv1.ModelAvailability_AVAILABLE
		}
		ask := &pluginv1.CheckModelAvailabilityRequest{}
		for m := range want {
			ask.Candidates = append(ask.Candidates, &pluginv1.ModelAvailabilityCandidate{AccountId: 7, Model: m, ClientModel: "client-a"})
		}
		for _, r := range gate.EvaluateCandidates(t.Context(), ask, testNow).GetResults() {
			if r.GetState() != want[r.GetModel()] {
				t.Errorf("%s: %s is %v", name, r.GetModel(), r.GetState())
			}
		}
	}
}

func TestClassifierSavesIssue(t *testing.T) {
	h := newFakeHost()
	c := &Classifier{Identity: newID, Issues: NewAccountIssueStore(h.fn(), "")}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // a client that went away does not lose it
	c.Classify(ctx, classifyRequest(403, `{"error":{"code":"verification_required","message":"verify","verify_url":"https://v.test/1"}}`, nil), testNow)
	var got AccountIssue
	if err := json.Unmarshal([]byte(h.kv.raw(KVAccountIssueNamespace, "7")), &got); err != nil {
		t.Fatal(err)
	}
	if want := (AccountIssue{Code: CodeVerificationRequired, Message: "verify", VerifyURL: "https://v.test/1", DetectedAtUnix: testNow.Unix()}); got != want {
		t.Fatalf("saved %+v, want %+v", got, want)
	}

	// Neither a missing account nor a KV that is down changes the verdict.
	in := classifyRequest(403, errorBody(CodeAccountBanned, "tos"), nil)
	h.kv.err = errors.New("kv down")
	if c.Classify(t.Context(), in, testNow).GetAutomaticState() == nil || !strings.Contains(h.logs.String(), "kv down") {
		t.Error("a failed save changed the verdict or was not logged")
	}
	in.Account = nil
	if c.Classify(t.Context(), in, testNow).GetAutomaticState() == nil {
		t.Error("no disable without an account id")
	}
}

func TestClassifierCustom(t *testing.T) {
	c := &Classifier{Identity: newID}
	c.CustomClassifier = func(_ context.Context, _ *pluginv1.ClassifyErrorRequest, e StandardError, _ time.Time) (*pluginv1.ClassifyErrorResponse, bool) {
		if e.Code != "special" {
			return nil, false
		}
		return &pluginv1.ClassifyErrorResponse{
			ClientMessage: "Grok Hub (grok-hub) refused gkh_ak_abc-1 and GKH_ADM_2 at http://u:p@h/", Reason: "key gkh_adm_9",
			AutomaticState: &pluginv1.AccountAutomaticState{Reason: "key gkh_adm_9"},
		}, true
	}
	resp := c.Classify(t.Context(), classifyRequest(400, errorBody("special", ""), nil), testNow)
	if want := "upstream (upstream) refused [REDACTED] and [REDACTED] at http://***@h/"; resp.GetClientMessage() != want {
		t.Errorf("message %q, want %q", resp.GetClientMessage(), want)
	}
	if want := "key [REDACTED]"; resp.GetReason() != want || resp.GetAutomaticState().GetReason() != want {
		t.Errorf("reasons %q, %q", resp.GetReason(), resp.GetAutomaticState().GetReason())
	}
	if resp := c.Classify(t.Context(), classifyRequest(400, ``, nil), testNow); resp.GetClientStatus() != 400 {
		t.Errorf("the rules did not take over: %v", resp)
	}
}

// The core returns the body itself when a verdict names nothing: it must not
// when the body names the hub.
func TestClassifierHidesHubInRawBody(t *testing.T) {
	c := &Classifier{Identity: newID}
	if m := c.Classify(t.Context(), classifyRequest(413, `<h1>grok-hub: too large</h1>`, nil), testNow).GetClientMessage(); m != requestFailedMessage {
		t.Errorf("message %q", m)
	}
	resp := c.Classify(t.Context(), classifyRequest(413, `too large`, nil), testNow)
	if resp.GetClientMessage()+resp.GetClientErrorType()+resp.GetClientErrorCode() != "" {
		t.Errorf("an ordinary body is not passed through: %v", resp)
	}
}

func TestParseStandardError(t *testing.T) {
	for body, want := range map[string]StandardError{
		`{"error":{"message":"m","type":"t","code":"c","model":"x","verify_url":"v","appeal_url":"a","resets_at":1800000000,"resets_in_seconds":1.5}}`: {
			Message: "m", Type: "t", Code: "c", Model: "x", VerifyURL: "v", AppealURL: "a", ResetsAt: 1800000000, ResetsInSeconds: 1.5},
		`{"response":{"error":{"code":"c"}}}`:                      {Code: "c"},
		`{"error":null,"response":{"error":{"code":"c"}}}`:         {Code: "c"},
		`{"error":"text"}`:                                         {Message: "text"},
		`{"detail":"text"}`:                                        {Message: "text"},
		`{"detail":{"code":"c","message":"m"}}`:                    {Code: "c", Message: "m"},
		`{"code":429,"message":"m"}`:                               {Code: "429", Message: "m"},
		`{"error":{"code":null,"message":["x"],"resets_at":"no"}}`: {},
		`{"error":{"resets_at":1800000000000}}`:                    {ResetsAt: 1800000000},
		`{"error":{"resets_at":"2027-01-15T08:00:00Z"}}`:           {ResetsAt: 1800000000},
		`{"error":{"resets_at":-5,"resets_in_seconds":"30"}}`:      {ResetsInSeconds: 30},
		`["error"]`: {},
		``:          {},
	} {
		if got := ParseStandardError([]byte(body)); got != want {
			t.Errorf("%s\ngot  %+v\nwant %+v", body, got, want)
		}
	}
}

// The core passes on the first 4096 bytes of a body.
func TestParseStandardErrorCutShort(t *testing.T) {
	for body, want := range map[string]StandardError{
		`{"error":{"code":"c"`:                                      {Code: "c"},
		`{"error":{"code":"c","message":"half a mess`:               {Code: "c"},
		`{"error":{"code":"c","message":"half \\`:                   {Code: "c"},
		`{"error" : {"code" : "c" , "type"`:                         {Code: "c"},
		`{"code":"c","verify_url":"v","model":"mo`:                  {Code: "c", VerifyURL: "v"},
		`{"type":"error","error":{"type":"t","code":"c","x":{"y":[`: {Type: "t", Code: "c"},
		`{"response":{"id":"r","error":{"code":"c","m`:              {Code: "c"},
		`{"error":{"resets_at":1800000000,"x`:                       {ResetsAt: 1800000000},
		`{"error":{"code":"c","resets_at":1800`:                     {Code: "c"}, // digits are missing
		`{"error":{"code":"c"},"x":"`:                               {Code: "c"},
		`{"error":{"code":"c",}`:                                    {}, // wrong, not cut
		`{"error":{"code":"c"}} x`:                                  {},
		`{"error":"half`:                                            {},
		`{`:                                                         {},
		`<html>`:                                                    {},
	} {
		if got := ParseStandardError([]byte(body)); got != want {
			t.Errorf("%s\ngot  %+v\nwant %+v", body, got, want)
		}
	}
}

func TestClassifierReadsCutBody(t *testing.T) {
	const url = "https://v.test/1"
	body := `{"error":{"code":"verification_required","verify_url":"` + url + `","message":"` + strings.Repeat("x", 5000) + `"}}`
	h := newFakeHost()
	c := &Classifier{Identity: newID, Issues: NewAccountIssueStore(h.fn(), "")}
	if c.Classify(t.Context(), classifyRequest(403, body[:4096], nil), testNow).GetAutomaticState() == nil {
		t.Error("the account is not disabled")
	}
	if issue, _, _ := c.Issues.GetIssue(t.Context(), 7); issue.VerifyURL != url {
		t.Errorf("issue %+v", issue)
	}

	// The core has the whole message of a request's fault: it returns it.
	body = strings.ReplaceAll(body, CodeVerificationRequired, CodeInvalidRequest)
	resp := c.Classify(t.Context(), classifyRequest(400, body[:4096], nil), testNow)
	if resp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT ||
		resp.GetClientMessage()+resp.GetClientErrorType()+resp.GetClientErrorCode() != "" {
		t.Errorf("the body is not passed through: %v", resp)
	}
}

func TestParseRetryAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"30": 30 * time.Second, " 30 ": 30 * time.Second, "0": 0, "-5": 0, "soon": 0, "": 0,
		"99999999999": 365 * day, "99999999999999999999999": 365 * day,
		testNow.Add(time.Hour).UTC().Format(http.TimeFormat):  time.Hour,
		testNow.Add(time.Hour).UTC().Format(time.RFC1123Z):    time.Hour,
		testNow.Add(-time.Hour).UTC().Format(http.TimeFormat): 0,
		testNow.Add(1000 * day).UTC().Format(http.TimeFormat): 365 * day,
	} {
		got, ok := ParseRetryAfter(map[string]string{"rEtry-aFter": v}, testNow)
		if ok != (want > 0) || ok && got != want {
			t.Errorf("%q: %v, %v; want %v", v, got, ok, want)
		}
	}
	// Retry-After, then resets_at, then resets_in_seconds.
	e := StandardError{ResetsAt: testNow.Unix() + 20, ResetsInSeconds: 30}
	if d, _ := recovery(map[string]string{"Retry-After": "10"}, e, testNow); d != 10*time.Second {
		t.Errorf("header: %v", d)
	}
	if d, _ := recovery(nil, e, testNow); d != 20*time.Second {
		t.Errorf("resets_at: %v", d)
	}
	e.ResetsAt = testNow.Unix() - 1
	if d, _ := recovery(nil, e, testNow); d != 30*time.Second {
		t.Errorf("past resets_at: %v", d)
	}
	if _, ok := recovery(nil, StandardError{}, testNow); ok {
		t.Error("a time out of nothing")
	}
}

func TestLookupPartialString(t *testing.T) {
	long := strings.Repeat("x", 5000)
	for body, want := range map[string]string{
		`{"k":"v"}`:                        "v",
		`{"error":{"k":"v"}}`:              "v",
		`{"response":{"error":{"k":"v"}}}`: "v",
		`{"k":"top","error":{"k":"v"}}`:    "top",
		`{"response":{"id":"r","error":{"k":"v","message":"` + long: "v",
		`{"error":{"k":"v","message":"` + long:                      "v",
		`{"error":{"message":"` + long:                              "",
		`{"response":{"k":"v"}}`:                                    "",
		`<html>`:                                                    "",
		``:                                                          "",
	} {
		if got := LookupPartialString([]byte(body), "k"); got != want {
			t.Errorf("%.60s: %q, want %q", body, got, want)
		}
	}
}
