package subhubclient

import (
	"net/http"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// How each verdict's reason on the account row starts. ClearIssueAndRestore
// takes one as the prefix of the blocks to lift.
const (
	ReasonAccountBanned        = "Upstream account banned / 上游账号已被封禁"
	ReasonVerificationRequired = "Upstream account verification required / 上游账号需要二次验证"
	ReasonAuthRejected         = "Upstream authorization expired or revoked / 上游授权已失效，请重新授权"
	ReasonCredentialRejected   = "Upstream account credential rejected / 上游拒绝了账号凭证，请重新授权"
	ReasonAccountQuota         = "Upstream account quota exhausted / 上游账号额度已用尽"
	ReasonProxySyncRejected    = "Account proxy rejected by Hub / 账号代理被 Hub 拒绝"
)

const (
	banDisable        = maxRecovery
	credentialDisable = 30 * 24 * time.Hour

	unknownAuthCooldown = 5 * time.Minute
	quotaDefault        = time.Hour
	modelQuotaDefault   = 5 * time.Minute
	rateLimitCooldown   = 15 * time.Second
	proxyCooldown       = time.Minute
	serverCooldown      = 10 * time.Second
	// A Retry-After beyond these comes from a broken proxy or upstream: it
	// must not keep a healthy account out for days.
	maxRateLimitCooldown = time.Hour
	maxProxyCooldown     = 30 * time.Minute
	maxServerCooldown    = 10 * time.Minute
	// maxFallbackCooldown bounds the cooldown that stands in for a timed
	// disable.
	maxFallbackCooldown = 7 * 24 * time.Hour
)

// verdict is what a failure means. Its zero value retries the request on
// another account and leaves this one alone.
type verdict struct {
	reason        string
	toClient      bool // the request's fault: no retry
	clientStatus  int
	clientMessage string // instead of the hub's
	local         bool   // not the account's failure
	issue         bool   // kept for the console

	cooldown time.Time
	// disableFor and disableUntil disable the account; cooldown then holds
	// where automatic disables are off.
	disableFor   time.Duration
	disableUntil time.Time
	modelUntil   time.Time
}

func (v verdict) automaticState(reason string) *pluginv1.AccountAutomaticState {
	st := &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_DISABLE, Reason: reason}
	switch {
	case v.disableFor > 0:
		st.Release = &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: int64(v.disableFor / time.Second)}
	case !v.disableUntil.IsZero():
		st.Release = &pluginv1.AccountAutomaticState_UntilUnix{UntilUnix: ceilUnix(v.disableUntil)}
	default:
		return nil
	}
	return st
}

// judge applies the table at Classifier.
func (c *Classifier) judge(f *failure) verdict {
	switch f.err.Code {
	case CodeLocalCapacity, CodeLocalWSCapacity, CodeWebSocketDisabled:
		return capacityVerdict()
	case CodeProxySyncRejected:
		v := credentialVerdict(f, ReasonProxySyncRejected, accountUnavailableMessage)
		v.local = true
		return v
	}
	switch f.status {
	case http.StatusNotFound:
		if f.err.Code == CodeAccountNotFound {
			return credentialVerdict(f, ReasonCredentialRejected, accountUnavailableMessage)
		}
		return requestVerdict()
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusConflict, http.StatusGone,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return requestVerdict()
	case http.StatusUnauthorized:
		return c.unauthorizedVerdict(f)
	case http.StatusForbidden:
		return forbiddenVerdict(f)
	case http.StatusUpgradeRequired:
		return capacityVerdict()
	case http.StatusTooManyRequests:
		return c.limitVerdict(f)
	}
	if f.status == 0 || f.status >= 500 {
		return c.serverVerdict(f)
	}
	if f.err.Code == CodeInvalidRequest && f.status != http.StatusPaymentRequired && f.status != http.StatusRequestTimeout {
		return requestVerdict()
	}
	return verdict{reason: "upstream refused the request / 上游拒绝了请求"}
}

func requestVerdict() verdict {
	return verdict{reason: "upstream rejected the request, not the account / 上游拒绝了请求，与账号无关", toClient: true}
}

func capacityVerdict() verdict {
	return verdict{reason: "no free connection on this account / 账号没有空闲的连接槽", local: true}
}

func credentialVerdict(f *failure, reason, clientMessage string) verdict {
	return verdict{reason: reason, clientMessage: clientMessage,
		disableFor: credentialDisable, cooldown: f.now.Add(unknownAuthCooldown)}
}

func (c *Classifier) unauthorizedVerdict(f *failure) verdict {
	switch f.err.Code {
	case CodeUpstreamAuthRejected, CodeTokenRevoked:
		return credentialVerdict(f, ReasonAuthRejected, "")
	case CodeInvalidAPIKey:
		return credentialVerdict(f, ReasonCredentialRejected, accountUnavailableMessage)
	}
	if c.DisableUnknown401 {
		return credentialVerdict(f, ReasonAuthRejected, "")
	}
	return verdict{reason: "upstream rejected the authorization / 上游拒绝了授权", cooldown: f.now.Add(unknownAuthCooldown)}
}

func forbiddenVerdict(f *failure) verdict {
	switch f.err.Code {
	case CodeAccountBanned:
		v := credentialVerdict(f, ReasonAccountBanned, accountUnavailableMessage)
		v.disableFor, v.issue = banDisable, true
		return v
	case CodeVerificationRequired:
		v := credentialVerdict(f, ReasonVerificationRequired, accountUnavailableMessage)
		v.issue = true
		return v
	case CodeAccountKeyRequired, CodeCrossAccountDenied:
		return credentialVerdict(f, ReasonCredentialRejected, accountUnavailableMessage)
	}
	return verdict{reason: "upstream refused the account, unknown reason / 上游拒绝了账号，原因未知"}
}

func (c *Classifier) limitVerdict(f *failure) verdict {
	switch f.err.Code {
	case CodeAccountQuotaExhausted:
		until := f.retryAfter(quotaDefault)
		cooldown := until
		if limit := f.now.Add(maxFallbackCooldown); cooldown.After(limit) {
			cooldown = limit
		}
		return verdict{reason: ReasonAccountQuota, disableUntil: until, cooldown: cooldown}
	case CodeModelQuotaExhausted:
		// Counting it against the account would let a failure policy
		// disable one whose other models still work.
		return verdict{reason: "model quota exhausted on this account / 账号的该模型额度已用尽",
			local: true, modelUntil: f.retryAfter(modelQuotaDefault)}
	}
	v := verdict{reason: "upstream rate limit / 上游限流", cooldown: f.retryAfterCapped(0, maxRateLimitCooldown)}
	if !v.cooldown.After(f.now) {
		v.cooldown = c.backoff.next(backoffKey{f.accountID(), backoffRateLimit}, rateLimitBackoff, time.Time{}, f.now)
	}
	return v
}

func (c *Classifier) serverVerdict(f *failure) verdict {
	v := verdict{reason: "upstream unavailable / 上游暂时不可用", cooldown: f.retryAfterCapped(serverCooldown, maxServerCooldown)}
	switch f.err.Code {
	case CodeProxyError:
		v.reason, v.local = "account proxy failed / 账号代理故障", true
		v.cooldown = c.backoff.next(backoffKey{f.accountID(), backoffProxy}, proxyBackoff, f.retryAfterCapped(0, maxProxyCooldown), f.now)
	case CodeLocalBridgeUnavailable, CodeUpstreamRefreshTransient, CodeAccountLoadFailed, CodeServiceUnavailable:
		v.local, v.clientMessage = true, serviceUnavailableMessage
	}
	if f.status == 0 {
		// The hub itself was not reached.
		v.local, v.clientMessage = true, serviceUnavailableMessage
	}
	if f.status == statusOverloaded || f.err.Code == CodeServerOverloaded {
		v.clientStatus = statusOverloaded
	}
	return v
}
