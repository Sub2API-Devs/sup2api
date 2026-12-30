package subhubclient

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	statusOverloaded = 529

	maxReasonDetailBytes = 200
	// sideEffectTimeout bounds what a verdict stores besides its answer.
	sideEffectTimeout = 2 * time.Second

	accountUnavailableMessage = "upstream account temporarily unavailable"
	serviceUnavailableMessage = "upstream service temporarily unavailable"
	requestFailedMessage      = "upstream request failed"
)

// Classifier turns a failed answer of a hub into the verdict for the account
// and the request. The hub has already told apart whose fault a failure is, so
// the status code and error.code decide everything:
//
//	400, 404, 405, 409, 410, 413,
//	    415, 422                   the request's fault: returned as it is
//	4xx invalid_request            the same, but for 401, 402, 403, 408, 426 and 429
//	404 account_not_found          disabled 30 days
//	401 upstream_auth_rejected,
//	    token_revoked,
//	    invalid_api_key            disabled 30 days; so with 409 upstream_auth_rejected
//	                               or auth_rejected
//	401 otherwise                  cooldown 5 minutes (DisableUnknown401: disabled)
//	403 account_banned             disabled 365 days, AppealURL kept in Issues
//	403 verification_required      disabled 30 days, VerifyURL kept in Issues
//	403 account_key_required,
//	    cross_account_denied       disabled 30 days
//	403 otherwise                  another account, no penalty
//	503 local_capacity             another account, no penalty
//	426, local_ws_capacity,
//	    websocket_disabled         another account, no penalty
//	429 account_quota_exhausted    disabled until the quota resets (default 1 hour)
//	429 model_quota_exhausted      the model alone is blocked in ModelGate
//	429 otherwise                  cooldown (Retry-After or the reset time, at most 1 hour;
//	                               default 15 seconds, growing to 5 minutes)
//	502 proxy_error                cooldown (1 minute, growing to 30 minutes; longer when
//	                               Retry-After says so, at most 30 minutes), not the
//	                               account's failure
//	503 local_bridge_unavailable,
//	    upstream_refresh_transient,
//	    account_load_failed,
//	    service_unavailable        as 5xx, but not the account's failure
//	5xx otherwise                  cooldown (Retry-After, default 10 seconds, at most 10 minutes)
//
// Everything but the first two lines is retried on another account. An error frame
// inside a stream has no status, or a 500 or 502 of the core when it was read
// while converting or collecting the stream; its code stands for one.
//
// The core applies a disable only when it carries a release time in the next
// 366 days, so every disable here has one.
//
// The zero value of every field but Identity is usable. A Classifier must not
// be copied after its first use.
type Classifier struct {
	Identity Identity
	// ModelGate receives per-model limits; without one they only fail over.
	ModelGate *ModelGate
	// Issues keeps the links of bans and verifications for the console.
	Issues *AccountIssueStore
	// CustomClassifier, when set, is asked first; true means its answer is
	// final. Hub names and keys are still removed from it.
	CustomClassifier func(ctx context.Context, in *pluginv1.ClassifyErrorRequest, parsed StandardError, now time.Time) (*pluginv1.ClassifyErrorResponse, bool)
	// DisableUnknown401 disables the account for 30 days on a 401 without a
	// known code as well.
	DisableUnknown401 bool

	once    sync.Once
	traces  hubTraces
	backoff *backoff
}

func (c *Classifier) init() {
	c.once.Do(func() { c.traces, c.backoff = newHubTraces(c.Identity), newBackoff() })
}

// ForgetAccount starts the growing cooldowns of the account over, once its
// credentials or proxy changed, its block was lifted or it was deleted.
func (c *Classifier) ForgetAccount(accountID int64) {
	c.init()
	c.backoff.forget(accountID)
}

// Classify answers PlatformService.ClassifyError.
func (c *Classifier) Classify(ctx context.Context, in *pluginv1.ClassifyErrorRequest, now time.Time) *pluginv1.ClassifyErrorResponse {
	c.init()
	f := newFailure(in, now)
	if c.CustomClassifier != nil {
		if resp, ok := c.CustomClassifier(ctx, in, f.err, now); ok && resp != nil {
			return c.sanitize(resp, in)
		}
	}
	v := c.judge(&f)
	c.record(ctx, &f, v)
	return c.sanitize(c.response(&f, v), in)
}

// failure is one failed answer as the rules read it.
type failure struct {
	in     *pluginv1.ClassifyErrorRequest
	err    StandardError
	status int // the answer's, or for an error frame what its code stands for
	now    time.Time
	// partial: the body was cut short, err is what came before the cut.
	partial bool
	// framed: the error came inside a stream, so status is what its code stands for.
	framed bool
}

func newFailure(in *pluginv1.ClassifyErrorRequest, now time.Time) failure {
	f := failure{in: in, status: int(in.GetStatus()), now: now}
	f.err, f.partial = parseStandardError(in.GetBodyPrefix())
	// A hub answers 409 when an account's authorization was rejected while
	// another change of it was in flight.
	if f.status == http.StatusConflict && f.err.Code == codeAuthRejected {
		f.err.Code = CodeUpstreamAuthRejected
	}
	coded := codeStatus[f.err.Code]
	// While it converts or collects a stream, the core reports an error frame
	// with a 500 or 502 of its own. A hub sends no code of a 4xx with those.
	f.framed = f.status == 0 ||
		(f.status == http.StatusInternalServerError || f.status == http.StatusBadGateway) && coded >= 400 && coded < 500
	if f.framed || f.status == http.StatusConflict && f.err.Code == CodeUpstreamAuthRejected {
		f.status = coded
	}
	return f
}

// codeAuthRejected is another name of CodeUpstreamAuthRejected.
const codeAuthRejected = "auth_rejected"

// codeStatus is the status a hub sends each code with.
var codeStatus = map[string]int{
	CodeInvalidRequest:           http.StatusBadRequest,
	CodeContentPolicyViolation:   http.StatusBadRequest,
	CodeUpstreamAuthRejected:     http.StatusUnauthorized,
	CodeTokenRevoked:             http.StatusUnauthorized,
	CodeInvalidAPIKey:            http.StatusUnauthorized,
	CodeAccountBanned:            http.StatusForbidden,
	CodeVerificationRequired:     http.StatusForbidden,
	CodeAccountKeyRequired:       http.StatusForbidden,
	CodeCrossAccountDenied:       http.StatusForbidden,
	CodeAccountNotFound:          http.StatusNotFound,
	CodeLocalCapacity:            http.StatusServiceUnavailable,
	CodeLocalWSCapacity:          http.StatusUpgradeRequired,
	CodeWebSocketDisabled:        http.StatusUpgradeRequired,
	CodeAccountQuotaExhausted:    http.StatusTooManyRequests,
	CodeModelQuotaExhausted:      http.StatusTooManyRequests,
	CodeRateLimited:              http.StatusTooManyRequests,
	CodeProxyError:               http.StatusBadGateway,
	CodeUpstreamBadGateway:       http.StatusBadGateway,
	CodeUpstreamUnavailable:      http.StatusServiceUnavailable,
	CodeLocalBridgeUnavailable:   http.StatusServiceUnavailable,
	CodeUpstreamRefreshTransient: http.StatusServiceUnavailable,
	CodeAccountLoadFailed:        http.StatusServiceUnavailable,
	CodeServiceUnavailable:       http.StatusServiceUnavailable,
	CodeProxySyncRejected:        http.StatusServiceUnavailable,
	CodeServerOverloaded:         statusOverloaded,
}

// accountID is the account the request ran on.
func (f *failure) accountID() int64 {
	return cmp.Or(f.in.GetAccount().GetId(), f.in.GetMeta().GetAccountId())
}

// retryAfter is when the reported limit is over, def from now when the answer
// does not say.
func (f *failure) retryAfter(def time.Duration) time.Time {
	d, ok := recovery(f.in.GetHeaders(), f.err, f.now)
	if !ok {
		d = def
	}
	return f.now.Add(d)
}

// retryAfterCapped is retryAfter at most maxDur from now, for cooldowns that
// are to stay short whatever a proxy on the way answers.
func (f *failure) retryAfterCapped(def, maxDur time.Duration) time.Time {
	until := f.retryAfter(def)
	if limit := f.now.Add(maxDur); until.After(limit) {
		return limit
	}
	return until
}

// detail is the reason shown on the account row: what happened, then the
// hub's words.
func (f *failure) detail(what string) string {
	if f.status > 0 {
		what = fmt.Sprintf("%s (HTTP %d)", what, f.status)
	}
	msg := cmp.Or(f.err.Message, f.in.GetTransportError())
	if msg == "" {
		return what
	}
	return what + ": " + textutil.Clip(RedactSecrets(msg), maxReasonDetailBytes)
}

// clientCodeRE is what the core accepts as client_error_code.
var clientCodeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// response writes v out.
func (c *Classifier) response(f *failure, v verdict) *pluginv1.ClassifyErrorResponse {
	resp := &pluginv1.ClassifyErrorResponse{
		Action:          pluginv1.ClassifyErrorResponse_ACTION_FAILOVER,
		Reason:          f.detail(v.reason),
		ClientErrorType: clientErrorType(f),
		ClientMessage:   cmp.Or(v.clientMessage, f.err.Message),
		LocalFailure:    v.local,
	}
	if v.toClient {
		resp.Action = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
	}
	if v.toClient || f.framed || v.clientStatus != 0 {
		resp.ClientStatus = int32(cmp.Or(v.clientStatus, f.status))
	}
	if clientCodeRE.MatchString(f.err.Code) {
		resp.ClientErrorCode = f.err.Code
	}
	if v.toClient && (f.err == (StandardError{}) || f.partial && f.err.Message == "") {
		// The message was not read from the body: without a type and a code
		// of ours the core returns all of it verbatim.
		resp.ClientErrorType, resp.ClientErrorCode = "", ""
	}
	if !v.cooldown.IsZero() {
		resp.AccountEffect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
		resp.CooldownUntilUnix = ceilUnix(v.cooldown)
	}
	resp.AutomaticState = v.automaticState(resp.Reason)
	return resp
}

func clientErrorType(f *failure) string {
	switch {
	case f.status == http.StatusUnauthorized:
		return "authentication_error"
	case f.status == http.StatusForbidden:
		return "permission_error"
	case f.status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case f.status == 0 || f.status >= 500:
		return "server_error"
	case strings.HasSuffix(f.err.Type, "_error"):
		return f.err.Type
	}
	return "invalid_request_error"
}

// ceilUnix rounds up, so that a time shortly ahead is not already past in
// whole seconds.
func ceilUnix(t time.Time) int64 {
	if t.Nanosecond() > 0 {
		return t.Unix() + 1
	}
	return t.Unix()
}

// record stores what the verdict leaves behind. It is best effort: the answer
// to the core does not wait for a store that is down.
func (c *Classifier) record(ctx context.Context, f *failure, v verdict) {
	id := f.accountID()
	if id <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sideEffectTimeout)
	defer cancel()
	message := RedactSecrets(c.traces.hideKeys(f.err.Message))
	if v.issue && c.Issues != nil {
		err := c.Issues.SaveUpstreamIssue(ctx, id, AccountIssue{
			Code: f.err.Code, Message: message, VerifyURL: f.err.VerifyURL, AppealURL: f.err.AppealURL, DetectedAtUnix: f.now.Unix(),
		})
		if err != nil {
			c.Issues.host.warn(ctx, "save the account issue", "account_id", id, "code", f.err.Code, "error", err.Error())
		}
	}
	if !v.modelUntil.IsZero() && c.ModelGate != nil {
		for _, model := range f.limitedModels() {
			c.ModelGate.RecordCooldown(ctx, id, model, v.modelUntil, message)
		}
	}
}

// limitedModels are the names to block for a per-model limit. The core asks
// CheckModelAvailability about the model the account maps the client's to, but
// RequestMeta.Model is the client's. A hub echoes the mapped name; one that
// names another model means that one as well.
func (f *failure) limitedModels() []string {
	named := strings.TrimSpace(f.err.Model)
	requested := mapAccountModel(f.in.GetAccount(), f.in.GetMeta().GetModel())
	if named == "" || named == requested {
		// Not mapped once more: "b" of {"a": "b", "b": "c"} is not "c".
		return []string{requested}
	}
	mapped := mapAccountModel(f.in.GetAccount(), named)
	if mapped == named {
		return []string{named}
	}
	return []string{mapped, named}
}

// mapAccountModel is the model the core sends upstream for model on acct.
func mapAccountModel(acct *pluginv1.Account, model string) string {
	model = strings.TrimSpace(model)
	if to := strings.TrimSpace(acct.GetProperties().GetModelMapping()[model]); to != "" {
		return to
	}
	return model
}

// sanitize keeps the hub out of what clients read, and its keys out of what
// administrators read.
func (c *Classifier) sanitize(resp *pluginv1.ClassifyErrorResponse, in *pluginv1.ClassifyErrorRequest) *pluginv1.ClassifyErrorResponse {
	resp.Reason = c.traces.hideKeys(resp.GetReason())
	if st := resp.GetAutomaticState(); st != nil {
		st.Reason = c.traces.hideKeys(st.GetReason())
	}
	resp.ClientMessage = RedactSecrets(c.traces.hide(resp.GetClientMessage()))
	if c.traces.in(resp.GetClientErrorCode()) {
		resp.ClientErrorCode = ""
	}
	if resp.GetClientMessage() == "" && c.traces.in(string(in.GetBodyPrefix())) {
		// The core would return the body itself.
		resp.ClientMessage = requestFailedMessage
	}
	return resp
}
