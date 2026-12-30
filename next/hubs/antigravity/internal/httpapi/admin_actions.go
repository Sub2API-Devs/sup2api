package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type probeAccountRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
}

// proxyCheckRequest names a proxy whose exit is to be judged for an account.
type proxyCheckRequest struct {
	ProxyURL  string `json:"proxy_url"`
	AccountID int64  `json:"account_id"`
}

func (s *Server) handleAdminTestAccount(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	s.runProbeForAccount(c, id)
}

func (s *Server) runProbeForAccount(c *gin.Context, accountID int64) {
	var req probeAccountRequest
	if !hubhttp.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	rec, err := s.eng.LoadAccount(ctx, accountID)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	res := s.eng.ProbeAccount(ctx, *rec, req.Model, req.Prompt)
	// Contract §2.2 #13: always HTTP 200 with data.ok indicating probe success or classified failure.
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) handleRefreshAccountUsage(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	ctx := c.Request.Context()
	rec, err := s.eng.LoadAccount(ctx, id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	usageResp, _, err := s.eng.QueryUsage(ctx, *rec)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	dto, err := s.buildSingleAccountDTO(ctx, id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account": dto,
		"usage":   usageResp,
	})
}

func (s *Server) handleCheckAccountEgress(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	ctx := c.Request.Context()
	rec, err := s.eng.LoadAccount(ctx, id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	rep, err := s.eng.CheckAccountEgress(ctx, *rec)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	dto, err := s.buildSingleAccountDTO(ctx, id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account": dto,
		"egress":  rep,
	})
}

func (s *Server) handleAdhocEgressCheck(c *gin.Context) {
	req, ok := s.bindProxyCheck(c)
	if !ok {
		return
	}
	rep, err := s.eng.CheckProxyEgress(c.Request.Context(), req.AccountID, req.ProxyURL)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, rep)
}

func (s *Server) testProxy(ctx context.Context, in hubhttp.ProxyTestInput) (*hubhttp.ProxyTestResult, error) {
	res, err := s.eng.TestProxy(ctx, engine.ProxyTestInput{ProxyURL: in.ProxyURL, AccountID: in.AccountID, Validate: s.validateTestedProxy})
	if err != nil {
		return nil, err // ErrAccountNotFound is a store.ErrNotFound, which the console answers with 404
	}
	out := hubhttp.ProxyTestResult(*res)
	return &out, nil
}

func (s *Server) validateTestedProxy(raw string) (proxyURL, display string, err error) {
	proxyURL, display, err = crypto.ValidateAndMaskProxyURL(raw)
	if err == nil {
		err = crypto.ValidateProxyURLPolicy(proxyURL, s.allowPrivateProxy)
	}
	return proxyURL, display, err
}

func (s *Server) bindProxyCheck(c *gin.Context) (req proxyCheckRequest, ok bool) {
	if !hubhttp.BindJSON(c, &req) {
		return req, false
	}
	req.ProxyURL = strings.TrimSpace(req.ProxyURL)
	if req.ProxyURL == "" {
		return req, true
	}
	if err := crypto.ValidateProxyURLPolicy(req.ProxyURL, s.allowPrivateProxy); err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址格式或安全策略校验失败"))
		return req, false
	}
	return req, true
}
