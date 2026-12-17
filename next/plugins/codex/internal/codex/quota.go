package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// Usage windows of both account types (CONTRACTS §44.3, §105,
// docs/PLUGIN-CODEX.md §13, §38). The ChatGPT Codex backend reports them in
// the x-codex-{primary,secondary}-* headers of its answers; manifest.json
// declares those headers by window length (windowMinutes) on both types, and
// the core samples them from every response. ClassifyError reads the same
// declarations from the plugin's own manifest: the header names live in
// manifest.json only.
//
// A console force refresh (and the refresh after a spent official reset,
// resetcredits.go) also asks GET /backend-api/wham/usage, as the official
// TUI's /status does (quota.query, no autoRefresh: never on a timer). The
// plugin only describes the request; the core sends it like every request of
// the account, through the plugin's sub2api-codex-cli transport bridge
// (clitransport, CONTRACTS §143), which puts the headers in the official
// order (codex-cli http_client.rs WHAM_USAGE_HEADER_ORDER).

const (
	// usagePath is the Codex usage endpoint under the ChatGPT root.
	usagePath = "/backend-api/wham/usage"
	// lunaReserveHeader is sent by the official TUI on its usage query
	// (golden-0.174.0 codex-tui/ws-limit).
	lunaReserveHeader = "x-openai-codex-luna-reserve"
	// maxResetUnix is 9999-12-31T23:59:59Z.
	maxResetUnix = 253402300799
	// maxResetAfter bounds a believable reset_after_seconds (400 days, as
	// manifest.ParseQuotaReset's delta format).
	maxResetAfter = 400 * 24 * 3600
)

// usageWindowKeys are the windows manifest.json labels (5 hours, weekly): a
// successful query that does not report one of them marks it unknown, so a
// window the backend no longer reports never keeps an old value.
var usageWindowKeys = []string{"5h", "7d"}

// quotaHeaders returns the codex_device quota headers that manifestJSON, the
// plugin's own manifest, declares.
func quotaHeaders(manifestJSON []byte) ([]manifest.QuotaHeader, error) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return nil, fmt.Errorf("codex: read the manifest: %w", err)
	}
	for _, t := range m.AccountTypes {
		if t.ID == TypeDevice && t.Quota != nil && len(t.Quota.Headers) > 0 {
			return t.Quota.Headers, nil
		}
	}
	return nil, errors.New("codex: the manifest declares no codex_device quota headers")
}

// usedUpUntil returns the latest reset of the usage windows a 429 shows used
// up: at least 100 % with a reset after now. Any window counts. ok is false
// for any other status and when no window is used up with a known reset.
func (p *Plugin) usedUpUntil(in *pluginv1.ClassifyErrorRequest, now time.Time) (until time.Time, ok bool) {
	if in.GetStatus() != http.StatusTooManyRequests {
		return until, false
	}
	get := func(name string) string { return in.GetHeaders()[strings.ToLower(name)] }
	for _, w := range manifest.ReadQuotaHeaders(p.quota, get, now) {
		if w.Utilization >= 100 && w.ResetsAt != nil && w.ResetsAt.After(now) && w.ResetsAt.After(until) {
			until = *w.ResetsAt
		}
	}
	return until, !until.IsZero()
}

// BuildQuotaRequest implements pluginsdk.QuotaReader: GET
// <chatgpt>/backend-api/wham/usage with the headers the official TUI sends
// on it (golden-0.174.0 codex-tui/ws-limit): the account's User-Agent, its
// bearer token and ChatGPT account, x-openai-codex-luna-reserve: 1 and
// accept: */*; no originator. FedRAMP accounts add x-openai-fedramp as on
// every backend request. The bridge adds accept-encoding and orders them.
func (p *Plugin) BuildQuotaRequest(_ context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	acc := in.GetAccount()
	if !knownType(acc.GetType()) {
		return nil, status.Errorf(codes.InvalidArgument, "unknown account type %q", acc.GetType())
	}
	c, err := parseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "cannot read the credentials / 无法解析凭证: "+err.Error())
	}
	if c.AccessToken == "" {
		return nil, status.Error(codes.FailedPrecondition, "the account has no access_token; authorize it again / 账号没有 access_token，请重新授权")
	}
	h := p.backendHeaders(c)
	h[lunaReserveHeader] = "1"
	return &pluginv1.BuildQuotaRequestResponse{Method: http.MethodGet, Url: p.ep.ChatGPT + usagePath, Headers: h}, nil
}

// usageWindow is one window of the wham/usage answer; nil fields were absent
// or null.
type usageWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds *float64 `json:"limit_window_seconds"`
	ResetAfterSeconds  *float64 `json:"reset_after_seconds"`
	ResetAt            *float64 `json:"reset_at"`
}

// usageResponse is the part of GET /backend-api/wham/usage the plugin reads.
// An unused slot is null; rate_limit itself may be null.
type usageResponse struct {
	RateLimit *struct {
		Allowed         *bool        `json:"allowed"`
		LimitReached    *bool        `json:"limit_reached"`
		PrimaryWindow   *usageWindow `json:"primary_window"`
		SecondaryWindow *usageWindow `json:"secondary_window"`
	} `json:"rate_limit"`
	ResetCredits *struct {
		AvailableCount *int `json:"available_count"`
	} `json:"rate_limit_reset_credits"`
}

// quotaWindow is the core's window for u, keyed by its length as the
// passive headers are (manifest.QuotaWindowKey: 300 minutes "5h", 10080
// "7d"); ok is false for a window without a usable length. The reset is
// reset_at (Unix seconds, milliseconds above 1e11), else now +
// reset_after_seconds, else unknown; a missing used_percent is
// utilization_unknown. No status: the backend reports none (as the headers).
func (u *usageWindow) quotaWindow(now time.Time) (*pluginv1.QuotaWindow, bool) {
	if u == nil || u.LimitWindowSeconds == nil {
		return nil, false
	}
	minutes := *u.LimitWindowSeconds / 60
	if math.IsNaN(minutes) || math.IsInf(minutes, 0) {
		return nil, false
	}
	key := manifest.QuotaWindowKey(strconv.FormatInt(int64(math.Round(minutes)), 10))
	if key == "" {
		return nil, false
	}
	w := &pluginv1.QuotaWindow{Key: key}
	if v := u.UsedPercent; v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 {
		w.Utilization = *v
	} else {
		w.UtilizationUnknown = true
	}
	switch {
	case u.ResetAt != nil && *u.ResetAt > 0 && !math.IsInf(*u.ResetAt, 0):
		at := *u.ResetAt
		if at > 1e11 {
			at /= 1000
		}
		w.ResetsAtUnix = int64(at)
	case u.ResetAfterSeconds != nil && *u.ResetAfterSeconds >= 0 && *u.ResetAfterSeconds <= maxResetAfter:
		w.ResetsAtUnix = now.Add(time.Duration(*u.ResetAfterSeconds * float64(time.Second))).Unix()
	}
	if w.ResetsAtUnix > maxResetUnix {
		w.ResetsAtUnix = 0
	}
	return w, true
}

// moreUsedWindow reports whether a is more used than b, as the core keeps
// the more used of two header windows of one length
// (manifest.ReadQuotaHeaders): a higher utilization (a known one beats an
// unknown one), then a later reset.
func moreUsedWindow(a, b *pluginv1.QuotaWindow) bool {
	if a.UtilizationUnknown != b.UtilizationUnknown {
		return !a.UtilizationUnknown
	}
	if a.Utilization != b.Utilization {
		return a.Utilization > b.Utilization
	}
	return a.ResetsAtUnix > b.ResetsAtUnix
}

// windows reads both slots whichever order they come in. Two windows of one
// length keep the more used; 5h and 7d that the answer does not report
// (null slots, a null rate_limit) come back utilization_unknown, so the
// force refresh replaces an old value (the core merges windows by key,
// CONTRACTS §44.1) instead of leaving it.
func (r usageResponse) windows(now time.Time) []*pluginv1.QuotaWindow {
	var out []*pluginv1.QuotaWindow
	if r.RateLimit != nil {
		for _, u := range []*usageWindow{r.RateLimit.PrimaryWindow, r.RateLimit.SecondaryWindow} {
			w, ok := u.quotaWindow(now)
			if !ok {
				continue
			}
			dup := false
			for i, o := range out {
				if o.Key == w.Key {
					dup = true
					if moreUsedWindow(w, o) {
						out[i] = w
					}
				}
			}
			if !dup {
				out = append(out, w)
			}
		}
	}
	for _, key := range usageWindowKeys {
		found := false
		for _, w := range out {
			found = found || w.Key == key
		}
		if !found {
			out = append(out, &pluginv1.QuotaWindow{Key: key, UtilizationUnknown: true})
		}
	}
	return out
}

// recovered reports whether the answer shows the usage back under its
// limits: limit_reached false (and not refused), at least one window
// reported, and every reported window with a used_percent under 100. A
// window without a used_percent proves nothing, so it keeps the account as
// it is.
func (r usageResponse) recovered() bool {
	rl := r.RateLimit
	if rl == nil || rl.LimitReached == nil || *rl.LimitReached || (rl.Allowed != nil && !*rl.Allowed) {
		return false
	}
	seen := false
	for _, u := range []*usageWindow{rl.PrimaryWindow, rl.SecondaryWindow} {
		if u == nil {
			continue
		}
		if u.UsedPercent == nil || math.IsNaN(*u.UsedPercent) || *u.UsedPercent >= 100 {
			return false
		}
		seen = true
	}
	return seen
}

// ParseQuotaResponse implements pluginsdk.QuotaReader. 401/403 are
// AUTH_REJECTED, every other failure TRANSIENT: the core records it on the
// snapshot (the console shows it) and never cools down or disables the
// account for it. A readable answer also caches the account's official reset
// count when it carries one (resetcache.go).
func (p *Plugin) ParseQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	token := ""
	if c, err := parseCredentials(in.GetAccount().GetCredentialsJson()); err == nil {
		token = c.AccessToken
	}
	st := in.GetStatus()
	switch {
	case st == 0:
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "cannot reach the usage endpoint / 无法连接用量接口: "+snippet(in.GetTransportError(), token)), nil
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, usageStatusMessage(st, in.GetBody(), token)), nil
	case st < 200 || st > 299:
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, usageStatusMessage(st, in.GetBody(), token)), nil
	}
	var u usageResponse
	if err := json.Unmarshal(in.GetBody(), &u); err != nil {
		return quotaError(pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "unreadable usage response / 无法解析用量响应: "+err.Error()), nil
	}
	if id := in.GetAccount().GetId(); id > 0 && p.host != nil && u.ResetCredits != nil && u.ResetCredits.AvailableCount != nil {
		p.storeResetCount(ctx, id, *u.ResetCredits.AvailableCount)
	}
	res := &pluginv1.QuotaResult{Windows: u.windows(p.currentTime())}
	// The usage is back under its limits: the core lifts the cooldown a
	// used-up window set (ClassifyError, reason usageLimitReason),
	// and only that one, once it stored the windows (§38).
	if u.recovered() {
		res.AutomaticState = liftUsageLimit()
	}
	return res, nil
}

// liftUsageLimit is the clear of the account's cooldown (and automatic
// disable) whose reason is the plugin's used-up usage window
// (clear_reason_prefix, CONTRACTS §159.5): an administrator's disable and any
// other reason's block stay. ClassifyError only cools down now; the disable
// is still lifted for the ones earlier plugin versions set (with the same
// reason, up to 7 days).
func liftUsageLimit() *pluginv1.AccountAutomaticState {
	return &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_CLEAR, ClearReasonPrefix: usageLimitReason}
}

func usageStatusMessage(st int32, body []byte, token string) string {
	return fmt.Sprintf("usage endpoint status %d / 用量接口返回状态 %d: %s", st, st, snippet(string(body), token))
}

func quotaError(t pluginv1.QuotaResult_ErrorType, msg string) *pluginv1.QuotaResult {
	return &pluginv1.QuotaResult{ErrorType: t, ErrorMessage: textutil.Clip(msg, 500)}
}

var _ pluginsdk.QuotaReader = (*Plugin)(nil)

// refreshUsage has the core query the account's usage now and write it to
// the snapshot (HostService.RefreshAccountQuota), after a spent reset. It
// returns "" on success, otherwise why the usage is not fresh; it never
// fails the caller.
func (p *Plugin) refreshUsage(ctx context.Context, id int64) string {
	out, err := pluginsdk.RefreshAccountQuota(ctx, p.host, id)
	if err != nil {
		p.log.Warn("codex: refresh the usage after a reset", "account_id", id, "error", err.Error())
		if status.Code(err) == codes.Unimplemented {
			return "the core cannot refresh the usage (core 0.3.5 or later needed) / 核心不支持刷新用量（需要核心 0.3.5 及以上）"
		}
		return "the usage could not be refreshed / 用量刷新失败: " + status.Convert(err).Message()
	}
	return out.GetError()
}
