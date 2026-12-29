package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type patchAccountRequest struct {
	Name       *string `json:"name"`
	ProxyURL   *string `json:"proxy_url"`
	ClearProxy *bool   `json:"clear_proxy"`
}

func (s *Server) handleListAccounts(c *gin.Context) {
	page := hubhttp.PositiveQuery(c, "page", 1)
	pageSize := min(hubhttp.PositiveQuery(c, "page_size", 50), 500)

	ctx := c.Request.Context()
	views, total, err := s.store.ListAccounts(ctx, store.ListAccountsFilter{
		Status:   strings.TrimSpace(c.Query("status")),
		PlanType: strings.TrimSpace(c.Query("plan_type")),
		Search:   strings.TrimSpace(c.Query("search")),
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	enricher := s.newDTOEnricher(ctx)
	items := make([]AccountDTO, 0, len(views))
	for _, v := range views {
		items = append(items, enricher.toDTO(v.WithoutAPIKey()))
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"items":     items,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func (s *Server) handleGetAccount(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	dto, err := s.buildSingleAccountDTO(c.Request.Context(), id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, dto)
}

func (s *Server) handlePatchAccount(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	s.applyAccountPatchRequest(c, id)
}

func (s *Server) applyAccountPatchRequest(c *gin.Context, accountID int64) {
	var req patchAccountRequest
	// bindRequiredJSON uses standard json.Unmarshal, ignoring unknown fields (§2.1 #6).
	if !hubhttp.BindRequiredJSON(c, &req) {
		return
	}
	patch, ok := s.validateAccountPatch(c, req)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.checkPatchedProxy(ctx, accountID, &patch); err != nil {
		s.respondControlError(c, err)
		return
	}
	var view *store.AccountView
	err := s.eng.ChangeAccount(accountID, engine.ProxyChanged, func() (proxyChanged bool, err error) {
		view, proxyChanged, err = s.store.PatchAccount(ctx, accountID, patch)
		return proxyChanged, err
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	dto := s.newDTOEnricher(ctx).toDTO(view.WithoutAPIKey())
	hubhttp.RespondData(c, http.StatusOK, dto)
}

// checkPatchedProxy applies the exit policies to a proxy the account does not have yet, and keeps its exit report.
func (s *Server) checkPatchedProxy(ctx context.Context, accountID int64, patch *store.AccountPatch) error {
	if patch.ProxyURL == nil || *patch.ProxyURL == "" {
		return nil
	}
	acc, err := s.eng.LoadAccount(ctx, accountID)
	if err != nil {
		return err
	}
	next, _, err := crypto.ValidateAndMaskProxyURL(*patch.ProxyURL)
	if err != nil {
		return fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}
	if next == strings.TrimSpace(acc.ProxyURL) {
		return nil
	}
	patch.EgressJSON, err = s.eng.CheckProxyBinding(ctx, accountID, next)
	return err
}

func (s *Server) validateAccountPatch(c *gin.Context, req patchAccountRequest) (store.AccountPatch, bool) {
	var patch store.AccountPatch
	if req.Name != nil {
		cleanName := strings.TrimSpace(*req.Name)
		if cleanName == "" {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_name", "Account name cannot be empty / 账号名称不能为空")
			return patch, false
		}
		patch.Name = &cleanName
	}
	clearWanted := req.ClearProxy != nil && *req.ClearProxy
	if clearWanted || (req.ProxyURL != nil && strings.TrimSpace(*req.ProxyURL) == "") {
		if s.eng.Settings().RequireProxy {
			hubhttp.RespondError(c, http.StatusBadRequest, "proxy_required", "Account proxy cannot be cleared while require_proxy is enabled / 已启用强制代理策略，不允许清空账号代理")
			return patch, false
		}
		empty := ""
		patch.ProxyURL = &empty
		return patch, true
	}
	if req.ProxyURL != nil {
		rawProxy := strings.TrimSpace(*req.ProxyURL)
		if err := crypto.ValidateProxyURLPolicy(rawProxy, s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址格式或安全策略校验失败"))
			return patch, false
		}
		patch.ProxyURL = &rawProxy
	}
	return patch, true
}

func (s *Server) handleDeleteAccount(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	err := s.eng.ChangeAccount(id, engine.AccountDeleted, func() (bool, error) {
		err := s.store.DeleteAccount(c.Request.Context(), id)
		return err == nil, err
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{"deleted": true, "id": id})
}

func (s *Server) handleRotateAccountKey(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	rawKey, err := s.store.RotateAccountAPIKey(c.Request.Context(), id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account_api_key": rawKey,
		"key_prefix":      crypto.FormatKeyPrefix(rawKey),
	})
}

func (s *Server) handleRevealAccountKey(c *gin.Context) {
	id, ok := hubhttp.IDParam(c)
	if !ok || !s.verifyTargetAccountKeyHash(c, id) {
		return
	}
	rawKey, err := s.store.RevealAccountAPIKey(c.Request.Context(), id)
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account_api_key": rawKey,
		"key_prefix":      crypto.FormatKeyPrefix(rawKey),
	})
}

func (s *Server) handleAccountSummaries(c *gin.Context) {
	var req hubhttp.SummariesRequest
	if !hubhttp.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	found, err := hubhttp.LoadSummaries(ctx, s.store, req, func(v store.AccountView) int64 { return v.ID })
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	enricher := s.newDTOEnricher(ctx)
	hubhttp.RespondSummaries(c, found, func(v store.AccountView) AccountDTO { return enricher.toDTO(v.WithoutAPIKey()) })
}
