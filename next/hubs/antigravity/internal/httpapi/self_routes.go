package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

func (s *Server) registerSelfRoutes() {
	grp := s.router.Group("/api/v1/account")
	grp.Use(s.authSvc.AuthMiddleware(), s.authSvc.RequireAccountKey())

	grp.GET("/self", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfAccount)
	grp.GET("/info", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfAccount)
	grp.PATCH("/self", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionWrite), s.handleSelfPatch)
	grp.POST("/test", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionWrite), s.handleSelfTest)
	grp.GET("/usage", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfUsage)
}

func (s *Server) handleSelfAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	dto, err := s.buildSingleAccountDTO(c.Request.Context(), p.AccountID)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	attachSelfIdentityHeaders(c, dto.ID, dto.Email, dto.PlanType)
	hubhttp.RespondData(c, http.StatusOK, dto)
}

func (s *Server) handleSelfPatch(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)
	s.applyAccountPatchRequest(c, p.AccountID)
}

func (s *Server) handleSelfTest(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)
	s.runProbeForAccount(c, p.AccountID)
}

func (s *Server) handleSelfUsage(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	ctx := c.Request.Context()
	rec, err := s.backend.GetAccountRecord(ctx, p.AccountID)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	attachSelfIdentityHeaders(c, rec.ID, rec.Email, rec.PlanType)
	usageResp, _, err := s.eng.QueryUsage(ctx, *rec)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	attachSelfIdentityHeaders(c, rec.ID, rec.Email, usageResp.PlanType)
	// Contract §2.2 #14: /api/v1/account/usage returns top-level JSON WITHOUT a "data" envelope.
	c.JSON(http.StatusOK, usageResp)
}

func attachSelfIdentityHeaders(c *gin.Context, accountID int64, email, planType string) {
	if accountID > 0 {
		c.Header(identity.Identity.Header("Remote-Account-Id"), strconv.FormatInt(accountID, 10))
	}
	if email != "" {
		c.Header(identity.Identity.Header("Email"), email)
	}
	if planType != "" {
		c.Header(identity.Identity.Header("Plan-Type"), planType)
	}
}
