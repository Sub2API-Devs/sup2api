package usage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/background"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// The reconcile loop closes pre-charged usage rows (CONTRACTS §25.4).
//
// Plugins supply upstream facts in the result of Monitor, the only
// observation call. The host owns account admission, network policy,
// observation fencing, pricing and all financial transactions.
// core.usage.reconcile runs the sweep on one node at a time, PG claims fence
// per-task outcomes, and the shared background executor bounds work and
// shutdown.
// Giving up keeps the estimate and must never requeue a reserved debit as
// ordinary failed billing; see abandon().
const (
	// reconcileInterval is the period of core.usage.reconcile.
	reconcileInterval = 10 * time.Second
	// reconcileBatch is how many entries one sweep claims.
	reconcileBatch = 100
	// reconcileWorkers process the claimed entries in parallel.
	reconcileWorkers = 4
	// reconcileLease hides a claimed entry from other sweeps while it is
	// being worked on. It is longer than the per-entry budget so a live node
	// always finishes before the lease lapses, and short enough that a dead
	// one is forgiven quickly.
	reconcileLease = 3 * time.Minute
	// reconcileSweepBudget bounds one sweep. Whatever is not reached stays
	// due (its lease lapses) and is picked up next time, in order.
	reconcileSweepBudget = 2 * time.Minute
	// reconcileEntryBudget bounds one observation including network and accounting.
	reconcileEntryBudget = 30 * time.Second
	// reconcileHTTPTimeout bounds one fetch of a Monitor call.
	reconcileHTTPTimeout = 20 * time.Second
)

// ReconcileDeps are what the sweep needs beyond the settler itself. It does
// nothing until StartReconcile is called with all of them.
type ReconcileDeps struct {
	// Executor is shared with plugin jobs; the reconcile group keeps its own cap.
	Executor *background.Executor
	// Registry resolves the plugin named on an entry to its PlatformService.
	Registry core.PluginRegistry
	// Accounts loads the account that served the original request, with its
	// credentials - the same account the plugin already saw when it built the
	// upstream request - and gives its way out (Egress): a reconcile leaves
	// the deployment through the account's proxy as it stands now.
	Accounts core.AccountDirectory
	Slots    core.Slots
	Limiter  core.AccountLimiter
	// AllowPrivateUpstream mirrors the gateway's setting for the SSRF guard.
	AllowPrivateUpstream bool
	NodeID               string
	Logger               *slog.Logger
}

type reconciler struct {
	ReconcileDeps
	log   *slog.Logger
	group *background.Group
}

// StartReconcile prepares the reconcile sweep (core.usage.reconcile,
// ReconcileTaskSpec) until Stop. It is a no-op when a dependency is missing:
// a deployment without a plugin registry has no pre-charged rows to close
// either.
func (s *Service) StartReconcile(ctx context.Context, d ReconcileDeps) {
	if d.Registry == nil || d.Accounts == nil {
		return
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Executor == nil {
		d.Executor = background.New(8)
	}
	s.mu.Lock()
	if s.rec != nil || s.stopping {
		s.mu.Unlock()
		return
	}
	s.rec = &reconciler{ReconcileDeps: d, log: d.Logger.With("component", "reconcile", "node", d.NodeID)}
	ctx, s.recStop = context.WithCancel(context.WithoutCancel(ctx))
	s.rec.group = d.Executor.Group(ctx, reconcileWorkers, reconcileBatch*2)
	s.mu.Unlock()
}

// ReconcileTask is the cluster task that runs the reconcile sweep.
const ReconcileTask = "core.usage.reconcile"

// ReconcileTaskSpec is core.usage.reconcile: one sweep every
// reconcileInterval on one node. A run returns once every entry it claimed
// was checked, so its count and duration are the sweep's.
func (s *Service) ReconcileTaskSpec() core.TaskSpec {
	return core.TaskSpec{
		Name:  ReconcileTask,
		Title: core.LocalizedText{"en": "Reconcile pre-charged usage", "zh": "对账预扣用量"},
		Description: core.LocalizedText{
			"en": "Asks the plugins for the final usage of pre-charged requests that are due and settles them; an entry nobody can confirm by its deadline keeps its estimate.",
			"zh": "向插件查询到期的预扣请求的最终用量并结算；到截止时间仍无法确认的保留预估金额。",
		},
		Scope:   core.TaskCluster,
		Every:   reconcileInterval,
		Timeout: reconcileSweepBudget + reconcileEntryBudget,
		Handler: func(ctx context.Context, _ core.TaskRun) (core.TaskResult, error) {
			return core.TaskResult{Count: s.ReconcileDue(ctx)}, ctx.Err()
		},
	}
}

// ---------------------------------------------------------------- the sweep

// settleEntry is one claimed row of pending_settlements.
type settleEntry struct {
	id           int64
	pluginKey    string
	refID        string
	usageLogID   int64
	accountID    *int64
	attempts     int
	pollFailures int
	pollObserved bool
	pollFailed   bool
	createdAt    time.Time
	deadlineAt   time.Time
	task         *taskClaim
	account      core.AccountRef // the fixed account used by this observation
}

// ReconcileDue runs one sweep: claim the due entries and work through them,
// returning once every claimed entry was checked. It returns how many
// entries it claimed. The task framework runs it on one node at a time; a
// sweep that runs anyway beside another (a node of the previous release
// during an upgrade) only takes entries the other did not lease.
func (s *Service) ReconcileDue(ctx context.Context) int {
	r := s.rec
	if r == nil || !r.Executor.Allowed() {
		return 0
	}
	var claimed int
	_ = background.Scope(ctx, background.Work{Timeout: reconcileSweepBudget}, func(ctx context.Context) error {
		claimed = s.reconcileSweep(ctx)
		return nil
	})
	return claimed
}

func (s *Service) reconcileSweep(ctx context.Context) int {
	r := s.rec
	if !r.Executor.Allowed() {
		return 0
	}
	entries, err := s.claimDue(ctx, reconcileBatch)
	if err != nil {
		r.log.Error("reconcile: claim due entries", "err", err)
		return 0
	}
	s.cleanTaskReceipts(ctx)
	tasks, err := s.claimTasks(ctx, reconcileBatch)
	if err != nil {
		r.log.Error("reconcile: claim tasks", "err", err)
	} else {
		entries = append(entries, tasks...)
	}
	if len(entries) == 0 {
		return 0
	}
	var abandoned atomic.Int64
	ordered := interleaveByPlugin(entries)
	_ = r.group.Each(ctx, background.Work{}, len(ordered), func(ctx context.Context, index int) {
		if s.reconcileOne(ctx, ordered[index]) {
			abandoned.Add(1)
		}
	})
	// Abandoning is the outcome an operator has to know about: money was
	// kept on an estimate nobody could confirm.
	if n := abandoned.Load(); n > 0 {
		r.log.Error("reconcile: gave up on pre-charged entries; the estimate stands as the final charge",
			"entries", n, "of", len(entries))
	}
	return len(entries)
}

// claimDue takes the next due entries AND leases them in one statement: their
// next_check_at moves forward before any plugin is called, so a node that
// dies halfway through a sweep loses a lease rather than wedging an entry,
// and a second node cannot pick up what this one is already holding.
func (s *Service) claimDue(ctx context.Context, limit int) ([]*settleEntry, error) {
	g := store.G(ctx, s.db.Gorm)
	due := g.Model(&model.PendingSettlement{}).Select("id").
		Where("state = 'pending' AND next_check_at <= now() AND task_public_id IS NULL").
		Order("next_check_at").Limit(limit).Clauses(store.ForUpdate().SkipLocked())
	var rows []model.PendingSettlement
	err := g.Model(&rows).Clauses(claimedEntry).Where("id IN (?)", due).
		Updates(map[string]any{"next_check_at": gorm.Expr("now() + make_interval(secs => ?)", reconcileLease.Seconds())}).Error
	if err != nil {
		return nil, err
	}
	out := make([]*settleEntry, len(rows))
	for i, r := range rows {
		out[i] = &settleEntry{id: r.ID, pluginKey: r.PluginKey, refID: r.RefID, usageLogID: r.UsageLogID, accountID: r.AccountID,
			attempts: r.Attempts, pollFailures: r.PollFailures, createdAt: r.CreatedAt, deadlineAt: r.DeadlineAt}
	}
	return out, nil
}

// interleaveByPlugin round-robins the entries across their plugins. With
// four workers and a hundred entries of one slow plugin followed by one entry
// of a fast one, a plain ordering would leave the fast one waiting behind the
// whole slow batch; interleaved, it is reached in the first few rounds. The
// slow plugin still pays for being slow - in its own entries' latency - which
// is the only place that cost belongs.
func interleaveByPlugin(entries []*settleEntry) []*settleEntry {
	byPlugin := map[string][]*settleEntry{}
	var order []string
	for _, e := range entries {
		if _, ok := byPlugin[e.pluginKey]; !ok {
			order = append(order, e.pluginKey)
		}
		byPlugin[e.pluginKey] = append(byPlugin[e.pluginKey], e)
	}
	if len(order) < 2 {
		return entries
	}
	out := make([]*settleEntry, 0, len(entries))
	for len(out) < len(entries) {
		for _, k := range order {
			if q := byPlugin[k]; len(q) > 0 {
				out = append(out, q[0])
				byPlugin[k] = q[1:]
			}
		}
	}
	return out
}

// ---------------------------------------------------------------- one entry

// reservedRowState is the usage row an entry belongs to.
type reservedRowState struct {
	p         *pending
	status    string
	totalCost decimal.Decimal
	// endpoint and stream are the row's client endpoint (its path) and
	// stream mode: with p they decide the endpoint it went upstream on.
	endpoint string
	stream   bool
}

// reconcileOne checks one entry and applies the outcome. It reports whether
// the entry was abandoned.
func (s *Service) reconcileOne(ctx context.Context, e *settleEntry) bool {
	ctx, cancel := context.WithTimeoutCause(ctx, reconcileEntryBudget, errEntryBudget)
	defer cancel()
	return s.reconcileOneAdmitted(ctx, e)
}

func (s *Service) reconcileOneAdmitted(ctx context.Context, e *settleEntry) bool {
	if e.task != nil {
		return s.reconcileTask(ctx, e)
	}
	r := s.rec

	row, err := s.loadReserved(ctx, e.usageLogID)
	if err != nil {
		r.log.Error("reconcile: load usage row", "entry", e.id, "usage_log_id", e.usageLogID, "err", err)
		return false
	}
	if row.status != StatusReserved {
		// A human already refunded or re-billed this row, or another node
		// finished it. Close the entry rather than fight over it.
		s.closeEntry(ctx, e, SettleStateSettled, "usage row left the reserved state")
		return false
	}

	cfg := s.reconcileSettings(ctx)
	now := time.Now()
	switch {
	case !now.Before(e.deadlineAt):
		s.abandon(ctx, e, row, fmt.Sprintf("deadline %s passed", e.deadlineAt.UTC().Format(time.RFC3339)))
		return true
	case e.attempts >= cfg.maxAttempts:
		s.abandon(ctx, e, row, fmt.Sprintf("gave up after %d checks", e.attempts))
		return true
	}

	s.observe(ctx, e, row)
	return false
}

// askPlugin asks the plugin's Monitor about e on its account, held for the
// call.
func (s *Service) askPlugin(ctx context.Context, e *settleEntry, row *reservedRowState) (*pluginv1.ReconcileResult, error) {
	gen := s.rec.Registry.Current()
	if gen == nil {
		return nil, errors.New("no plugin generation loaded")
	}
	client := platformClientOf(gen, e.pluginKey)
	if client == nil {
		return nil, fmt.Errorf("plugin %q has no platform service", e.pluginKey)
	}
	if e.task != nil {
		var err error
		if e.task.paths, err = taskPaths(gen, e); err != nil {
			return nil, err
		}
	}
	ctx, acct, release, err := s.acquireTaskAccount(ctx, e)
	if err != nil {
		return nil, err
	}
	defer release()
	entry := &pluginv1.ReconcileEntry{
		RefId: e.refID, RequestId: row.p.RequestID, Attempts: int32(e.attempts),
		CreatedAtUnix: e.createdAt.Unix(), DeadlineAtUnix: e.deadlineAt.Unix(),
		Model: row.p.Model, Protocol: row.p.Protocol,
	}
	if e.task != nil {
		entry.TaskKind = e.task.kind
	}
	return s.askMonitor(ctx, e, observationCall{client: client, entry: entry, acct: acct})
}

// observationCall is one observation sent to a plugin: the platform client,
// the entry describing the request, and the account the plugin may act for.
type observationCall struct {
	client core.PlatformPlugin
	entry  *pluginv1.ReconcileEntry
	acct   *pluginv1.Account
}

// platformClientOf finds the PlatformService of the plugin that declared the
// platform whose reported usage made the reservation.
func platformClientOf(gen core.Generation, pluginKey string) core.PlatformPlugin {
	for _, pb := range gen.Platforms() {
		if pb.Plugin.Key == pluginKey && pb.Client != nil {
			return pb.Client
		}
	}
	return nil
}

// ---------------------------------------------------------------- helpers

// loadReserved reads everything needed to reprice and close one usage row.
func (s *Service) loadReserved(ctx context.Context, usageLogID int64) (*reservedRowState, error) {
	p := &pending{}
	st := &reservedRowState{p: p}
	row := frozenPrice(store.G(ctx, s.db.Gorm), ", u.billing_status, u.total_cost, u.endpoint, u.stream").Where("u.id = ?", usageLogID).Row()
	if err := scanPending(row, p, &st.status, &st.totalCost, &st.endpoint, &st.stream); err != nil {
		return nil, err
	}
	return st, nil
}

// claimedEntry returns the columns of a settleEntry from a claim.
var claimedEntry = clause.Returning{Columns: []clause.Column{{Name: "id"}, {Name: "plugin_key"}, {Name: "ref_id"},
	{Name: "usage_log_id"}, {Name: "account_id"}, {Name: "attempts"}, {Name: "poll_failures"}, {Name: "created_at"}, {Name: "deadline_at"}}}

// entryRow is the pending_settlements row id.
func entryRow(db *gorm.DB, id int64) *gorm.DB {
	return db.Model(&model.PendingSettlement{}).Where("id = ?", id)
}

// pollFailures counts e's poll: one more failure in a row, or none after
// an observation.
func pollFailures(e *settleEntry) clause.Expr {
	return gorm.Expr("CASE WHEN ? THEN poll_failures+1 WHEN ? THEN 0 ELSE poll_failures END", e.pollFailed, e.pollObserved)
}
