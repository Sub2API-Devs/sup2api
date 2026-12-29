package httpapi

import (
	"cmp"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

const (
	defaultPageSize = 50
	maxPageSize     = 500
	maxSummaryBatch = 1000
	maxUnixSeconds  = 1_000_000_000_000 // a larger expires_at counts milliseconds
)

type accountDTO struct {
	store.AccountView
	ActiveSessions int `json:"active_sessions"`
}

// accountFor shows an account to the caller. Viewers do not get the key: it can call xAI.
func (s *Server) accountFor(c *gin.Context, v store.AccountView) accountDTO {
	if p, _ := authz.PrincipalFrom(c); p != nil && p.Kind == authz.PrincipalSession && p.Role == store.RoleViewer {
		v = v.WithoutAPIKey()
	}
	return accountDTO{AccountView: v, ActiveSessions: s.cfg.Engine.ActiveSessions(c.Request.Context(), v.ID)}
}

// withAccount loads the account of the path and checks that the caller means this one.
func (s *Server) withAccount(handler func(*gin.Context, *store.AccountView)) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := idParam(c)
		if !ok {
			return
		}
		view, err := s.cfg.Store.GetAccountView(c.Request.Context(), id)
		if err != nil {
			s.respondError(c, err)
			return
		}
		if hubhttp.CheckVerifyKeyHash(c, identity.GrokIdentity, view.AccountAPIKey) {
			handler(c, view)
		}
	}
}

func positiveQuery(c *gin.Context, name string, fallback int) int {
	n, err := strconv.Atoi(c.Query(name))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func filterQuery(c *gin.Context, name string) string {
	v := strings.TrimSpace(c.Query(name))
	if strings.EqualFold(v, "all") {
		return ""
	}
	return v
}

func (s *Server) listAccounts(c *gin.Context) {
	filter := store.ListFilter{
		Page: positiveQuery(c, "page", 1), PageSize: min(positiveQuery(c, "page_size", defaultPageSize), maxPageSize),
		Search: strings.TrimSpace(c.Query("search")), Status: filterQuery(c, "status"), PlanType: filterQuery(c, "plan_type"),
	}
	views, total, err := s.cfg.Store.ListAccounts(c.Request.Context(), filter)
	if err != nil {
		s.respondError(c, err)
		return
	}
	items := make([]accountDTO, 0, len(views))
	for _, v := range views {
		items = append(items, s.accountFor(c, v))
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"items": items, "total": total, "page": filter.Page, "page_size": filter.PageSize})
}

func (s *Server) getAccount(c *gin.Context, v *store.AccountView) {
	hubhttp.RespondData(c, http.StatusOK, s.accountFor(c, *v))
}

func (s *Server) importAccount(c *gin.Context) {
	var req struct {
		accountOptionsRequest
		AccessToken   string `json:"access_token"`
		RefreshToken  string `json:"refresh_token"`
		IDToken       string `json:"id_token"`
		ExpiresAt     int64  `json:"expires_at"`
		AuthType      string `json:"auth_type"`
		Email         string `json:"email"`
		UserID        string `json:"user_id"`
		PrincipalType string `json:"principal_type"`
		PrincipalID   string `json:"principal_id"`
		TeamID        string `json:"team_id"`
	}
	if !bindJSON(c, &req) {
		return
	}
	options, ok := s.resolveOptions(c, req.accountOptionsRequest)
	if !ok {
		return
	}
	t := grok.TokenSet{
		AccessToken:  strings.TrimSpace(req.AccessToken),
		RefreshToken: strings.TrimSpace(req.RefreshToken),
		IDToken:      strings.TrimSpace(req.IDToken),
	}
	claims := grok.IdentityOf(t.IDToken, t.AccessToken)
	pick := func(given, claimed string) string { return cmp.Or(strings.TrimSpace(given), claimed) }
	if req.ExpiresAt > maxUnixSeconds {
		req.ExpiresAt /= 1000
	}
	t.ExpiresAt = cmp.Or(req.ExpiresAt, claims.ExpiresAt)
	t.Identity = grok.Identity{
		Email: pick(req.Email, claims.Email), UserID: pick(req.UserID, claims.UserID), TeamID: pick(req.TeamID, claims.TeamID),
		PrincipalType: pick(req.PrincipalType, claims.PrincipalType), PrincipalID: pick(req.PrincipalID, claims.PrincipalID),
	}
	if req.AuthType != "" && !grok.ValidAuthType(req.AuthType) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_auth_type", "auth_type must be grok_oauth, grok_device, grok_sso or import / auth_type 无效")
		return
	}
	res, err := s.cfg.Engine.ImportLogin(c.Request.Context(), t, req.AuthType, options)
	s.respondLogin(c, res, err)
}

func (s *Server) accountSummaries(c *gin.Context) {
	var req struct {
		AccountIDs     []int64  `json:"account_ids"`
		AccountAPIKeys []string `json:"account_api_keys"`
		KeyHashes      []string `json:"key_hashes"`
	}
	if !bindJSON(c, &req) {
		return
	}
	keys := append(req.AccountAPIKeys, req.KeyHashes...)
	if len(keys) > maxSummaryBatch || len(req.AccountIDs) > maxSummaryBatch {
		hubhttp.RespondError(c, http.StatusBadRequest, "batch_too_large", "At most 1000 accounts per request / 单次最多查询 1000 个账号")
		return
	}
	ctx := c.Request.Context()
	idByHash, err := s.cfg.Store.ResolveAccountKeys(ctx, keys)
	if err != nil {
		s.respondError(c, err)
		return
	}
	ids := append([]int64{}, req.AccountIDs...)
	for _, id := range idByHash {
		ids = append(ids, id)
	}
	accounts, err := s.cfg.Store.ListAccountsByIDs(ctx, ids)
	if err != nil {
		s.respondError(c, err)
		return
	}
	items, byID, byKey := []accountSummary{}, map[string]accountSummary{}, map[string]accountSummary{}
	for _, id := range ids {
		key := strconv.FormatInt(id, 10)
		account, found := accounts[id]
		if _, listed := byID[key]; found && !listed {
			byID[key] = summaryOf(account)
			items = append(items, byID[key])
		}
	}
	for hash, id := range idByHash {
		if account, found := accounts[id]; found {
			byKey[hash] = summaryOf(account)
		}
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"items": items, "by_id": byID, "by_key": byKey})
}

// accountPatch are the fields a PATCH may change. Unknown ones are ignored, among them status: the calling gateway
// decides which accounts it uses.
type accountPatch struct {
	Name                *string `json:"name"`
	ProxyURL            *string `json:"proxy_url"`
	ClearProxy          bool    `json:"clear_proxy"`
	AgentID             *string `json:"agent_id"`
	BaseURL             *string `json:"base_url"`
	ClientVersion       *string `json:"client_version"`
	ClientIdentifier    *string `json:"client_identifier"`
	UserAgent           *string `json:"user_agent"`
	ClearClientIdentity bool    `json:"clear_client_identity"`
}

// applyPatch reads the request and changes the account; it answers the request itself when that fails.
func (s *Server) applyPatch(c *gin.Context, id int64) (*store.AccountView, bool) {
	var req accountPatch
	if !bindJSON(c, &req) {
		return nil, false
	}
	empty := ""
	if req.ClearProxy {
		req.ProxyURL = &empty
	}
	if req.ClearClientIdentity {
		req.ClientVersion, req.ClientIdentifier, req.UserAgent = &empty, &empty, &empty
	}
	fields := store.ClientOverrides{
		AgentID: text(req.AgentID), BaseURL: text(req.BaseURL),
		ClientVersion: text(req.ClientVersion), ClientIdentifier: text(req.ClientIdentifier), UserAgent: text(req.UserAgent),
	}
	if err := s.cfg.Engine.NormalizeClientFields(&fields); err != nil {
		s.respondError(c, err)
		return nil, false
	}
	if !s.validProxy(c, text(req.ProxyURL)) {
		return nil, false
	}
	if err := engine.ValidateName(text(req.Name)); err != nil {
		s.respondError(c, err)
		return nil, false
	}
	patch := store.AccountPatch{Name: req.Name, ProxyURL: req.ProxyURL}
	for _, f := range []struct {
		given *string
		value *string
		dst   **string
	}{
		{req.AgentID, &fields.AgentID, &patch.AgentID},
		{req.BaseURL, &fields.BaseURL, &patch.BaseURL},
		{req.ClientVersion, &fields.ClientVersion, &patch.ClientVersion},
		{req.ClientIdentifier, &fields.ClientIdentifier, &patch.ClientIdentifier},
		{req.UserAgent, &fields.UserAgent, &patch.UserAgent},
	} {
		if f.given != nil {
			*f.dst = f.value
		}
	}
	ctx := c.Request.Context()
	view, sessionReset, err := s.cfg.Store.PatchAccount(ctx, id, patch)
	if err != nil {
		s.respondError(c, err)
		return nil, false
	}
	s.cfg.Engine.AccountChanged(ctx, id, sessionReset)
	return view, true
}

func text(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func (s *Server) validProxy(c *gin.Context, raw string) bool {
	if raw == "" {
		return true
	}
	if err := crypto.ValidateProxyURLPolicy(raw, s.cfg.AllowPrivateProxy); err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址无效"))
		return false
	}
	return true
}

func (s *Server) patchAccount(c *gin.Context, v *store.AccountView) {
	if updated, ok := s.applyPatch(c, v.ID); ok {
		hubhttp.RespondData(c, http.StatusOK, s.accountFor(c, *updated))
	}
}

func (s *Server) deleteAccount(c *gin.Context, v *store.AccountView) {
	ctx := c.Request.Context()
	if err := s.cfg.Store.DeleteAccount(ctx, v.ID); err != nil {
		s.respondError(c, err)
		return
	}
	s.cfg.Engine.AccountChanged(ctx, v.ID, true)
	hubhttp.RespondData(c, http.StatusOK, gin.H{"deleted": true, "id": v.ID})
}

func respondKey(c *gin.Context, raw string) {
	hubhttp.RespondData(c, http.StatusOK, gin.H{"account_api_key": raw, "key_prefix": crypto.FormatKeyPrefix(raw)})
}

func (s *Server) rotateKey(c *gin.Context, v *store.AccountView) {
	raw, err := s.cfg.Store.RotateAccountAPIKey(c.Request.Context(), v.ID)
	if err != nil {
		s.respondError(c, err)
		return
	}
	respondKey(c, raw)
}

func (s *Server) revealKey(c *gin.Context, v *store.AccountView) {
	raw, err := s.cfg.Store.RevealAccountAPIKey(c.Request.Context(), v.ID)
	if err != nil {
		s.respondError(c, err)
		return
	}
	respondKey(c, raw)
}

func (s *Server) testAccount(c *gin.Context, v *store.AccountView) {
	var req struct {
		Model    string `json:"model"`
		Protocol string `json:"protocol"`
		Prompt   string `json:"prompt"`
	}
	if !bindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	acc, err := s.cfg.Engine.LoadAccount(ctx, v.ID)
	if err != nil {
		s.respondError(c, err)
		return
	}
	res, err := s.cfg.Engine.TestAccount(ctx, acc, req.Model, strings.TrimSpace(req.Protocol), req.Prompt)
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) refreshUsage(c *gin.Context, v *store.AccountView) {
	usage, view, err := s.queryUsage(c, v.ID)
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"account": s.accountFor(c, *view), "usage": usage})
}

func (s *Server) queryUsage(c *gin.Context, id int64) (*grok.Billing, *store.AccountView, error) {
	ctx := c.Request.Context()
	acc, err := s.cfg.Engine.LoadAccount(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	usage, err := s.cfg.Engine.QueryBilling(ctx, acc)
	if err != nil {
		return nil, nil, err
	}
	view, err := s.cfg.Store.GetAccountView(ctx, id)
	return usage, view, err
}
