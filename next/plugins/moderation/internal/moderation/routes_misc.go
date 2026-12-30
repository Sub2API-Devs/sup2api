package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// JobCleanup is the job id declared in manifest.json.
const JobCleanup = "cleanup"

// backfillLegacy fills result and retention of the 0.1 records (result
// ”); the same statement as migrations/0003_flows_watchlist.sql.
func backfillLegacy(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).Model(&model.Event{}).Where("result = ''").Updates(map[string]any{
		"result": gorm.Expr(`CASE WHEN verdict = 'block' AND action = 'deny' THEN 'block' WHEN verdict IN ('block', 'flag') THEN 'hit'
			WHEN verdict = 'error' THEN 'error' ELSE 'pass' END`),
		"timing":         gorm.Expr("CASE WHEN mode = 'enforce' THEN 'pre' ELSE 'post' END"),
		"hit_categories": gorm.Expr("categories"),
		"keep_until": gorm.Expr(`coalesce(keep_until, created_at + CASE WHEN verdict IN ('block', 'flag') THEN interval '180 days'
			ELSE interval '30 days' END)`),
	}).Error
}

func jsonRaw(b []byte) json.RawMessage { return json.RawMessage(b) }

// testBody is the {text, images?} of a test or a try; images are data URLs
// or URLs.
type testBody struct {
	Text   string   `json:"text"`
	Images []string `json:"images"`
}

func invalidJSON() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_argument", "invalid JSON body / 请求体不是合法 JSON")
}

// testInput reads a testBody into chunks, normalized and chunked like a
// request (one user message).
func testInput(req *pluginv1.HTTPRequest, c *config) ([]*chunk, *pluginv1.HTTPResponse) {
	var in testBody
	if err := json.Unmarshal(req.GetBody(), &in); err != nil {
		return nil, invalidJSON()
	}
	return in.chunks(c)
}

// chunks builds the chunks of {text, images}: the text is one user
// segment, each image one more.
func (in testBody) chunks(c *config) ([]*chunk, *pluginv1.HTTPResponse) {
	var e extractor
	e.text(RoleUser, in.Text)
	for _, u := range in.Images {
		e.image(RoleUser, imageFromURL(strings.TrimSpace(u)))
	}
	pl := buildRequest(e.pieces, c.limits.maxChars).makePlan(c.limits, nil)
	if len(pl.chunks) == 0 {
		return nil, pluginsdk.FieldErrorResponse("invalid test input / 测试输入无效",
			pluginsdk.FieldErrors{}.Add("text", "required", "text or images is required / 请输入要审核的文本或图片"))
	}
	return pl.chunks, nil
}

// input is the first chunk of the body (an auditor try is one call).
func (in testBody) input(c *config) (*Input, *pluginv1.HTTPResponse) {
	chunks, bad := in.chunks(c)
	if bad != nil {
		return nil, bad
	}
	return chunks[0].in, nil
}

// TestResult is the POST /test response data.
type TestResult struct {
	FlowID      int64         `json:"flow_id"`
	FlowVersion int           `json:"flow_version"`
	Result      string        `json:"result"`
	Severity    string        `json:"severity,omitempty"`
	Categories  []HitCategory `json:"categories"`
	Trace       Trace         `json:"trace"`
	Cost        *CallCost     `json:"cost,omitempty"` // all calls of the run
	// Timing is how a request would have been moderated (pre or post) and
	// Refused whether it would have been refused; Binding is the binding
	// that decided, null when a flow was named.
	Timing  string   `json:"timing"`
	Refused bool     `json:"refused"`
	Binding *Binding `json:"binding"`
}

// testSelect is what POST /test runs besides its input (testBody): the
// current version of flow_id, or its version; without a flow, the binding a
// request of group_id sent to account_id finds (0, 0: the default binding).
// event_id takes the saved text of a record as the input.
type testSelect struct {
	FlowID    int64 `json:"flow_id"`
	Version   int   `json:"version"`
	GroupID   int64 `json:"group_id"`
	AccountID int64 `json:"account_id"`
	EventID   int64 `json:"event_id"`
}

// testModeration runs a flow on {text, images?} or the saved text of a
// record (testSelect; 0.16.0 took the flow simulation in). Nothing is cached,
// recorded or counted.
func (p *Plugin) testModeration(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	c := p.cfg.Load()
	var sel testSelect
	if err := json.Unmarshal(req.GetBody(), &sel); err != nil {
		return invalidJSON(), nil
	}
	if sel.FlowID < 0 || sel.Version < 0 || sel.GroupID < 0 || sel.AccountID < 0 || sel.EventID < 0 {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_argument", "ids and version must be >= 0 / id 与版本号必须 >= 0"), nil
	}
	chunks, bad := p.testChunks(ctx, req, c, sel.EventID)
	if bad != nil {
		return bad, nil
	}
	snap := p.snap.Load()
	var flow *liveFlow
	out := TestResult{Timing: TimingPre}
	if sel.FlowID > 0 {
		var err error
		if flow, bad, err = p.testFlow(ctx, snap, sel.FlowID, sel.Version); bad != nil || err != nil {
			return bad, err
		}
	} else {
		var match flowMatch
		if sel.AccountID > 0 {
			flow, match = snap.flowForAccount(sel.GroupID, sel.AccountID)
		} else {
			flow, match = snap.flowFor(sel.GroupID)
		}
		if !match.pre() {
			out.Timing = TimingPost
		}
		out.Binding = testBinding(match)
	}
	if flow == nil {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "not_configured",
			"no flow moderates these requests (bind one, or pass flow_id) / 没有审核这些请求的流程（请添加审核方案，或指定 flow_id）"), nil
	}
	m := &moderation{cfg: c, flow: flow, snap: snap, chunks: chunks, timing: out.Timing, source: SourceTest}
	res := p.testResult(ctx, m)
	res.Timing, res.Binding = out.Timing, out.Binding
	res.Refused = res.Timing == TimingPre && res.Result == ResultHit
	return pluginsdk.DataResponse(res), nil
}

// testChunks is the input of a test: the saved text of the record eventID,
// or the body's {text, images}.
func (p *Plugin) testChunks(ctx context.Context, req *pluginv1.HTTPRequest, c *config, eventID int64) ([]*chunk, *pluginv1.HTTPResponse) {
	if eventID == 0 {
		return testInput(req, c)
	}
	db, err := p.db(ctx)
	if err != nil {
		return nil, pluginsdk.Unavailable(err.Error())
	}
	var e model.Event
	err = db.Select("text").Where("id = ?", eventID).Take(&e).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, notFound("event")
	}
	if err != nil {
		return nil, pluginsdk.Unavailable(err.Error())
	}
	if e.Text == nil || *e.Text == "" {
		return nil, pluginsdk.ErrorResponse(http.StatusBadRequest, "no_text", "the record has no saved text / 该记录没有保存原文")
	}
	return (testBody{Text: *e.Text}).chunks(c)
}

// testFlow is the flow a test names: the live flow at its current version
// (version 0), or a version of it read from the history (any flow that is
// not deleted, with its total timeout resolved).
func (p *Plugin) testFlow(ctx context.Context, snap *snapshot, id int64, version int) (*liveFlow, *pluginv1.HTTPResponse, error) {
	if f := snap.flows[id]; f != nil && (version == 0 || version == f.Version) {
		return f, nil, nil
	}
	db, err := p.db(ctx)
	if err != nil {
		return nil, pluginsdk.Unavailable(err.Error()), nil
	}
	var fl model.Flow
	err = db.Select("name, version, scope").Where("id = ? AND deleted_at IS NULL", id).Take(&fl).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, notFound("flow"), nil
	}
	if err != nil {
		return nil, nil, err
	}
	if version == 0 {
		version = fl.Version
	}
	var fv model.FlowVersion
	err = db.Select("spec").Where("flow_id = ? AND version = ?", id, version).Take(&fv).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, pluginsdk.ErrorResponse(http.StatusNotFound, "not_found", "flow version not found / 流程版本不存在"), nil
	}
	if err != nil {
		return nil, nil, err
	}
	spec, err := ParseSpec(fv.Spec)
	if err != nil || len(spec.Stages) == 0 {
		return nil, pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_flow", "the flow spec has no stages / 流程没有审核级"), nil
	}
	if err := fillAutoTimeout(db, spec); err != nil {
		return nil, nil, err
	}
	return &liveFlow{ID: id, Name: fl.Name, Version: version, Spec: spec, scope: auditScope(fl.Scope),
		timeout: time.Duration(spec.TotalTimeoutMs) * time.Millisecond}, nil, nil
}

// testBinding is the binding a test found (match), as GET /bindings lists
// it; nil when none applied.
func testBinding(match flowMatch) *Binding {
	if match.mode == "" {
		return nil
	}
	var flowID int64
	if match.flow != nil {
		flowID = match.flow.ID
	}
	return &Binding{Kind: bindingKind(match.group, match.account), GroupID: match.group, AccountID: match.account, FlowID: flowID,
		Mode: match.mode, SampleRate: match.sampleRate, EffectiveFlowID: flowID}
}

// testResult runs m and reports the trace and the summed cost.
func (p *Plugin) testResult(ctx context.Context, m *moderation) TestResult {
	flow := m.flow
	tr := p.run(ctx, m)
	var rec eventRec
	rec.fillFromTrace(tr, false)
	out := TestResult{FlowID: flow.ID, FlowVersion: flow.Version, Result: rec.Result, Severity: rec.Severity, Trace: tr, Categories: tr.HitCategories()}
	if out.Categories == nil {
		out.Categories = []HitCategory{}
	}
	for _, run := range out.Trace.runs() {
		for i := range run.Stages {
			for j := range run.Stages[i].Outcomes {
				o := &run.Stages[i].Outcomes[j]
				if o.Err != nil && o.ErrType == "" {
					o.describeErr()
				}
				out.Cost = sumCost(out.Cost, o.Cost)
			}
		}
	}
	return out
}

// sumCost adds c to total (either may be nil).
func sumCost(total, c *CallCost) *CallCost {
	if c == nil {
		return total
	}
	if total == nil {
		t := CallCost{Mode: c.Mode}
		total = &t
	}
	total.TokensIn += c.TokensIn
	total.TokensOut += c.TokensOut
	switch {
	case c.Mode == PricePriced:
		total.units += c.units
		total.Cost = formatCost(total.units)
		if total.Mode == PriceFree {
			total.Mode = PricePriced
		}
	case c.Mode == PriceUnpriced:
		total.Mode, total.Reason = PriceUnpriced, c.Reason
	}
	return total
}

// ---------------------------------------------------------------- jobs

// RunJob implements pluginsdk.JobRunner. cleanup deletes records past their
// retention (purgeRetention) and expired watch entries. Every step and every
// loop of it stops when ctx ends (the job's time limit). The tables of the
// similarity block removed in 0.16.1 are not touched.
func (p *Plugin) RunJob(ctx context.Context, in *pluginv1.RunJobRequest) (*pluginv1.RunJobResponse, error) {
	switch in.GetJobId() {
	case JobCleanup:
	case JobAlerts:
		return p.runAlertsJob(ctx)
	default:
		return nil, status.Errorf(codes.NotFound, "unknown job %q", in.GetJobId())
	}
	db, err := p.db(ctx)
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	now := p.now().UTC()
	// Rows 0.1 nodes wrote during a rolling upgrade get their result and
	// retention like the migration gave the older ones.
	if err := backfillLegacy(ctx, db); err != nil {
		return nil, status.Errorf(codes.Internal, "cleanup backfill: %v", err)
	}
	// The expiries come first: they are small; the purge may take long and gets what is left of the job
	// time, minus a reserve (purgeBudget).
	watch, err := p.expireWatch(ctx, now)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "cleanup watch list: %v", err)
	}
	if watch > 0 {
		p.watchChanged(ctx)
	}
	if err := ctx.Err(); err != nil {
		return nil, status.Errorf(codes.DeadlineExceeded, "cleanup stopped: %v", err)
	}
	pctx, cancel := purgeBudget(ctx)
	defer cancel()
	events, err := p.purgeRetention(pctx, db, now)
	partial := ""
	switch {
	case err != nil && ctx.Err() == nil && pctx.Err() != nil:
		// Out of time: the next run goes on where this one stopped.
		partial = " (retention purge stopped at the time limit, continued by the next run)"
		p.log.Warn("moderation: retention purge stopped at the time limit", "deleted", events)
	case err != nil:
		return nil, status.Errorf(codes.Internal, "cleanup: %v", err)
	}
	return &pluginv1.RunJobResponse{Message: fmt.Sprintf("deleted %d events and %d expired watch entries%s", events, watch, partial)}, nil
}

// purgeReserve is the job time kept back from the retention purge.
const purgeReserve = 30 * time.Second

// purgeBudget is the context of the retention purge: the job's deadline
// minus purgeReserve (the whole context without a deadline).
func purgeBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	if dl, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, dl.Add(-min(purgeReserve, time.Until(dl)/2)))
	}
	return context.WithCancel(ctx)
}

// Retention purge batches (new-api cleanup.go cleanupBatch / cleanupPause):
// each DELETE holds its locks briefly and the pause lets the writers of the
// hook through. Variables so tests can shrink them.
var (
	purgeBatch = 5000
	purgePause = 50 * time.Millisecond
)

// purgeLock names the advisory lock that keeps the retention purge on one
// node at a time (Configure starts it on every node); pgdb.TryXactLock
// adds the plugin's database identity, which tells plugins and installs
// sharing a server apart.
const purgeLock = "moderation.retention_purge"

// purgeRetention deletes the records past their keep_until or older than
// the current retention of their result, and the statistics past
// stats_retention_days: a shortened retention also applies to the rows
// already stored (new-api cleanup.go). It runs on the node that takes the
// lock; the others return 0 at once. It returns the records deleted.
//
// The lock is transaction-level (pg_try_advisory_xact_lock) in a
// transaction held open while the batches run on other connections, so it
// is released with the transaction whatever happens, also behind a
// transaction-mode pooler (Supabase 6543), where a session lock taken on one
// server connection can stay with it after the client is gone. If the
// server ends the idle transaction early, another node may purge at the same
// time: the deletes are idempotent.
func (p *Plugin) purgeRetention(ctx context.Context, db *gorm.DB, now time.Time) (int64, error) {
	// The statements run under ctx, the purge budget, whatever context db
	// was opened with.
	db = db.WithContext(ctx)
	tx := db.Begin()
	if tx.Error != nil {
		return 0, tx.Error
	}
	defer func() {
		// Ending the transaction releases the lock. database/sql rolls it
		// back by itself when ctx ends (the rollback here then finds it
		// done) and closes the connection when a rollback fails, so a lock
		// is never pooled.
		if err := tx.Rollback().Error; err != nil && !errors.Is(err, sql.ErrTxDone) {
			p.log.Warn("moderation: retention purge lock release failed", "error", err.Error())
		}
	}()
	if locked, err := pgdb.TryXactLock(tx, purgeLock); err != nil || !locked {
		return 0, err
	}
	deleted, err := deleteBatches(ctx, db, &model.Event{}, db.Model(&model.Event{}).Select("ctid").Where("keep_until < ?", now))
	if err != nil {
		return deleted, fmt.Errorf("events: %w", err)
	}
	retention := p.cfg.Load().retention
	results, cuts := make([]string, 0, len(retention)), make([]time.Time, 0, len(retention))
	for result, keep := range retention {
		results, cuts = append(results, result), append(cuts, now.Add(-keep))
	}
	n, err := deleteBatches(ctx, db, &model.Event{}, db.Table(model.Prefix+"events e").Select("e.ctid").Joins(`JOIN unnest(?::text[], ?::timestamptz[]) AS r(result, cut)
		ON e.result = r.result AND e.created_at < r.cut`, pgdb.Array[string](results), pgdb.Array[time.Time](cuts)))
	deleted += n
	if err != nil {
		return deleted, fmt.Errorf("events by retention: %w", err)
	}
	if err := p.cleanupStats(ctx, db, now); err != nil {
		return deleted, fmt.Errorf("stats: %w", err)
	}
	return deleted, nil
}

// deleteBatches deletes the rows of m's table whose ctid rows (a query on
// that table) selects, purgeBatch per statement with purgePause between
// statements, until a statement deletes fewer or ctx ends. It returns the
// rows deleted. A join qualifies the ctid: unqualified, it would name the
// row being deleted.
func deleteBatches(ctx context.Context, db *gorm.DB, m any, rows *gorm.DB) (int64, error) {
	batch := rows.Limit(purgeBatch)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res := db.WithContext(ctx).Where("ctid = ANY(ARRAY(?))", batch).Delete(m)
		if res.Error != nil {
			return total, res.Error
		}
		n := res.RowsAffected
		total += n
		if n < int64(purgeBatch) {
			return total, nil
		}
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-time.After(purgePause):
		}
	}
}

// expireWatch removes the expired watch entries, writing their history.
func (p *Plugin) expireWatch(ctx context.Context, now time.Time) (int, error) {
	db, err := p.db(ctx)
	if err != nil {
		return 0, err
	}
	var users []int64
	if err := db.Model(&model.Watch{}).Where("expires_at <= ?", now).Order("user_id").Pluck("user_id", &users).Error; err != nil {
		return 0, err
	}
	n := 0
	for _, uid := range users {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockUser(tx, uid); err != nil {
				return err
			}
			w, found, err := loadWatch(tx, uid)
			if err != nil || !found || w.ExpiresAt == nil || now.Before(*w.ExpiresAt) {
				return err
			}
			n++
			return expireEntry(tx, w)
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
