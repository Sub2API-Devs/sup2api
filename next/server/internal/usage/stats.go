package usage

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // tz= accepts IANA names on minimal images

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Console statistics (CONTRACTS §66): the summary's day and hour buckets and
// the overview's "today" follow the caller's time zone, every statistics
// query runs under a statement timeout, and a timeout is an error the console
// shows as one, never as zeros.

// statsLimits are the settings of one statistics transaction. A range too
// large to answer in time is refused rather than left to hold a connection.
type statsLimits struct {
	// timeout is the statement timeout.
	timeout string
	// workMem, when set, is the transaction's work_mem. PostgreSQL guesses a
	// day or hour bucket has as many groups as there are rows and would sort
	// the wide rows on disk; with enough room it hashes the few real groups.
	workMem string
}

var (
	// directStats: a caller waits on the query alone (their own overview and
	// summaries, not cached). 15s rather than 5s: a cold page cache (the
	// database bigger than PostgreSQL's memory) made a whole console page of
	// otherwise millisecond queries time out together (2026-12-09, ec2pool).
	directStats = statsLimits{timeout: "15s"}
	// realtimeStats: the realtime figures, polled every few seconds over the
	// last hour of rows; a slow answer is dropped (the UI shows a dash), so
	// it keeps the short timeout.
	realtimeStats = statsLimits{timeout: "5s"}
	// snapshotStats: an operator's cached load (snapshot_cache.go) scans
	// everyone's rows, runs once per key however many callers wait, and must
	// end inside statsLoadTimeout.
	snapshotStats = statsLimits{timeout: "25s", workMem: "128MB"}
)

// maxHourSpan caps group_by=hour: 31 days is 744 buckets.
const maxHourSpan = 31 * 24 * time.Hour

// parseTZ reads tz=<IANA name> (default UTC). The same name goes to
// PostgreSQL's AT TIME ZONE, which core.LoadTimeZone keeps safe.
func parseTZ(c *gin.Context) (string, *time.Location, error) {
	name := c.DefaultQuery("tz", "UTC")
	loc, ok := core.LoadTimeZone(name)
	if !ok {
		return "", nil, core.ErrInvalidArgument.WithMessage("invalid tz (IANA time zone name)")
	}
	return name, loc, nil
}

// statsTx runs fn in a read-only transaction under lim.
func (s *Service) statsTx(ctx context.Context, lim statsLimits, fn func(*gorm.DB) error) error {
	return s.db.TxOptions(ctx, store.ReadOnly(), func(tx *gorm.DB) error {
		if err := store.SetLocal(ctx, tx, "statement_timeout", lim.timeout); err != nil {
			return err
		}
		if lim.workMem != "" {
			if err := store.SetLocal(ctx, tx, "work_mem", lim.workMem); err != nil {
				return err
			}
		}
		err := fn(tx)
		if store.SQLState(err) == "57014" { // query_canceled
			return core.ErrUnavailable.WithMessage("statistics query timed out; narrow the time range or filters")
		}
		return err
	})
}

// promptTokens matches expr.Normalize's inclusive/exclusive input
// convention, including both cache-write buckets. Missing historical
// semantics are not guessed from the client protocol (the gateway may have
// converted it): such a row with cached input gives NULL.
const promptTokens = `CASE
		WHEN u.cache_read_tokens + u.cache_creation_tokens + u.cache_creation_1h_tokens = 0 THEN u.input_tokens
		WHEN u.billing_detail->'inputs'->>'semantics' = 'inclusive' THEN u.input_tokens
		WHEN u.billing_detail->'inputs'->>'semantics' IN ('exclusive', '') THEN
			u.input_tokens + u.cache_read_tokens + u.cache_creation_tokens + u.cache_creation_1h_tokens
		END`

// standardCost is a row's cost at the global price (the list price of a
// model without one), before price rules and the rate: usage_logs.base_cost
// (CONTRACTS §97). A row from before that column has the charge divided by
// its multiplier, where a free group (multiplier 0) charged nothing and
// reports nothing.
const standardCost = `COALESCE(u.base_cost, CASE WHEN u.rate_multiplier > 0 THEN u.total_cost / u.rate_multiplier ELSE u.total_cost END)`

// Realtime is GET /usage/realtime and GET /me/usage/realtime: the last minute
// of the usage records page (CONTRACTS §66.7), as new-api's log stat counts it.
// RPM and TPM are the requests that succeeded; with RecentFailures they give
// the last-minute success rate.
type Realtime struct {
	RPM            int64 `json:"rpm"`
	TPM            int64 `json:"tpm"`
	RecentFailures int64 `json:"recent_failures"`
}

const (
	// realtimeWindow is the window of Realtime, over when a request finished.
	realtimeWindow = 60 * time.Second
	// realtimeScan bounds the rows looked at. created_at is when a request
	// started, so the window cannot use it directly; a request running longer
	// than this leaves the numbers.
	realtimeScan = time.Hour
)

// realtimeTokens is core.UsageTokens.Throughput in SQL: the input outside any
// cache plus the output.
const realtimeTokens = `CASE WHEN u.billing_detail->'inputs'->>'semantics' = 'inclusive'
		THEN GREATEST(u.input_tokens - u.cache_read_tokens - u.cache_creation_tokens - u.cache_creation_1h_tokens, 0)
		ELSE u.input_tokens END + u.output_tokens`

// realtimeFailure leaves out what says nothing about the service, as new-api
// does: a 400, the client going away, and a request the gateway itself turned
// down before trying an account (gateway/errors.go).
const realtimeFailure = `NOT u.success AND u.status_code <> 400 AND u.error_type NOT IN
		('client_canceled', 'rate_limited', 'invalid_request', 'insufficient_balance',
		 'key_quota_exhausted', 'model_not_allowed', 'blocked_by_hook')`

func (s *Service) myRealtime(c *gin.Context) {
	uid, _ := core.UserID(c.Request.Context())
	s.realtime(c, &uid)
}

func (s *Service) allRealtime(c *gin.Context) { s.realtime(c, nil) }

// realtime takes the filters of the usage list. The console leaves out the
// time range and the status: the numbers are always the last minute's, and
// they need both outcomes.
func (s *Service) realtime(c *gin.Context, self *int64) {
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
	userRows(c, &f)
	s.serveRealtime(c, f)
}

// serveRealtime answers the realtime figures of the records f keeps.
func (s *Service) serveRealtime(c *gin.Context, f store.Conds) {
	ctx := c.Request.Context()
	now := time.Now()
	f.And("u.created_at >= ?", now.Add(-realtimeScan))
	f.And("u.created_at + u.latency_ms * interval '1 millisecond' >= ?", now.Add(-realtimeWindow))
	// Token counting is free and takes no part in rate limits (§18).
	f.And("u.protocol NOT LIKE '%.count_tokens'")
	var out Realtime
	err := s.statsTx(ctx, realtimeStats, func(tx *gorm.DB) error {
		return store.G(ctx, tx).Table("usage_logs u").Select(`count(*) FILTER (WHERE u.success),
			COALESCE(sum(`+realtimeTokens+`) FILTER (WHERE u.success), 0),
			count(*) FILTER (WHERE `+realtimeFailure+`)`).Scopes(f.Scope()).
			Row().Scan(&out.RPM, &out.TPM, &out.RecentFailures)
	})
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, out)
}

// rankRows applies ?order=cost|requests|tokens&limit=N to grouped summary
// rows: the largest first, the rest folded into one row keyed "__other__".
// Without either parameter the rows are returned unchanged.
func rankRows(order, limitArg string, rows []SummaryRow) ([]SummaryRow, error) {
	if order == "" && limitArg == "" {
		return rows, nil
	}
	metric := map[string]func(SummaryRow) decimal.Decimal{
		"cost":     func(r SummaryRow) decimal.Decimal { return r.TotalCost },
		"requests": func(r SummaryRow) decimal.Decimal { return decimal.NewFromInt(r.Requests) },
		"tokens":   func(r SummaryRow) decimal.Decimal { return decimal.NewFromInt(r.TotalTokens) },
	}[cmp.Or(order, "cost")]
	if metric == nil {
		return nil, core.ErrInvalidArgument.WithMessage("order must be cost, requests or tokens")
	}
	limit := 200
	if limitArg != "" {
		n, err := strconv.Atoi(limitArg)
		if err != nil || n < 1 || n > 200 {
			return nil, core.ErrInvalidArgument.WithMessage("limit must be 1-200")
		}
		limit = n
	}
	slices.SortStableFunc(rows, func(a, b SummaryRow) int {
		if d := metric(b).Cmp(metric(a)); d != 0 {
			return d
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(rows) <= limit {
		return rows, nil
	}
	other := SummaryRow{Key: "__other__", PromptTokens: new(int64)}
	var latencyWeight, firstWeight int64
	for _, r := range rows[limit:] {
		other.Requests += r.Requests
		other.Success += r.Success
		other.InputTokens += r.InputTokens
		other.OutputTokens += r.OutputTokens
		other.CacheReadTokens += r.CacheReadTokens
		other.CacheCreationTokens += r.CacheCreationTokens
		other.TotalTokens += r.TotalTokens
		other.TotalCost = other.TotalCost.Add(r.TotalCost)
		other.StandardCost = other.StandardCost.Add(r.StandardCost)
		other.EstimatedCost = other.EstimatedCost.Add(r.EstimatedCost)
		other.Anomalies += r.Anomalies
		other.Estimated += r.Estimated
		if other.PromptTokens != nil && r.PromptTokens != nil {
			*other.PromptTokens += *r.PromptTokens
		} else {
			other.PromptTokens = nil
		}
		// Averages over successful requests, weighted by them.
		other.LatencyMsAvg += r.LatencyMsAvg * r.Success
		other.FirstTokenMsAvg += r.FirstTokenMsAvg * r.Success
		if r.LatencyMsAvg > 0 {
			latencyWeight += r.Success
		}
		if r.FirstTokenMsAvg > 0 {
			firstWeight += r.Success
		}
	}
	if latencyWeight > 0 {
		other.LatencyMsAvg /= latencyWeight
	}
	if firstWeight > 0 {
		other.FirstTokenMsAvg /= firstWeight
	}
	return append(rows[:limit:limit], other), nil
}
