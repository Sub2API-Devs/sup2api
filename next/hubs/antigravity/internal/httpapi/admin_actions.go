package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type probeAccountRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
}

type adhocEgressCheckRequest struct {
	ProxyURL  string `json:"proxy_url"`
	AccountID int64  `json:"account_id"`
}

func (s *Server) handleAdminTestAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	s.runProbeForAccount(c, id)
}

func (s *Server) runProbeForAccount(c *gin.Context, accountID int64) {
	var req probeAccountRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	rec, err := s.backend.GetAccountRecord(ctx, accountID)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	res := s.eng.ProbeAccount(ctx, *rec, req.Model, req.Prompt)
	// Contract §2.2 #13: always HTTP 200 with data.ok indicating probe success or classified failure.
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) handleRefreshAccountUsage(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	ctx := c.Request.Context()
	rec, err := s.backend.GetAccountRecord(ctx, id)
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
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	ctx := c.Request.Context()
	rec, err := s.backend.GetAccountRecord(ctx, id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	peers, err := s.backend.ListAccountPeers(ctx)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	rep, err := s.eng.CheckProxyEgress(ctx, id, rec.ProxyURL, peers)
	if err != nil {
		hubhttp.RespondError(c, http.StatusBadGateway, "proxy_error", s.eng.Redact(err.Error(), rec.ProxyURL))
		return
	}
	rawJSON, _ := json.Marshal(rep)
	if err := s.backend.SaveAccountEgress(ctx, id, string(rawJSON)); err != nil {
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
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req adhocEgressCheckRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	rawProxy := strings.TrimSpace(req.ProxyURL)
	if rawProxy != "" {
		if err := crypto.ValidateProxyURLPolicy(rawProxy, s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址格式或安全策略校验失败"))
			return
		}
	}
	ctx := c.Request.Context()
	peers, err := s.backend.ListAccountPeers(ctx)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	rep, err := s.eng.CheckProxyEgress(ctx, req.AccountID, rawProxy, peers)
	if err != nil {
		hubhttp.RespondError(c, http.StatusBadGateway, "proxy_error", s.eng.Redact(err.Error(), rawProxy))
		return
	}
	hubhttp.RespondData(c, http.StatusOK, rep)
}
