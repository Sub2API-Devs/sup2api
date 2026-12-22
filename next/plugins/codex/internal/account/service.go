package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const lockReleaseTimeout = 5 * time.Second

// AuxHeaderDecorator optionally injects Cookie and bridge observation headers
// onto auxiliary ChatGPT backend requests without coupling account to clientsim.
type AuxHeaderDecorator func(ctx context.Context, acc *pluginv1.Account, kind, targetURL string, h map[string]string)

// ServiceConfig configures an account Service for OAuth login, reset-credit, and agent routes.
type ServiceConfig struct {
	Endpoints        Endpoints
	Host             func() pluginsdk.Host
	Settings         func() *persona.Settings
	Now              func() time.Time
	Log              func() *slog.Logger
	DecorateAux      AuxHeaderDecorator
	UsageRetryDelays []time.Duration
}

// Service handles Device Code login, PKCE Sign in with Codex, reset-credits, and default-agent routes.
type Service struct {
	ep               Endpoints
	hostFn           func() pluginsdk.Host
	settingsFn       func() *persona.Settings
	nowFn            func() time.Time
	logFn            func() *slog.Logger
	decorateAux      AuxHeaderDecorator
	UsageRetryDelays []time.Duration
	subs             *accountCache[Subscription]
	resets           *accountCache[ResetCount]
}

// NewService creates a decoupled account route and host-interaction Service.
func NewService(cfg ServiceConfig) *Service {
	delays := cfg.UsageRetryDelays
	if delays == nil {
		delays = []time.Duration{1500 * time.Millisecond, 3 * time.Second}
	}
	s := &Service{
		ep:               cfg.Endpoints.Normalized(),
		hostFn:           cfg.Host,
		settingsFn:       cfg.Settings,
		nowFn:            cfg.Now,
		logFn:            cfg.Log,
		decorateAux:      cfg.DecorateAux,
		UsageRetryDelays: delays,
	}
	s.subs = newAccountCache(s, KVSubscriptionNamespace, s.readSubscription)
	s.resets = newAccountCache[ResetCount](s, KVResetCountNamespace, nil)
	return s
}

func (s *Service) host() pluginsdk.Host {
	if s == nil || s.hostFn == nil {
		return nil
	}
	return s.hostFn()
}

func (s *Service) settings() *persona.Settings {
	if s != nil && s.settingsFn != nil {
		if st := s.settingsFn(); st != nil {
			return st
		}
	}
	return persona.DefaultSettings()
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

func (s *Service) kv() (pluginsdk.KV, error) {
	h := s.host()
	if h == nil {
		return nil, pluginsdk.ErrHostNotReady
	}
	return h.KV(), nil
}

func (s *Service) loadSession(ctx context.Context, ns, id string, req *pluginv1.HTTPRequest, v any) (bool, error) {
	kv, err := s.kv()
	if err != nil {
		return false, err
	}
	return pluginsdk.LoadCallerSession(ctx, kv, ns, id, req, v)
}

func (s *Service) newSession(ctx context.Context, ns string, req *pluginv1.HTTPRequest, v any, ttl time.Duration) (string, error) {
	kv, err := s.kv()
	if err != nil {
		return "", err
	}
	return pluginsdk.SaveCallerSession(ctx, kv, ns, req, v, ttl)
}

func (s *Service) saveSession(ctx context.Context, ns, id string, req *pluginv1.HTTPRequest, v any, ttl time.Duration) error {
	kv, err := s.kv()
	if err != nil {
		return err
	}
	return pluginsdk.UpdateCallerSession(ctx, kv, ns, id, req, v, ttl)
}

func (s *Service) deleteEntry(ctx context.Context, ns, id string) {
	kv, err := s.kv()
	if err == nil {
		err = kv.Delete(ctx, ns, id)
	}
	if err != nil {
		s.log().Warn("codex: delete a KV entry", "namespace", ns, "error", err.Error())
	}
}

func (s *Service) releaseLock(ctx context.Context, l *pluginsdk.Lock) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
	defer cancel()
	if err := l.Release(rctx); err != nil {
		s.log().Warn("codex: release a lock", "lock", l.Name(), "error", err.Error())
	}
}

func decodeOptionalJSON(req *pluginv1.HTTPRequest, v any) error {
	if len(bytes.TrimSpace(req.GetBody())) == 0 {
		return nil
	}
	return json.Unmarshal(req.GetBody(), v)
}

func errInvalidJSON() *pluginv1.HTTPResponse {
	return pluginsdk.BadRequest("body", "invalid_json", "the request body is not valid JSON / 请求体不是合法 JSON")
}

func errNoSession() *pluginv1.HTTPResponse {
	return pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id")
}

func errNotReady() *pluginv1.HTTPResponse {
	return pluginsdk.Unavailable("the plugin is not ready / 插件尚未就绪: " + pluginsdk.ErrHostNotReady.Error())
}

func sessionNotStored(err error) *pluginv1.HTTPResponse {
	if errors.Is(err, pluginsdk.ErrNoCaller) {
		return pluginsdk.Unauthenticated()
	}
	return pluginsdk.Unavailable("store the session / 保存会话失败: " + err.Error())
}

func sessionUnreadable(err error) *pluginv1.HTTPResponse {
	return pluginsdk.Unavailable("read the session / 读取会话失败: " + err.Error())
}

func flowError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadRequest, code, msg)
}

func upstreamError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, code, msg)
}
