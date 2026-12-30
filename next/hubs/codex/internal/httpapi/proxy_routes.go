package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// BuildProxyPolicy returns the engine.Config.ProxyPolicy that accepts the proxies this API lets an account have.
func BuildProxyPolicy(allowPrivateProxy bool) func(rawURL string) (normalized, display string, err error) {
	return func(rawURL string) (string, string, error) {
		if err := crypto.ValidateProxyURLPolicy(rawURL, allowPrivateProxy); err != nil {
			return "", "", err
		}
		return crypto.ValidateAndMaskProxyURL(rawURL)
	}
}

// handleTestProxy is the Console.TestProxy of the hub.
func (s *Server) handleTestProxy(ctx context.Context, in hubhttp.ProxyTestInput) (*hubhttp.ProxyTestResult, error) {
	res, err := s.eng.TestProxy(ctx, engine.ProxyProbeInput{ProxyURL: in.ProxyURL, AccountID: in.AccountID})
	if err != nil {
		return nil, proxyTestError(err)
	}
	return &hubhttp.ProxyTestResult{
		OK:           res.OK,
		Verdict:      res.Verdict,
		Hub:          res.Hub,
		Helper:       res.Helper,
		Target:       res.Target,
		ProxyDisplay: res.ProxyDisplay,
		StatusCode:   res.StatusCode,
		LatencyMs:    res.LatencyMs,
		ErrorCode:    res.ErrorCode,
		Message:      res.Message,
	}, nil
}

// proxyTestError is err as the console API knows it.
func proxyTestError(err error) error {
	if errors.Is(err, engine.ErrAccountNotFound) {
		return store.ErrNotFound
	}
	var flowErr *engine.OAuthFlowError
	if errors.As(err, &flowErr) {
		return &hubcore.HubError{HTTPStatus: flowErr.StatusCode, Code: flowErr.Code, Message: flowErr.Message}
	}
	return err
}

// allowWithoutProxy reports whether an account may be saved with proxyURL. It answers the request when the settings
// require a proxy and proxyURL is empty.
func (s *Server) allowWithoutProxy(c *gin.Context, proxyURL, refusal string) bool {
	if strings.TrimSpace(proxyURL) != "" || s == nil || s.eng == nil || !s.eng.Settings().EffectiveRequireProxy() {
		return true
	}
	hubhttp.RespondError(c, http.StatusBadRequest, engine.CodeProxyRequired, refusal)
	return false
}

const (
	msgProxyNotRemovable = "proxy is required by hub settings (require_proxy=true) / 当前 Hub 已开启强制代理（require_proxy），禁止清除代理直连"
	msgProxyNotGiven     = "proxy is required by hub settings (require_proxy=true) / 当前 Hub 已开启强制代理（require_proxy），导入账号必须配置代理"
)
