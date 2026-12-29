package account

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// KVSummaryNamespace caches per-account plan, project_id, egress, and family group summaries.
	KVSummaryNamespace = "subscription"
	// SummaryCacheTTL bounds how long a cached AccountSummary stays in Host.KV.
	SummaryCacheTTL = 5 * time.Minute
)

// ServiceConfig configures an Antigravity Hub account Service.
type ServiceConfig struct {
	Host     func() pluginsdk.Host
	Settings func() *hubcfg.Settings
	Now      func() time.Time
	Log      func() *slog.Logger
}

// Service manages Antigravity Hub admin routes, quota parsing, per-model
// availability, error classification, lifecycle event synchronization, and
// verification recovery probes.
type Service struct {
	hostFn     func() pluginsdk.Host
	settingsFn func() *hubcfg.Settings
	nowFn      func() time.Time
	logFn      func() *slog.Logger

	bindings     *subhubclient.BindingStore
	syncer       *subhubclient.Syncer
	authSessions *subhubclient.AuthSessionStore
	gate         *subhubclient.ModelGate
	issues       *subhubclient.AccountIssueStore
	classifier   *subhubclient.Classifier
	remote       *subhubclient.RemoteSettingsCache[hubcfg.RemoteSettings]
	summaries    atomic.Pointer[subhubclient.AccountCache[AccountSummary]]
}

// NewService constructs a wired Service backed by subhub-client stores.
func NewService(cfg ServiceConfig) *Service {
	s := &Service{
		hostFn:     cfg.Host,
		settingsFn: cfg.Settings,
		nowFn:      cfg.Now,
		logFn:      cfg.Log,
	}
	s.bindings = subhubclient.NewBindingStore(s.host)
	s.authSessions = subhubclient.NewAuthSessionStore(s.host)
	s.gate = subhubclient.NewModelGate(s.host, "")
	s.issues = subhubclient.NewAccountIssueStore(s.host, "")
	s.classifier = &subhubclient.Classifier{
		Identity:  hubcfg.HubIdentity,
		ModelGate: s.gate,
		Issues:    s.issues,
	}
	s.remote = subhubclient.NewRemoteSettingsCache(s.pullRemoteSettings)
	s.summaries.Store(s.newSummaryCache())
	s.syncer = &subhubclient.Syncer{
		Identity:   hubcfg.HubIdentity,
		Host:       s.host,
		Bindings:   s.bindings,
		Connection: s.connection,
		AfterEvent: s.afterAccountEvent,
	}
	return s
}

func (s *Service) newSummaryCache() *subhubclient.AccountCache[AccountSummary] {
	return subhubclient.NewAccountCache(subhubclient.AccountCacheConfig[AccountSummary]{
		Host:      s.host,
		Namespace: KVSummaryNamespace,
		TTL:       SummaryCacheTTL,
		Fill:      s.fillSummaries,
	})
}

// ResetCaches clears remote settings and summary negative memos when plugin
// connection settings change.
func (s *Service) ResetCaches() {
	s.remote.Reset()
	s.summaries.Store(s.newSummaryCache())
}

// ModelGate returns the underlying subhubclient.ModelGate.
func (s *Service) ModelGate() *subhubclient.ModelGate { return s.gate }

// IssueStore returns the underlying subhubclient.AccountIssueStore.
func (s *Service) IssueStore() *subhubclient.AccountIssueStore { return s.issues }

// CheckModelAvailability evaluates per-model quota cooldowns via ModelGate.
func (s *Service) CheckModelAvailability(
	ctx context.Context,
	in *pluginv1.CheckModelAvailabilityRequest,
) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return s.gate.EvaluateCandidates(ctx, in, s.now()), nil
}

// ClassifyError delegates upstream HTTP/SSE error classification to subhubclient.Classifier.
func (s *Service) ClassifyError(
	ctx context.Context,
	in *pluginv1.ClassifyErrorRequest,
) (*pluginv1.ClassifyErrorResponse, error) {
	return s.classifier.Classify(ctx, in, s.now()), nil
}

// ProcessRawEvents synchronizes account creation, updates, and deletions with
// antigravity-hub in order.
func (s *Service) ProcessRawEvents(ctx context.Context, events []*pluginv1.Event) (int64, error) {
	return s.syncer.ProcessEvents(ctx, events)
}

func (s *Service) afterAccountEvent(ctx context.Context, e subhubclient.AccountEvent) {
	switch {
	case e.Type == subhubclient.EventAccountDeleted:
		s.evictAccountCaches(ctx, e.AccountID)
		return
	case e.Type == subhubclient.EventAccountUpdated && !e.Changed("credentials"):
		return
	case e.Type == subhubclient.EventAccountUpdated:
		s.evictAccountCaches(ctx, e.AccountID)
	}
	h := s.host()
	if h == nil {
		return
	}
	acc, err := h.Account(ctx, e.AccountID)
	if err != nil {
		s.log().Warn("antigravity: read account after event", "account_id", e.AccountID, "error", err.Error())
		return
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	if sum := creds.Summary(); sum.known() {
		s.StoreSummary(ctx, e.AccountID, sum)
	}
	if e.Type == subhubclient.EventAccountUpdated {
		s.liftAllPluginBlocks(ctx, e.AccountID)
	}
}

func (s *Service) evictAccountCaches(ctx context.Context, id int64) {
	s.DeleteSummary(ctx, id)
	if err := s.gate.ClearAccount(ctx, id); err != nil {
		s.log().Warn("antigravity: clear model cooldowns", "account_id", id, "error", err.Error())
	}
	if err := s.issues.DeleteIssue(ctx, id); err != nil {
		s.log().Warn("antigravity: delete account issue", "account_id", id, "error", err.Error())
	}
}

var pluginAutoDisablePrefixes = []string{
	subhubclient.ReasonAccountBanned,
	subhubclient.ReasonVerificationRequired,
	subhubclient.ReasonAuthRejected,
	subhubclient.ReasonCredentialRejected,
	subhubclient.ReasonAccountQuota,
}

func (s *Service) liftAllPluginBlocks(ctx context.Context, id int64) {
	h := s.host()
	if h == nil {
		return
	}
	for _, prefix := range pluginAutoDisablePrefixes {
		_, err := pluginsdk.SetAccountAutomaticState(ctx, h, &pluginv1.SetAccountAutomaticStateRequest{
			AccountId: id,
			State: &pluginv1.AccountAutomaticState{
				Action:            pluginv1.AccountAutomaticState_ACTION_CLEAR,
				ClearReasonPrefix: prefix,
			},
		})
		if status.Code(err) == codes.Unimplemented {
			return
		}
		if err != nil {
			s.log().Warn("antigravity: clear automatic disable after credential update", "account_id", id, "error", err.Error())
			return
		}
	}
}

func (s *Service) host() pluginsdk.Host {
	if s == nil || s.hostFn == nil {
		return nil
	}
	return s.hostFn()
}

func (s *Service) settings() *hubcfg.Settings {
	if s != nil && s.settingsFn != nil {
		if st := s.settingsFn(); st != nil {
			return st
		}
	}
	return hubcfg.DefaultSettings()
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s != nil && s.logFn != nil {
		if l := s.logFn(); l != nil {
			return l
		}
	}
	return slog.New(slog.DiscardHandler)
}

func (s *Service) connection() (hubBase, hubKey string) {
	st := s.settings()
	return st.HubBaseURL, st.HubAPIKey
}

func validHubAdminConfig(st *hubcfg.Settings) (hubBase, hubKey string, ok bool) {
	if st == nil {
		return "", "", false
	}
	normURL, err := hubcfg.NormalizeBaseURL(st.HubBaseURL)
	key := subhubclient.CleanSecret(st.HubAPIKey)
	if err != nil || normURL == "" || key == "" {
		return "", "", false
	}
	return normURL, key, true
}

// StoreHubBinding records which remote Antigravity Hub account localID maps to.
func (s *Service) StoreHubBinding(ctx context.Context, localID, remoteID int64, rawAccountKey string) {
	if _, err := s.bindings.Store(ctx, localID, remoteID, rawAccountKey); err != nil {
		s.log().Warn("antigravity: store hub_binding", "account_id", localID, "error", err.Error())
	}
}

// LoadHubBinding returns the stored binding for localID.
func (s *Service) LoadHubBinding(ctx context.Context, localID int64) (subhubclient.HubBinding, bool) {
	b, ok := s.LoadHubBindingsMany(ctx, []int64{localID})[localID]
	return b, ok
}

// LoadHubBindingsMany reads stored bindings for ids in one batch.
func (s *Service) LoadHubBindingsMany(ctx context.Context, ids []int64) map[int64]subhubclient.HubBinding {
	out, err := s.bindings.LoadMany(ctx, ids)
	if err != nil {
		s.log().Warn("antigravity: read hub_binding", "accounts", len(ids), "error", err.Error())
	}
	return out
}

func (s *Service) sendHub(ctx context.Context, r subhubclient.Request) (*pluginv1.ExecutionHTTPResponse, error) {
	return subhubclient.SendJSON(ctx, s.host(), r)
}

func (s *Service) fetchHubJSON(ctx context.Context, method, urlStr, bearer string, payload any) (*pluginv1.ExecutionHTTPResponse, error) {
	return s.sendHub(ctx, subhubclient.Request{Method: method, URL: urlStr, Bearer: bearer, Payload: payload})
}

func hubSucceeded(r *pluginv1.ExecutionHTTPResponse, err error) bool {
	return err == nil && r.GetStatus() >= 200 && r.GetStatus() <= 299
}

func hubData(body []byte) gjson.Result {
	return gjson.ParseBytes(subhubclient.UnwrapData(body))
}

func hubFailure(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) *pluginv1.HTTPResponse {
	return subhubclient.MapHTTPFailure(hubcfg.HubIdentity, r, err, secrets...)
}

func describeHubFailure(r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) string {
	return subhubclient.DescribeFailure(hubcfg.HubIdentity, r, err, secrets...)
}

func (s *Service) requireAdminCallerAndHub(req *pluginv1.HTTPRequest) (hubBase, hubKey string, bad *pluginv1.HTTPResponse) {
	if req.GetCaller().GetUserId() <= 0 {
		return "", "", pluginsdk.Unauthenticated()
	}
	if s.host() == nil {
		return "", "", errNotReady()
	}
	st := s.settings()
	normURL, err := hubcfg.NormalizeBaseURL(st.HubBaseURL)
	if err != nil || normURL == "" {
		return "", "", flowError("hub_not_configured", "configure Antigravity Hub service URL in plugin settings first / 请先在插件设置中配置 Antigravity Hub 服务地址")
	}
	key := subhubclient.CleanSecret(st.HubAPIKey)
	if key == "" {
		return "", "", flowError("hub_key_not_configured", "configure Antigravity Hub management API key (agh_adm_...) in plugin settings first / 请先在插件设置中配置 Antigravity Hub 管理密钥（agh_adm_...）")
	}
	return normURL, key, nil
}

func (s *Service) checkAccountScope(
	ctx context.Context,
	req *pluginv1.HTTPRequest,
	action string,
	accountIDs ...int64,
) *pluginv1.HTTPResponse {
	h := s.host()
	if h == nil || h.Client() == nil || len(accountIDs) == 0 {
		return nil
	}
	resp := pluginsdk.RequireAccounts(ctx, h, req, action, accountIDs...)
	if resp == nil || resp.GetStatus() != http.StatusServiceUnavailable {
		return resp
	}
	if _, err := pluginsdk.ResolveAccountScope(ctx, h, req, action, accountIDs...); status.Code(err) == codes.Unimplemented {
		return nil
	}
	return resp
}

func (s *Service) checkAccountReadScope(ctx context.Context, req *pluginv1.HTTPRequest, ids ...int64) *pluginv1.HTTPResponse {
	return s.checkAccountScope(ctx, req, manifest.AccountsRead, ids...)
}

func (s *Service) checkAccountUpdateScope(ctx context.Context, req *pluginv1.HTTPRequest, ids ...int64) *pluginv1.HTTPResponse {
	return s.checkAccountScope(ctx, req, manifest.AccountsUpdate, ids...)
}

func accountKey(id int64) string { return strconv.FormatInt(id, 10) }

func decodeOptionalJSON(req *pluginv1.HTTPRequest, v any) error {
	if len(bytes.TrimSpace(req.GetBody())) == 0 {
		return nil
	}
	return json.Unmarshal(req.GetBody(), v)
}

func errInvalidJSON() *pluginv1.HTTPResponse {
	return pluginsdk.BadRequest("body", "invalid_json", "the request body is not valid JSON / 请求体不是合法 JSON")
}

func errNotReady() *pluginv1.HTTPResponse {
	return pluginsdk.Unavailable("the plugin is not ready / 插件尚未就绪: " + pluginsdk.ErrHostNotReady.Error())
}

func flowError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadRequest, code, msg)
}

func upstreamError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, code, msg)
}
