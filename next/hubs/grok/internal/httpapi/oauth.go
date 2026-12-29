package httpapi

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// accountOptionsRequest is what every authorization request may carry. The target of a re-authorization is given as
// account_id, remote_account_id or account_api_key.
type accountOptionsRequest struct {
	engine.AccountOptions
	RemoteAccountID int64  `json:"remote_account_id"`
	AccountAPIKey   string `json:"account_api_key"`
}

// resolveOptions validates req and finds the account it means; it answers the request itself when that fails.
func (s *Server) resolveOptions(c *gin.Context, req accountOptionsRequest) (engine.AccountOptions, bool) {
	o := req.AccountOptions
	fields := store.ClientOverrides{AgentID: o.AgentID, BaseURL: o.BaseURL, ClientVersion: o.ClientVersion, ClientIdentifier: o.ClientIdentifier, UserAgent: o.UserAgent}
	if err := s.cfg.Engine.NormalizeClientFields(&fields); err != nil {
		s.respondError(c, err)
		return o, false
	}
	o.AgentID, o.BaseURL = fields.AgentID, fields.BaseURL
	o.ClientVersion, o.ClientIdentifier, o.UserAgent = fields.ClientVersion, fields.ClientIdentifier, fields.UserAgent
	o.Name, o.ProxyURL = strings.TrimSpace(o.Name), strings.TrimSpace(o.ProxyURL)
	if err := engine.ValidateName(o.Name); err != nil {
		s.respondError(c, err)
		return o, false
	}
	if !s.validProxy(c, o.ProxyURL) {
		return o, false
	}

	targets := []int64{o.AccountID, req.RemoteAccountID}
	if key := strings.TrimSpace(req.AccountAPIKey); key != "" {
		resolved, err := s.cfg.Store.ResolveAPIKey(c.Request.Context(), key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.respondError(c, err)
			return o, false
		}
		// The key proves whose account it is: an unknown one must not pass, even next to a valid ID.
		if err != nil || resolved.Kind != crypto.KeyKindAccount {
			hubhttp.RespondError(c, http.StatusNotFound, hubcore.CodeAccountNotFound, "No account has this key / 未找到对应的单号密钥")
			return o, false
		}
		targets = append(targets, resolved.AccountID)
	}
	o.AccountID = 0
	for _, id := range targets {
		if id < 0 || (id > 0 && o.AccountID > 0 && id != o.AccountID) {
			hubhttp.RespondError(c, http.StatusBadRequest, "account_mismatch", "account_id, remote_account_id and account_api_key name different accounts / 指定的账号不一致")
			return o, false
		}
		o.AccountID = max(o.AccountID, id)
	}
	return o, true
}

func (s *Server) respondLogin(c *gin.Context, res *store.UpsertResult, err error) {
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account": s.accountFor(c, res.Account), "account_api_key": res.AccountAPIKey, "created": res.Created,
	})
}

func (s *Server) startPKCE(c *gin.Context) {
	var req struct {
		accountOptionsRequest
		RedirectURI string `json:"redirect_uri"`
		Team        bool   `json:"team"`
	}
	if !bindJSON(c, &req) {
		return
	}
	options, ok := s.resolveOptions(c, req.accountOptionsRequest)
	if !ok {
		return
	}
	res, err := s.cfg.Engine.StartPKCE(c.Request.Context(), options, req.RedirectURI, req.Team)
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) exchangePKCE(c *gin.Context) {
	var req struct {
		accountOptionsRequest
		SessionID   string `json:"session_id"`
		CallbackURL string `json:"callback_url"`
		Code        string `json:"code"`
		State       string `json:"state"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if strings.TrimSpace(req.CallbackURL) == "" {
		req.CallbackURL = url.Values{"code": {req.Code}, "state": {req.State}}.Encode()
	}
	options, ok := s.resolveOptions(c, req.accountOptionsRequest)
	if !ok {
		return
	}
	res, err := s.cfg.Engine.ExchangePKCE(c.Request.Context(), strings.TrimSpace(req.SessionID), req.CallbackURL, options)
	s.respondLogin(c, res, err)
}

func (s *Server) startDevice(c *gin.Context) {
	var req struct {
		accountOptionsRequest
		Team bool `json:"team"`
	}
	if !bindJSON(c, &req) {
		return
	}
	options, ok := s.resolveOptions(c, req.accountOptionsRequest)
	if !ok {
		return
	}
	res, err := s.cfg.Engine.StartDevice(c.Request.Context(), options, req.Team)
	if err != nil {
		s.respondError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) pollDevice(c *gin.Context) {
	var req struct {
		accountOptionsRequest
		SessionID string `json:"session_id"`
	}
	if !bindJSON(c, &req) {
		return
	}
	options, ok := s.resolveOptions(c, req.accountOptionsRequest)
	if !ok {
		return
	}
	res, err := s.cfg.Engine.PollDevice(c.Request.Context(), strings.TrimSpace(req.SessionID), options)
	if err != nil {
		s.respondError(c, err)
		return
	}
	out := gin.H{"status": res.Status}
	if res.Interval > 0 {
		out["interval"] = res.Interval
	}
	if res.Message != "" {
		out["message"] = res.Message
	}
	if res.Login != nil {
		out["account"], out["account_api_key"], out["created"] = s.accountFor(c, res.Login.Account), res.Login.AccountAPIKey, res.Login.Created
	}
	hubhttp.RespondData(c, http.StatusOK, out)
}

func (s *Server) convertSSO(c *gin.Context) {
	var req struct {
		accountOptionsRequest
		SSOToken  string `json:"sso_token"`
		SSOCookie string `json:"sso_cookie"`
		Cookie    string `json:"cookie"`
	}
	if !bindJSON(c, &req) {
		return
	}
	options, ok := s.resolveOptions(c, req.accountOptionsRequest)
	if !ok {
		return
	}
	res, err := s.cfg.Engine.ConvertSSO(c.Request.Context(), cmp.Or(req.SSOToken, req.SSOCookie, req.Cookie), options)
	s.respondLogin(c, res, err)
}
