package usage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// The dashboards' overviews (CONTRACTS §66.2, §66.6).

// Totals is one window of GET /me/usage/overview.
type Totals struct {
	Requests            int64           `json:"requests"`
	Success             int64           `json:"success"`
	InputTokens         int64           `json:"input_tokens"`
	OutputTokens        int64           `json:"output_tokens"`
	CacheReadTokens     int64           `json:"cache_read_tokens"`
	CacheCreationTokens int64           `json:"cache_creation_tokens"`
	PromptTokens        *int64          `json:"prompt_tokens"`
	TotalCost           decimal.Decimal `json:"total_cost"`
	StandardCost        decimal.Decimal `json:"standard_cost"`
	LatencyMsAvg        int64           `json:"latency_ms_avg"`
	FirstTokenMsAvg     int64           `json:"first_token_ms_avg"`
}

// Overview is GET /me/usage/overview and GET /usage/overview: the dashboard's
// figures in one answer. APIKeys is the caller's (self view only); Users and
// Accounts are the operator's, each only with the permission to read them.
type Overview struct {
	TZ        string `json:"tz"`
	Today     Totals `json:"today"`
	Yesterday Totals `json:"yesterday"`
	Last30d   Totals `json:"last_30d"`
	// Last5m gives the requests and tokens per minute (divide by 5).
	Last5m struct {
		Requests int64 `json:"requests"`
		Tokens   int64 `json:"tokens"`
	} `json:"last_5m"`
	// Live is the use of the last minute and now, the caller's or the whole
	// site's (fillOverviewLive); absent when it cannot be read.
	Live    *core.LiveLimits `json:"live,omitempty"`
	APIKeys *struct {
		Total  int64 `json:"total"`
		Active int64 `json:"active"`
	} `json:"api_keys,omitempty"`
	Users *struct {
		Total       int64 `json:"total"`
		NewToday    int64 `json:"new_today"`
		ActiveToday int64 `json:"active_today"`
	} `json:"users,omitempty"`
	Accounts *account.Counts `json:"accounts,omitempty"`
}

// totalsColumns are the aggregates of Totals over the statRows matching cond
// ("": all). The prompt tokens are known when every row has them; over no
// rows they are null with nullPrompt (the summary), else 0 (the overview).
func totalsColumns(cond string, nullPrompt bool) string {
	promptSum := sumOf("u.prompt_tokens", cond)
	if nullPrompt {
		promptSum = `sum(u.prompt_tokens)` + filterWhere(cond)
	}
	return strings.Join([]string{
		sumOf("u.requests", cond), sumOf("u.success", cond),
		sumOf("u.input_tokens", cond), sumOf("u.output_tokens", cond),
		sumOf("u.cache_read_tokens", cond), sumOf("u.cache_write_tokens", cond),
		`CASE WHEN ` + sumOf("u.requests", cond) + ` = ` + sumOf("u.prompt_rows", cond) + ` THEN ` + promptSum + ` END`,
		sumOf("u.total_cost", cond), sumOf("u.standard_cost", cond),
		avgOf("u.latency_sum", "u.latency_rows", cond), avgOf("u.first_token_sum", "u.first_token_rows", cond),
	}, ", ")
}

func (t *Totals) scanTargets() []any {
	return []any{&t.Requests, &t.Success, &t.InputTokens, &t.OutputTokens, &t.CacheReadTokens, &t.CacheCreationTokens,
		&t.PromptTokens, &t.TotalCost, &t.StandardCost, &t.LatencyMsAvg, &t.FirstTokenMsAvg}
}

// GET /me/usage/overview?tz=: the caller's today and yesterday, last 30 days
// (calendar days in tz), last 5 minutes and API keys, from one scan of the
// caller's last 30 days.
func (s *Service) myOverview(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.overview(c, &uid)
}

// GET /usage/overview?tz= (usage:all:read): the same windows over every user,
// plus users (user:read) and accounts (account:read). Cached per time zone and
// permission set (CONTRACTS §66.3): it scans everyone's last 30 days.
func (s *Service) allOverview(c *gin.Context) { s.overview(c, nil) }

func (s *Service) overview(c *gin.Context, self *int64) {
	ctx := c.Request.Context()
	tz, loc, err := parseTZ(c)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	of, err := s.overviewFor(ctx, self)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	load := func(ctx context.Context) (Overview, error) { return s.loadOverview(ctx, tz, loc, of) }
	var out Overview
	if self != nil {
		out, err = load(ctx)
	} else {
		var hit bool
		out, hit, err = s.overviews.get(ctx, fmt.Sprintf("%s|%t|%t", tz, of.users, !of.accounts.Empty()), load)
		c.Header("X-Snapshot-Cache", snapshotHeader(hit))
	}
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	s.fillOverviewLive(ctx, &out, of)
	httpapi.OK(c, out)
}

// overviewFor is what the caller's own overview (self) or, without one, the
// operator's covers: the latter's sections by the permissions to read them.
func (s *Service) overviewFor(ctx context.Context, self *int64) (overviewOf, error) {
	if self != nil {
		return overviewOf{self: self}, nil
	}
	users, err := core.Can(ctx, s.Authz, "user:read")
	if err != nil {
		return overviewOf{}, err
	}
	accounts, err := s.seesAccounts(ctx, nil)
	if err != nil {
		return overviewOf{}, err
	}
	of := overviewOf{users: users}
	if accounts {
		of.accounts = core.AllScope
	}
	return of, nil
}

// fillOverviewLive sets the live use of what of covers: the caller's own, or
// the whole site's. A scoped overview has none, as no window counts its
// accounts alone and the site's would tell more than its reader may see. It
// runs on the answer, never inside the snapshot cache, so a kept overview
// still shows the current use.
func (s *Service) fillOverviewLive(ctx context.Context, out *Overview, of overviewOf) {
	if of.scoped {
		return
	}
	windows, scope, id := s.GlobalWindows, core.GlobalSlots, core.GlobalSubjectID
	if of.self != nil {
		windows, scope, id = s.UserWindows, core.UserSlots, *of.self
	}
	out.Live = ratelimit.ReadLive(ctx, s.Slots, windows, scope, []int64{id})[id]
}

// overviewOf is what one overview covers.
type overviewOf struct {
	self  *int64 // the caller's own rows, and its API keys
	users bool   // the users section
	// accounts is the accounts section, over these accounts; none when it
	// reaches nothing. scoped keeps the rows they served alone (the account
	// side, inScope).
	accounts core.DataScope
	scoped   bool
}

// scopeKey identifies the rows of s in a snapshot cache key: callers of
// different scopes never share an answer. It names the scope, not the rows
// it reaches: a move of a user or an account between owners shows in a
// cached answer once that expires (CONTRACTS §103.2).
func scopeKey(s core.DataScope) string {
	return fmt.Sprint(s.All, s.Owners, s.Teams, s.Groups, s.IDs, s.PairG, s.PairID)
}

func (s *Service) loadOverview(ctx context.Context, tz string, loc *time.Location, of overviewOf) (Overview, error) {
	w := overviewWindows(overviewNow(), loc)
	out := Overview{TZ: tz}
	var activeToday int64
	err := s.statsTx(ctx, statsLimitsFor(of.self), func(tx *gorm.DB) error {
		g := store.G(ctx, tx)
		var f store.Conds
		f.And("u.created_at >= ?", w.last30d)
		if of.self != nil {
			f.And("u.user_id = ?", *of.self)
		}
		if of.scoped {
			inScope(&f, g, of.accounts)
		} else {
			// The account side keeps a probe, as usage the account served.
			noProbes(&f)
		}
		span, err := rollupSpan(ctx, tx, w.last30d, time.Now(), loc)
		if err != nil {
			return err
		}
		targets := append(append(append(out.Today.scanTargets(), out.Yesterday.scanTargets()...), out.Last30d.scanTargets()...),
			&out.Last5m.Requests, &out.Last5m.Tokens, &activeToday)
		// Named parameters: each window bound is used several times.
		if err := g.Table("?", statRows(g, clause.Expr{SQL: `u.created_at AS at, u.user_id`}, ``, f, span)).Select(
			totalsColumns(`u.at >= @today`, false)+`, `+
				totalsColumns(`u.at >= @yesterday AND u.at < @today`, false)+`, `+
				totalsColumns(``, false)+`, `+
				sumOf(`u.requests`, `u.at >= @last5m`)+`, `+
				sumOf(`u.input_tokens + u.output_tokens + u.cache_read_tokens + u.cache_write_tokens`, `u.at >= @last5m`)+`,
			count(DISTINCT u.user_id) FILTER (WHERE u.at >= @today AND u.user_id <> 0)`, map[string]any{
				"today": w.today, "yesterday": w.yesterday, "last5m": w.last5m,
			}).Row().Scan(targets...); err != nil {
			return err
		}
		if of.self != nil {
			out.APIKeys = &struct {
				Total  int64 `json:"total"`
				Active int64 `json:"active"`
			}{}
			// Active ones are also unexpired.
			return g.Model(&model.APIKey{}).
				Select(`count(*), count(*) FILTER (WHERE status = 'active' AND (expires_at IS NULL OR expires_at > now()))`).
				Where("user_id = ? AND deleted_at IS NULL", *of.self).Row().Scan(&out.APIKeys.Total, &out.APIKeys.Active)
		}
		if of.users {
			out.Users = &struct {
				Total       int64 `json:"total"`
				NewToday    int64 `json:"new_today"`
				ActiveToday int64 `json:"active_today"`
			}{}
			out.Users.ActiveToday = activeToday
			if err := g.Model(&model.User{}).Select(`count(*), count(*) FILTER (WHERE created_at >= ?)`, w.today).Where("deleted_at IS NULL").Row().Scan(&out.Users.Total, &out.Users.NewToday); err != nil {
				return err
			}
		}
		if !of.accounts.Empty() {
			counts, err := account.CountAccounts(ctx, tx, of.accounts)
			if err != nil {
				return err
			}
			out.Accounts = &counts
		}
		return nil
	})
	return out, err
}

// statsLimitsFor gives the limits of an overview: an operator's or the
// account side's (self nil) is cached, the caller's own is not.
func statsLimitsFor(self *int64) statsLimits {
	if self == nil {
		return snapshotStats
	}
	return directStats
}

// overviewNow is the clock of the overview's calendar windows; a test fixes
// it so that a run across midnight sees the windows it seeded.
var overviewNow = time.Now

type windows struct{ today, yesterday, last30d, last5m time.Time }

// overviewWindows gives the lower bounds of the overview's windows. Days are
// calendar days in loc (the last 30 are today and the 29 before it, as the
// console's "last 30 days" range); AddDate keeps a DST day at its real length.
func overviewWindows(now time.Time, loc *time.Location) windows {
	l := now.In(loc)
	today := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
	return windows{today: today, yesterday: today.AddDate(0, 0, -1), last30d: today.AddDate(0, 0, -29), last5m: now.Add(-5 * time.Minute)}
}
