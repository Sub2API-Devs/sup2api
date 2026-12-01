package account

import (
	"context"

	"github.com/gin-gonic/gin"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Counts are the live accounts by the console's three statuses: available
// (active and schedulable), auto-disabled (including an active account out
// of scheduling) and disabled. Accounts of a disabled or
// uninstalled plugin count, as in the usage overview.
type Counts struct {
	Total        int64 `json:"total"`
	Available    int64 `json:"available"`
	AutoDisabled int64 `json:"auto_disabled"`
	Disabled     int64 `json:"disabled"`
}

// CountAccounts counts the live accounts in scope (core.AllScope for the
// usage overview), for GET /accounts/summary.
func CountAccounts(ctx context.Context, q *gorm.DB, scope core.DataScope) (Counts, error) {
	var c Counts
	err := store.G(ctx, q).Table("accounts a").Select(`count(*) AS total, count(*) FILTER (WHERE a.status = 'active' AND a.schedulable) AS available,
		count(*) FILTER (WHERE a.status = 'auto_disabled' OR (a.status = 'active' AND NOT a.schedulable)) AS auto_disabled,
		count(*) FILTER (WHERE a.status = 'disabled') AS disabled`).
		Where("a.deleted_at IS NULL").Scopes(core.AccountRows().Scope(scope)).Scan(&c).Error
	return c, err
}

// summary is GET /accounts/summary: the caller's account counts, over the
// accounts its account:read scope reaches.
func (s *Service) summary(c *gin.Context) {
	ctx := c.Request.Context()
	scope, err := s.scopeOf(ctx, perm.AccountRead)
	var counts Counts
	if err == nil {
		counts, err = CountAccounts(ctx, s.d.DB.Gorm, scope)
	}
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, counts)
}

// TypeCount is the number of accounts of one account type, in GET
// /accounts/type-counts.
type TypeCount struct {
	PluginKey string `json:"plugin_key"`
	Type      string `json:"type"`
	Count     int64  `json:"count"`
}

// TypeCounts is the body of GET /accounts/type-counts: the accounts the
// list's filters keep, by account type, and their total.
type TypeCounts struct {
	Items []TypeCount `json:"items"`
	Total int64       `json:"total"`
}

// typeCounts is GET /accounts/type-counts: the accounts GET /accounts would
// list with the same query, minus its account type (plugin_key and type are
// ignored), counted by account type, so the console's type filter shows how
// many each choice lists while one is picked (CONTRACTS §145).
func (s *Service) typeCounts(c *gin.Context) {
	conds, ok := s.listConds(c, false)
	if !ok {
		return
	}
	out := TypeCounts{Items: []TypeCount{}}
	err := listCount(store.G(c.Request.Context(), s.d.DB.Gorm), conds).
		Select("a.plugin_key, a.type, count(*) AS count").
		Group("a.plugin_key, a.type").Order("a.plugin_key, a.type").Scan(&out.Items).Error
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	for _, it := range out.Items {
		out.Total += it.Count
	}
	httpapi.OK(c, out)
}
