package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

// accountSummary is an account as the gateways see it: under the names they use, without its key.
type accountSummary struct {
	AccountID int64  `json:"account_id"`
	Plan      string `json:"plan"`
	store.AccountView
}

func summaryOf(v store.AccountView) accountSummary {
	return accountSummary{AccountID: v.ID, Plan: v.PlanType, AccountView: v.WithoutAPIKey()}
}

// registerSelf mounts what the holder of an account key may do with this account.
func (s *Server) registerSelf() {
	grp := s.router.Group("/api/v1/account")
	grp.Use(s.auth.AuthMiddleware(), s.auth.RequireAccountKey())
	read := s.auth.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead)
	write := s.auth.RequirePermission(authz.ResourceAccountSelf, authz.ActionWrite)
	grp.GET("/self", read, s.getSelf)
	grp.GET("/info", read, s.getSelf)
	grp.PATCH("/self", write, s.patchSelf)
	grp.GET("/usage", read, s.selfUsage)
}

func (s *Server) selfID(c *gin.Context) int64 {
	s.touchKey(c)
	p, _ := authz.PrincipalFrom(c)
	return p.AccountID
}

func (s *Server) getSelf(c *gin.Context) {
	view, err := s.cfg.Store.GetAccountView(c.Request.Context(), s.selfID(c))
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, summaryOf(*view))
}

func (s *Server) patchSelf(c *gin.Context) {
	if view, ok := s.applyPatch(c, s.selfID(c)); ok {
		hubhttp.RespondData(c, http.StatusOK, summaryOf(*view))
	}
}

// selfUsage answers with the merged billing document itself, not wrapped in data: plugins read it like xAI's own.
func (s *Server) selfUsage(c *gin.Context) {
	usage, view, err := s.queryUsage(c, s.selfID(c))
	if err != nil {
		s.respondError(c, err)
		return
	}
	id := identity.GrokIdentity
	c.Header(id.Header("Remote-Account-Id"), strconv.FormatInt(view.ID, 10))
	c.Header(id.Header("Plan-Type"), view.PlanType)
	for name, t := range map[string]*time.Time{"Period-End": view.PeriodEnd, "Token-Expires-At": view.TokenExpiresAt} {
		if t != nil {
			c.Header(id.Header(name), t.UTC().Format(time.RFC3339))
		}
	}
	c.JSON(http.StatusOK, usage)
}
