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
	Settings func() *hubcfg.Settings
	Now      func() time.Time
}

// Service manages Antigravity Hub admin routes, quota parsing, per-model
// availability, error classification, lifecycle event synchronization, and
// verification recovery probes.
type Service struct {
	settingsFn func() *hubcfg.Settings
	nowFn      func() time.Time

	hub       *subhubclient.Client
	auth      *subhubclient.AuthFlow
	remote    *subhubclient.RemoteSettingsCache[hubcfg.RemoteSettings]
	summaries atomic.Pointer[subhubclient.AccountCache[AccountSummary]]
}

// NewService constructs a wired Service. It is of use once it has a host
// (SetHost).
func NewService(cfg ServiceConfig) *Service {
	s := &Service{settingsFn: cfg.Settings, nowFn: cfg.Now}
	s.hub = subhubclient.NewClient(subhubclient.ClientConfig{
		Identity:   hubcfg.HubIdentity,
		Connection: s.connection,
		KnownType:  KnownAccountType,
		Now:        s.now,
		AfterEvent: s.afterAccountEvent,
	})
	s.auth = &subhubclient.AuthFlow{Client: s.hub, RemoteIDFields: []string{"remote_account_id", "account_id"}, ByID: true}
	s.remote = subhubclient.NewRemoteSettingsCache(s.pullRemoteSettings)
	s.summaries.Store(s.newSummaryCache())
	return s
}

// SetHost binds the host in Init.
func (s *Service) SetHost(h pluginsdk.Host) { s.hub.SetHost(h) }

// Host is the bound host, nil before Init.
func (s *Service) Host() pluginsdk.Host { return s.hub.Host() }

// CheckProxy ends the execution of an account whose proxy the hub refused.
func (s *Service) CheckProxy(ctx context.Context, in *pluginv1.ExecuteRequest) error {
	return s.hub.CheckProxy(ctx, in)
}

// CheckAccountProxyReady refuses a test or usage request of the core for an
// account whose proxy the hub did not take: the hub would send it through
// another proxy, or none. Unlike CheckProxy it only reads, so it leaves the
// account's state alone, and an unreadable state refuses as well.
func (s *Service) CheckAccountProxyReady(ctx context.Context, acct *pluginv1.Account) error {
	if acct.GetId() <= 0 || s.Host() == nil {
		return nil
	}
	if err := s.hub.EnsureProxySynced(ctx, acct.GetId()); err != nil {
		return err
	}
	// EnsureProxySynced takes a failed read for a proxy in order.
	if _, _, err := s.hub.Issues.GetIssue(ctx, acct.GetId()); err != nil {
		return status.Errorf(codes.Unavailable, "check proxy sync state failed: %v / 读取代理同步状态失败", err)
	}
	return nil
}

// TestProxy has antigravity-hub test a proxy with agy.
func (s *Service) TestProxy(ctx context.Context, in *pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
	return s.hub.TestProxy(ctx, in)
}

func (s *Service) newSummaryCache() *subhubclient.AccountCache[AccountSummary] {
	return subhubclient.NewAccountCache(subhubclient.AccountCacheConfig[AccountSummary]{
		Host:      s.hub.Host,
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
func (s *Service) ModelGate() *subhubclient.ModelGate { return s.hub.Gate }

// IssueStore returns the underlying subhubclient.AccountIssueStore.
func (s *Service) IssueStore() *subhubclient.AccountIssueStore { return s.hub.Issues }

// CheckModelAvailability evaluates per-model quota cooldowns via ModelGate.
func (s *Service) CheckModelAvailability(
	ctx context.Context,
	in *pluginv1.CheckModelAvailabilityRequest,
) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return s.hub.Gate.EvaluateCandidates(ctx, in, s.now()), nil
}

// ClassifyError delegates upstream HTTP/SSE error classification to subhubclient.Classifier.
func (s *Service) ClassifyError(
	ctx context.Context,
	in *pluginv1.ClassifyErrorRequest,
) (*pluginv1.ClassifyErrorResponse, error) {
	return s.hub.Classifier.Classify(ctx, in, s.now()), nil
}

func (s *Service) host() pluginsdk.Host { return s.hub.Host() }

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

func (s *Service) log() *slog.Logger { return s.hub.Log() }

func (s *Service) connection() (hubBase, hubKey string) {
	st := s.settings()
	return st.HubBaseURL, st.HubAPIKey
}

// StoreHubBinding records which remote Antigravity Hub account localID maps to.
func (s *Service) StoreHubBinding(ctx context.Context, localID, remoteID int64, rawAccountKey string) {
	s.hub.StoreBinding(ctx, localID, remoteID, rawAccountKey)
}

// LoadHubBinding returns the stored binding for localID.
func (s *Service) LoadHubBinding(ctx context.Context, localID int64) (subhubclient.HubBinding, bool) {
	b, ok := s.LoadHubBindingsMany(ctx, []int64{localID})[localID]
	return b, ok
}

// LoadHubBindingsMany reads stored bindings for ids in one batch.
func (s *Service) LoadHubBindingsMany(ctx context.Context, ids []int64) map[int64]subhubclient.HubBinding {
	return s.hub.LoadBindings(ctx, ids)
}

func (s *Service) fetchHubJSON(ctx context.Context, method, urlStr, bearer string, payload any) (*pluginv1.ExecutionHTTPResponse, error) {
	return s.hub.Send(ctx, subhubclient.Request{Method: method, URL: urlStr, Bearer: bearer, Payload: payload})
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

func upstreamError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, code, msg)
}
