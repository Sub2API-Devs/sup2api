package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
)

const (
	maxErrorBody    = 64 << 10
	defaultCooldown = 60 * time.Second
)

// classify asks the account type's plugin what an upstream failure means
// and applies the answer. Under a failure policy a transport error (no
// status) is the policy's alone: there is no answer for the plugin to read.
func (c *call) classify(ctx context.Context, rt *typeRoute, acct *pluginv1.Account,
	status int, header http.Header, body []byte, transportErr string) attemptResult {
	if c.recoverUnauthorized(ctx, rt, acct, status) || c.retryRejectedSignature(ctx, rt, acct, status, body) {
		return attemptResult{kind: attemptRecovered}
	}
	var cls *pluginv1.ClassifyErrorResponse
	if status > 0 || c.failurePolicy == nil {
		cls = c.classifyWithPlugin(ctx, rt, acct, status, header, body, transportErr)
	}
	return c.applyClassification(ctx, rt, acct, status, header, body, transportErr, cls)
}

// classifyWithPlugin asks the account type's plugin what an upstream failure
// means; defaults when the call fails.
func (c *call) classifyWithPlugin(ctx context.Context, rt *typeRoute, acct *pluginv1.Account,
	status int, header http.Header, body []byte, transportErr string) *pluginv1.ClassifyErrorResponse {
	headers := execfetch.FirstHeaderValues(header)
	prefix := core.ClassifyPrefix(body)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.gw.platformTimeout())
	cls, err := rt.binding.Client.ClassifyError(cctx, &pluginv1.ClassifyErrorRequest{
		Meta: c.metaFor(rt), Account: acct, Status: int32(status), Headers: headers, BodyPrefix: prefix, TransportError: transportErr,
	})
	cancel()
	if err != nil || cls == nil {
		slog.WarnContext(ctx, "gateway: classify error failed, using defaults", "plugin", rt.binding.Plugin.Key, "err", err)
		cls = defaultClassification(status)
	}
	return cls
}

// applyClassification turns the plugin's classification of an upstream
// failure into the attempt's result: under a failure policy the policy
// decides retries and the reply, and the plugin still tells what the answer
// means for the account (CONTRACTS §69); otherwise the plugin decides.
func (c *call) applyClassification(ctx context.Context, rt *typeRoute, acct *pluginv1.Account, status int, header http.Header,
	body []byte, transportErr string, cls *pluginv1.ClassifyErrorResponse) attemptResult {
	if c.failurePolicy != nil && !c.tokenCounting() {
		res := c.classifyFailure(ctx, acct.GetId(), status, header, body, transportErr, rt.conv != nil)
		if res.err != nil {
			res.err.LocalFailure = cls.GetLocalFailure()
			res.err.PluginStatus = int(cls.GetClientStatus())
		}
		if status > 0 {
			c.applyPluginAccountState(ctx, acct.GetId(), cls)
		}
		return res
	}
	reason, failover := cls.GetReason(), false
	if !c.tokenCounting() {
		c.applyQuotaObservation(ctx, acct.GetId(), cls.GetQuota())
		reason, failover = c.applyAccountEffect(ctx, acct, status, body, transportErr, cls)
	}

	clientStatus := int(cls.GetClientStatus())
	if clientStatus == 0 {
		clientStatus = status
	}
	if clientStatus < 400 || clientStatus > 599 {
		clientStatus = http.StatusBadGateway
	}
	e := &gwError{Status: clientStatus, PluginStatus: int(cls.GetClientStatus()), Type: cls.GetClientErrorType(), Message: cls.GetClientMessage(),
		LocalFailure: cls.GetLocalFailure(), RecordType: errTypeUpstream, Code: clientErrorCode(ctx, cls.GetClientErrorCode(), rt.binding.Plugin.Key)}
	if rt.conv != nil {
		// The upstream speaks another protocol: its error body and error
		// types do not fit the endpoint's errorFormat, which always wins.
		e.Type = ""
	} else if e.Type == "" && e.Message == "" && e.Code == codeUpstreamError && len(body) > 0 {
		// Nothing the plugin said would survive rendering, so the upstream
		// body is returned verbatim. A plugin that did name a code is asking
		// for the rendered envelope instead - passing the body through would
		// throw that code away, which is the very thing client_error_code
		// exists to stop. (A rejected code leaves e.Code generic and the old
		// passthrough applies, as before this field existed.)
		e.Raw = body
	}
	if e.Message == "" {
		if transportErr != "" {
			e.Message = "upstream request failed"
		} else {
			e.Message = "upstream returned HTTP " + itoa(int64(status))
		}
	}
	c.rec.ErrorMessage = truncateUTF8(firstNonEmpty(reason, redactURLUserinfo(transportErr), e.Message), 1000)
	if !failover && cls.GetAction() == pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT {
		return attemptResult{kind: attemptReturn, err: e}
	}
	return attemptResult{kind: attemptFailover, err: e}
}

// applyAccountEffect cools down or disables the account as the plugin and the
// administrator's auto-disable rules ask (CONTRACTS §42.1). It returns the
// reason recorded for the attempt and whether the attempt must fail over
// regardless of the plugin's action (an administrator rule disabled the
// account).
func (c *call) applyAccountEffect(ctx context.Context, acct *pluginv1.Account, status int, body []byte,
	transportErr string, cls *pluginv1.ClassifyErrorResponse) (reason string, failover bool) {
	ctx = context.WithoutCancel(ctx)
	effect, reason := cls.GetAccountEffect(), cls.GetReason()
	automatic := cls.GetAutomaticState()
	if automatic != nil && automatic.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		automatic = nil
	}
	if automatic != nil {
		effect, reason = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN, automatic.GetReason()
		// A disable with a release time is applied as such; without one, or
		// when the account may not be disabled, it stays a cooldown.
		if c.pluginAutoDisable(ctx, acct.GetId(), automatic) {
			effect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED
		}
	}
	if effect == pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE {
		effect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
	}
	if status > 0 && !cls.GetLocalFailure() {
		if rule := c.autoDisable.rule(status, body, transportErr); rule != "" {
			effect, reason, failover = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE, rule, true
		}
	}
	switch effect {
	case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN:
		c.cooldown(ctx, acct.Id, time.Unix(cls.GetCooldownUntilUnix(), 0), reason)
	case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE:
		if !c.autoDisableAccount(ctx, acct.Id, reason) {
			c.cooldown(ctx, acct.Id, time.Time{}, "auto-disable off, cooling down: "+reason)
		}
	}
	return reason, failover
}

// pluginAutoDisable applies a plugin's temporary disable (automatic_state
// DISABLE with a release time, e.g. a 429 until the quota resets):
// the account is auto_disabled until then, so neither another attempt of this
// request nor a sticky session picks it, and the core's sweep makes it active
// again at the release time (CONTRACTS §69). A disable without a release time
// or with one already past is not applied here. It reports whether the
// account is disabled now.
func (c *call) pluginAutoDisable(ctx context.Context, id int64, st *pluginv1.AccountAutomaticState) bool {
	if st == nil || st.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		return false
	}
	now := c.g.now()
	var release time.Time
	switch r := st.GetRelease().(type) {
	case *pluginv1.AccountAutomaticState_UntilUnix:
		release = time.Unix(r.UntilUnix, 0)
	case *pluginv1.AccountAutomaticState_DurationSeconds:
		release = now.Add(time.Duration(r.DurationSeconds) * time.Second)
	}
	if !release.After(now) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	reason := st.GetReason()
	if reason == "" {
		reason = "disabled by the account plugin until " + release.UTC().Format(time.RFC3339)
	}
	disabled, err := c.g.d.Accounts.AutoDisableUntil(ctx, id, reason, release)
	if err != nil {
		slog.WarnContext(ctx, "gateway: disable account until release", "account", id, "err", err)
		return false
	}
	if s := c.sticky; disabled && s != nil && s.bound == id {
		if c.failurePolicy != nil {
			if !s.keep {
				c.failureState.stickyErr = c.releaseBinding(ctx, id)
			}
		} else {
			c.dropBinding(ctx, s)
		}
	}
	return disabled
}

// applyPluginAccountState is the part of a plugin's classification a
// published failure policy still takes (CONTRACTS §69): the quota the answer
// names and a temporary disable. Retries, cooldowns and the client reply stay
// the policy's.
func (c *call) applyPluginAccountState(ctx context.Context, id int64, cls *pluginv1.ClassifyErrorResponse) {
	c.applyQuotaObservation(ctx, id, cls.GetQuota())
	s := &c.failureState
	if s.blocked {
		return
	}
	if c.pluginAutoDisable(ctx, id, cls.GetAutomaticState()) {
		s.blocked, s.accountResult = true, "disabled_by_plugin"
		if n := len(s.events); n > 0 && s.events[n-1].AccountID == id {
			s.events[n-1].AccountResult = s.accountResult
			// A stream's decision is in the record already (recordStreamFailure).
			c.storeFailureEvents()
		}
	}
}

// autoDisableAccount disables the account when both the global switch and
// the account allow it, dropping a sticky binding to it. It reports whether
// the account is disabled.
func (c *call) autoDisableAccount(ctx context.Context, id int64, reason string) bool {
	if !c.autoDisable.Enabled {
		return false
	}
	disabled, err := c.g.d.Accounts.AutoDisable(ctx, id, reason)
	if err != nil {
		slog.WarnContext(ctx, "gateway: disable account", "account", id, "err", err)
		return false
	}
	if s := c.sticky; disabled && s != nil && s.bound == id {
		c.dropBinding(ctx, s)
	}
	return disabled
}

// cooldown excludes the account until the given time, or for defaultCooldown
// when it is not in the future.
func (c *call) cooldown(ctx context.Context, id int64, until time.Time, reason string) {
	if !until.After(c.g.now()) {
		until = c.g.now().Add(defaultCooldown)
	}
	if err := c.g.d.Accounts.SetCooldown(ctx, id, until, reason); err != nil {
		slog.WarnContext(ctx, "gateway: set cooldown", "account", id, "err", err)
	}
}

// defaultClassification is used when ClassifyError itself fails.
func defaultClassification(status int) *pluginv1.ClassifyErrorResponse {
	r := &pluginv1.ClassifyErrorResponse{}
	if status == 0 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status >= 500 {
		r.Action = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
	} else {
		r.Action = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
	}
	return r
}
