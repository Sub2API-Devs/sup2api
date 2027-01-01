package usage

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/x"
)

func (s *Service) myUsage(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.list(c, &uid)
}

func (s *Service) allUsage(c *gin.Context) { s.list(c, nil) }

// list serves the usage lists (servePage).
func (s *Service) list(c *gin.Context, self *int64) {
	accounts, err := s.seesAccounts(c.Request.Context(), self)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	view := trailViewFor(self, accounts)
	f, err := parseFilter(c, self, view)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	s.servePage(c, f, func(items []Record) (any, error) {
		for i := range items {
			r := &items[i]
			if self != nil {
				r.hideUpstream()
			} else if !accounts {
				r.hideAccount()
			}
			r.shapeTrail(view, nil)
		}
		return items, nil
	})
}

// servePage serves a page of the records f keeps, as items makes them. By
// default it pages by number with a total (page, page_size; the console's
// pager). With a cursor parameter - empty for the first page - it pages by
// keyset instead: no count(*) and no OFFSET, so deep pages of a large
// usage_logs stay cheap; the answer carries page.next_cursor while there is
// more.
func (s *Service) servePage(c *gin.Context, f store.Conds, items func([]Record) (any, error)) {
	page, size := httpapi.Pagination(c)
	cursor, keyset := c.GetQuery("cursor")
	g := store.G(c.Request.Context(), s.db.Gorm)
	var total int64
	if keyset {
		if cursor != "" {
			at, id, ok := parseCursor(cursor)
			if !ok {
				httpapi.Fail(c, core.ErrInvalidArgument.WithMessage("invalid cursor"))
				return
			}
			f.And("(u.created_at, u.id) < (?, ?)", at, id)
		}
	} else if err := g.Table("usage_logs u").Scopes(f.Scope()).Count(&total).Error; err != nil {
		httpapi.Fail(c, err)
		return
	}
	limit, offset := size, (page-1)*size
	if keyset {
		limit, offset = size+1, 0 // one extra row tells whether there is more
	}
	records, err := scanRecords(recordQuery(g, f).Limit(limit).Offset(offset))
	more := keyset && len(records) > size
	if more {
		records = records[:size]
	}
	var out any
	if err == nil {
		out, err = items(records)
	}
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	if !keyset {
		httpapi.List(c, out, httpapi.Page{Page: page, PageSize: size, Total: total})
		return
	}
	p := gin.H{"page_size": size, "has_more": more}
	if more {
		last := records[len(records)-1]
		p["next_cursor"] = last.CreatedAt.UTC().Format(time.RFC3339Nano) + "," + x.Itoa64(last.ID)
	}
	c.JSON(200, gin.H{"data": out, "page": p})
}

// parseCursor reads "<created_at RFC 3339>,<id>" (page.next_cursor).
func parseCursor(s string) (time.Time, int64, bool) {
	at, id, ok := strings.Cut(s, ",")
	if !ok {
		return time.Time{}, 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, 0, false
	}
	n, err := strconv.ParseInt(id, 10, 64)
	return t, n, err == nil && n > 0
}

func (s *Service) myUsageDetail(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.detail(c, &uid)
}

func (s *Service) usageDetail(c *gin.Context) { s.detail(c, nil) }

func (s *Service) detail(c *gin.Context, self *int64) {
	ctx := c.Request.Context()
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	var d Detail
	targets := append(d.Record.scanTargets(), &d.PluginVersion, (*store.Bytes)(&d.Metrics), &d.StickyRule, (*store.Bytes)(&d.HookDecisions),
		&d.PriceID, &d.ExprHash, (*store.Bytes)(&d.BillingDetail), &d.UserAgent, &d.NodeID, (*store.Bytes)(&d.PluginDetail), (*store.Bytes)(&d.Anomalies))
	g := store.G(ctx, s.db.Gorm)
	// The list's columns and the detail's own.
	err := g.Table("usage_logs u").Select(recordColumns+`, u.plugin_version, u.metrics, u.sticky_rule,
		u.hook_decisions, u.price_id, u.expr_hash, u.billing_detail, u.user_agent, u.node_id,
		u.plugin_detail, u.anomalies`).Joins(recordJoins).Where("u.id = ?", id).Row().Scan(targets...)
	if store.IsNoRows(err) || (err == nil && self != nil && d.UserID != *self) {
		httpapi.Fail(c, core.ErrNotFound.WithMessage("usage record not found"))
		return
	}
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	if d.PriceID != nil {
		var p PriceRef
		err := g.Model(&model.ModelPrice{}).Select("id, model, source").Where("id = ?", *d.PriceID).Row().
			Scan(&p.ID, &p.Model, &p.Source)
		if err == nil {
			d.Price = &p
		}
	}
	var ledgerID int64
	if err := g.Model(&model.BalanceLedger{}).Select("id").Where("idempotency_key = ?", "usage:"+d.RequestID).Row().Scan(&ledgerID); err == nil {
		d.LedgerID = &ledgerID
	}
	accounts, err := s.seesAccounts(ctx, self)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	if tr := d.shapeTrail(trailViewFor(self, accounts), nil); tr != nil && accounts {
		s.nameTrail(ctx, tr)
		d.AttemptTrail, _ = json.Marshal(tr)
	}
	if self != nil {
		d.redactForSelf()
	} else {
		if e, err := s.loadSettlement(ctx, s.db.Gorm, d.ID); err == nil {
			d.Settlement = e
		}
		if !accounts {
			d.hideAccounts()
		}
		d.Anomalies = s.shapeAnomalies(ctx, d.Anomalies, accounts)
	}
	httpapi.OK(c, d)
}
