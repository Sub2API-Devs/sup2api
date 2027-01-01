package usage

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// SummaryRow is one group of GET /usage/summary.
type SummaryRow struct {
	Key string `json:"key"`
	// Extra is the grouping's extra column (summaryShape.extra): the user's
	// email under group_by=user, the one grouping of /usage/summary that has
	// one, hence its JSON name; the account side's group_by=account carries
	// the account's name in it (AccountSummaryRow.AccountName).
	Extra               string          `json:"user_email,omitempty"`
	Requests            int64           `json:"requests"`
	Success             int64           `json:"success"`
	InputTokens         int64           `json:"input_tokens"`
	OutputTokens        int64           `json:"output_tokens"`
	CacheReadTokens     int64           `json:"cache_read_tokens"`
	CacheCreationTokens int64           `json:"cache_creation_tokens"`
	TotalCost           decimal.Decimal `json:"total_cost"`
	// Anomalies counts the rows of the group that carry a marker in
	// usage_logs.anomalies (a response shape the endpoint did not declare, a
	// plugin that could not report usage, a dropped reservation, a row billed
	// at an estimate) - except usage_extract "plugin", which only says the
	// plugin answered and is on every request of a plugin-metered endpoint.
	// The per-row markers were never silent; the aggregate was (CONTRACTS
	// §25.4), and a summary is where an operator looks first.
	Anomalies int64 `json:"anomalies"`
	// Estimated counts the rows whose tokens and cost are a plugin's
	// ESTIMATE, not a confirmed figure: a pre-charged row the core gave up
	// reconciling (reconcile=abandoned) or one the upstream confirmed without
	// a usage figure (reconcile=estimated). EstimatedCost is what those rows
	// contribute to TotalCost - the part of the revenue that is a guess.
	// Without these two, a platform with many abandoned jobs reports revenue
	// of which a share is invented and nothing in the summary says so.
	Estimated     int64           `json:"estimated"`
	EstimatedCost decimal.Decimal `json:"estimated_cost"`
	// LastAt is the newest request of the group; only group_by=ip sets it.
	LastAt *time.Time `json:"last_at,omitempty"`
	// PromptTokens includes cached input exactly once. Older free records may
	// lack semantics; a group containing such cached usage returns null.
	PromptTokens *int64 `json:"prompt_tokens"`
	// TotalTokens is input + output + cache read + cache write.
	TotalTokens int64 `json:"total_tokens"`
	// StandardCost is the cost at the global price (standardCost), before
	// price rules and the rate (base_cost; rows without it: total_cost /
	// rate_multiplier, and a free group reports 0).
	StandardCost decimal.Decimal `json:"standard_cost"`
	// The averages are over the successful requests that report a time.
	LatencyMsAvg    int64 `json:"latency_ms_avg"`
	FirstTokenMsAvg int64 `json:"first_token_ms_avg"`
}

// maxIPGroups caps group_by=ip: a key leaked to the internet can call from
// thousands of addresses, and the console only lists the busiest ones.
const maxIPGroups = 100

// GET /usage/summary?from=&to=&tz=&group_by=day|hour|none|model|user|ip|
// api_key|group|endpoint|platform (default: day, last 30 days). Days
// ("YYYY-MM-DD") and hours ("YYYY-MM-DD HH:00") are calendar buckets in tz
// (default UTC), hours over at most 31 days; none is a single row with key
// ""; users and API keys are keyed by id, groups by name; client IPs come
// busiest first, at most maxIPGroups of them.
func (s *Service) summary(c *gin.Context) { s.summarize(c, nil) }

// GET /me/usage/summary: the same for the caller (group_by=user refused).
func (s *Service) mySummary(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.summarize(c, &uid)
}

func (s *Service) summarize(c *gin.Context, self *int64) {
	accounts, err := s.seesAccounts(c.Request.Context(), self)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	f, err := parseFilter(c, self, trailViewFor(self, accounts))
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	// The caller's own rows are few; an operator's query scans everyone's, so
	// it is cached (CONTRACTS §66.3). Parsing above has already refused what
	// this caller may not ask, and the answer depends only on the query.
	userRows(c, &f)
	groups, cacheKey := operatorGroups, c.Request.URL.Query().Encode()
	if self != nil {
		groups, cacheKey = selfGroups, ""
	}
	out, err := s.summaryRows(c, f, groups, c.Query("order"), cacheKey)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, out)
}

// groupBys are the group_by values a summary view takes, in the order its
// error lists them.
type groupBys []string

var (
	operatorGroups = groupBys{"day", "hour", "none", "model", "upstream_model", "user", "api_key", "group", "endpoint", "platform", "protocol", "ip"}
	// The model the upstream was asked for is upstream-side detail
	// (hideUpstream): operators only, like the users.
	selfGroups = groupBys{"day", "hour", "none", "model", "api_key", "group", "endpoint", "platform", "protocol", "ip"}
)

func (g groupBys) invalid() error {
	return core.ErrInvalidArgument.WithMessage("group_by must be " + strings.Join(g[:len(g)-1], ", ") + " or " + g[len(g)-1])
}

// summaryRows is the summary of the records f keeps by the group_by of c,
// one of groups, ranked by order (rankRows). With a cacheKey the load is an
// operator's, kept in the snapshot cache under it (shared by every caller
// whose answer it is); without one it is the caller's alone.
func (s *Service) summaryRows(c *gin.Context, f store.Conds, groups groupBys, order, cacheKey string) ([]SummaryRow, error) {
	ctx := c.Request.Context()
	tz, loc, err := parseTZ(c)
	if err != nil {
		return nil, err
	}
	from, to := summaryRange(c)
	if c.Query("from") == "" {
		f.And("u.created_at >= ?", from)
	}
	end := cmp.Or(to, time.Now())
	groupKey := c.DefaultQuery("group_by", "day")
	if !slices.Contains(groups, groupKey) {
		return nil, groups.invalid()
	}
	if groupKey == "hour" && end.Sub(from) > maxHourSpan {
		return nil, core.ErrInvalidArgument.WithMessage("group_by=hour covers at most 31 days")
	}
	if groupKey == "user" {
		noProbes(&f) // even with ?source: a probe is no user's
	}
	sh, spanTZ := summaryShapeOf(groupKey, tz, loc)
	rollable := summaryRollable(c, groupKey)
	limitArg := c.Query("limit")
	lim := directStats
	if cacheKey != "" {
		lim = snapshotStats
	}
	load := func(ctx context.Context) ([]SummaryRow, error) {
		out := []SummaryRow{}
		err := s.statsTx(ctx, lim, func(tx *gorm.DB) error {
			var span *hourSpan
			if rollable {
				var err error
				if span, err = rollupSpan(ctx, tx, from, end, spanTZ); err != nil {
					return err
				}
			}
			rows, err := summaryQuery(store.G(ctx, tx), sh, f, span).Rows()
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r SummaryRow
				if err := rows.Scan(&r.Key, &r.Extra, &r.Requests, &r.Success, &r.InputTokens, &r.OutputTokens,
					&r.CacheReadTokens, &r.CacheCreationTokens, &r.PromptTokens, &r.TotalCost, &r.StandardCost, &r.LatencyMsAvg, &r.FirstTokenMsAvg,
					&r.Anomalies, &r.Estimated, &r.EstimatedCost, &r.LastAt); err != nil {
					return err
				}
				r.TotalTokens = r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheCreationTokens
				out = append(out, r)
			}
			return rows.Err()
		})
		if err != nil {
			return nil, err
		}
		return rankRows(order, limitArg, out)
	}
	if cacheKey == "" {
		return load(ctx)
	}
	out, hit, err := s.summaries.get(ctx, cacheKey, load)
	c.Header("X-Snapshot-Cache", snapshotHeader(hit))
	return out, err
}

// summaryShapeOf is the shape of group_by=groupKey and the time zone the
// rollup must be aligned with (day and hour buckets, which bind tz). Days
// ("YYYY-MM-DD") and hours ("YYYY-MM-DD HH:00") are calendar buckets in tz.
func summaryShapeOf(groupKey, tz string, loc *time.Location) (summaryShape, *time.Location) {
	const inTZ = `u.created_at AT TIME ZONE ?::text`
	sh := summaryShape{outKey: `u.k`, extra: `''`, lastAt: `NULL::timestamptz`, groupBy: `k`, order: `k`}
	var spanTZ *time.Location
	switch groupKey {
	case "day":
		sh.key, spanTZ = clause.Expr{SQL: `to_char(` + inTZ + `, 'YYYY-MM-DD')`, Vars: []any{tz}}, loc
	case "hour":
		sh.key, spanTZ = clause.Expr{SQL: `to_char(date_trunc('hour', ` + inTZ + `), 'YYYY-MM-DD HH24:00')`, Vars: []any{tz}}, loc
	case "none":
		sh.key, sh.outKey, sh.groupBy = clause.Expr{SQL: `''`}, `''`, `` // one row, also over no rows
	case "model":
		sh.key = clause.Expr{SQL: `u.model`}
	case "upstream_model":
		sh.key = clause.Expr{SQL: `u.upstream_model`}
	case "api_key":
		sh.key = clause.Expr{SQL: `u.api_key_id::text`}
	case "group":
		sh.key, sh.join = clause.Expr{SQL: `COALESCE(gg.name, u.group_id::text)`}, ` LEFT JOIN groups gg ON gg.id = u.group_id`
	case "endpoint":
		sh.key = clause.Expr{SQL: `u.endpoint`}
	case "protocol":
		// The request type: the protocol id (anthropic.messages, openai.chat, …)
		// the usage records page lists in its request-type filter.
		sh.key = clause.Expr{SQL: `u.protocol`}
	case "platform":
		sh.key = clause.Expr{SQL: `u.platform`}
	case "ip":
		sh.key, sh.lastAt = clause.Expr{SQL: `u.client_ip`}, `max(u.at)`
		sh.order, sh.limit = `sum(u.requests) DESC, k`, maxIPGroups
	case "user":
		sh.key, sh.join, sh.extra = clause.Expr{SQL: `u.user_id::text`}, ` LEFT JOIN users us ON us.id = u.user_id`, `us.email`
	case "account":
		// The account side's: the extra column is the account's name.
		sh.key, sh.join, sh.extra = clause.Expr{SQL: `u.account_id::text`}, ` LEFT JOIN accounts ga ON ga.id = u.account_id`, `ga.name`
	}
	return sh, spanTZ
}

// summaryShape is what the group_by of a summary makes of its query: the
// output key and the per-row key, extra column and join under statRows, the
// last-request column, the GROUP BY ("" for none) and ORDER BY, and the
// LIMIT (0 for none).
type summaryShape struct {
	key                                         clause.Expr
	outKey, extra, join, lastAt, groupBy, order string
	limit                                       int
}

// summaryQuery selects the summary rows of the records f keeps through
// statRows, which reads span from the rollup.
func summaryQuery(db *gorm.DB, sh summaryShape, f store.Conds, span *hourSpan) *gorm.DB {
	cols := clause.Expr{SQL: sh.key.SQL + ` AS k, ` + sh.extra + ` AS e, u.created_at AS at`, Vars: sh.key.Vars}
	q := db.Table("?", statRows(db, cols, sh.join, f, span)).
		Select(sh.outKey + ` AS k, COALESCE(max(u.e), ''), ` + totalsColumns("", true) + `, ` +
			sumOf("u.anomalous_rows", "") + `, ` + sumOf("u.estimated_rows", "") + `, ` + sumOf("u.estimated_cost", "") + `, ` + sh.lastAt).
		Order(sh.order)
	if sh.groupBy != "" {
		q = q.Group(sh.groupBy)
	}
	if sh.limit > 0 {
		q = q.Limit(sh.limit)
	}
	return q
}

// summaryRange is the summary's range: from (default 30 days ago) to to
// (zero when open). parseFilter has already refused unreadable bounds.
func summaryRange(c *gin.Context) (from, to time.Time) {
	from = time.Now().AddDate(0, 0, -30)
	if v := c.Query("from"); v != "" {
		from, _ = time.Parse(time.RFC3339, v)
	}
	if v := c.Query("to"); v != "" {
		to, _ = time.Parse(time.RFC3339, v)
	}
	return from, to
}

// summaryRollableParams are the query parameters the hourly rollup can
// answer: its columns and the range. Any other filter reads usage_logs only.
var summaryRollableParams = map[string]bool{
	"from": true, "to": true, "tz": true, "group_by": true, "order": true, "limit": true,
	"user_id": true, "api_key_id": true, "group_id": true, "account_id": true,
	"model": true, "upstream_model": true, "protocol": true, "platform": true,
}

// summaryRollable says whether the hourly rollup can answer this summary:
// its grouping is one of the rollup's columns or a time bucket, and every
// filter given is in summaryRollableParams.
func summaryRollable(c *gin.Context, groupBy string) bool {
	switch groupBy {
	case "ip", "endpoint":
		return false
	}
	for name, vs := range c.Request.URL.Query() {
		if !summaryRollableParams[name] && slices.ContainsFunc(vs, func(v string) bool { return v != "" }) {
			return false
		}
	}
	return true
}
