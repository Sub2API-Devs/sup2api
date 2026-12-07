package moderation

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
)

// eventRec is one moderation record (table events), written in batches.
type eventRec struct {
	At               time.Time
	RequestID        string
	UserID           int64
	APIKeyID         int64
	GroupID          int64
	Model            string
	Protocol         string
	Endpoint         string // RequestMeta.endpoint (path pattern)
	SessionFp        string // RequestMeta.session_fingerprint ("" = no sticky session)
	Timing           string
	FlowID           int64
	FlowVersion      int
	Result           string
	Severity         string
	HitCategories    []string
	HighestCategory  string
	HighestScore     float64
	Trace            []byte
	InputFormat      string
	Text             *string
	TextChars        int
	TextHash         string
	ImageCount       int
	InputMessage     *string
	InputMessageSize int
	LatencyMs        int
	QueueMs          int
	KeepUntil        time.Time
	// Replayed: a cached hit replayed (hook.go replay), not a new violation.
	Replayed bool
	// FlowSource and FlowFallback: how the request found its flow
	// (flowMatch, CONTRACTS §72.17, 0.10.0); NULL when "".
	FlowSource   string
	FlowFallback *StaleBinding
	// SimHit: decided by the similarity block; SimConflict: the auditors
	// passed a request the similarity block found close to a blocked one
	// (simblock.go).
	SimHit      bool
	SimConflict bool
	// simEntry is the similarity entry the record makes once written
	// (simStore); not a column.
	simEntry *simPending
}

// fillFromTrace derives result, categories and severity.
func (r *eventRec) fillFromTrace(tr Trace, refused bool) {
	switch v := tr.verdict(); {
	case v == ResultHit && refused:
		r.Result = ResultBlock
	default:
		r.Result = v
	}
	r.HitCategories = []string{}
	for _, h := range tr.HitCategories() {
		r.HitCategories = append(r.HitCategories, h.Category)
		if r.HighestCategory == "" {
			r.HighestCategory, r.HighestScore = h.Category, h.Score
		}
	}
	if tr.Final == Hit {
		r.Severity = severityOf(r.HighestScore)
	}
	r.Trace, _ = json.Marshal(tr)
}

// legacyColumns fills events.verdict / action for 0.1 readers.
func (r *eventRec) legacyColumns() (verdict, action string) {
	switch r.Result {
	case ResultBlock:
		return VerdictBlock, ActionDeny
	case ResultHit:
		return VerdictFlag, ActionAllow
	case ResultError:
		return VerdictError, ActionAllow
	}
	return VerdictPass, ActionAllow
}

// fallbackColumns are events.flow_fallback_id and flow_fallback_reason (NULL
// without a fallback).
func (r *eventRec) fallbackColumns() (*int64, *string) {
	if r.FlowFallback == nil {
		return nil, nil
	}
	return &r.FlowFallback.FlowID, &r.FlowFallback.Reason
}

// dropInputMessages removes the input messages of a batch that failed to
// write and notes the reason in their traces; false = none had one.
func dropInputMessages(evs []eventRec, reason string) bool {
	dropped := false
	for i := range evs {
		e := &evs[i]
		if e.InputMessage == nil {
			continue
		}
		var tr Trace
		if json.Unmarshal(e.Trace, &tr) == nil {
			tr.InputMessageDropped = reason
			e.Trace, _ = json.Marshal(tr)
		}
		e.InputMessage, e.InputMessageSize, dropped = nil, 0, true
	}
	return dropped
}

func (r *eventRec) suspicious() bool { return r.Result == ResultHit || r.Result == ResultBlock }

// storable makes every text value of the record acceptable to PostgreSQL:
// text columns reject NUL and invalid UTF-8, jsonb also the \u0000 escape.
// The moderated text is normalized already (normalizeText); the metadata
// and the upstream answers in the trace are not under our control.
func (r *eventRec) storable() {
	for _, s := range []*string{&r.RequestID, &r.Model, &r.Protocol, &r.Endpoint, &r.SessionFp, &r.Timing,
		&r.Result, &r.Severity, &r.HighestCategory, &r.InputFormat, &r.TextHash} {
		*s = pgText(*s)
	}
	for i := range r.HitCategories {
		r.HitCategories[i] = pgText(r.HitCategories[i])
	}
	if r.Text != nil {
		t := pgText(*r.Text)
		r.Text = &t
	}
	if r.InputMessage != nil {
		m := string(pgJSON([]byte(*r.InputMessage)))
		r.InputMessage, r.InputMessageSize = &m, len(m)
	}
	r.Trace = pgJSON(r.Trace)
}

// storeEvents writes records and applies them to the watch list. When the write fails the records are written again without their
// input messages: those are the largest and least checked part of a record
// (new-api worker.go).
func (p *Plugin) storeEvents(ctx context.Context, evs []eventRec) error {
	ids, err := p.writeEvents(ctx, evs)
	if err != nil && ctx.Err() == nil && dropInputMessages(evs, "save_failed") {
		ids, err = p.writeEvents(ctx, evs)
	}
	if err != nil {
		return err
	}
	p.afterWrite(ctx, evs, ids)
	return nil
}

// retrySuspicious writes the suspicious records of a failed batch once more,
// one by one so a single bad record cannot take the others with it: they
// drive the watch list. It returns how
// many were stored.
func (p *Plugin) retrySuspicious(ctx context.Context, evs []eventRec) int {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	kept := 0
	for _, e := range evs {
		if !e.suspicious() {
			continue
		}
		if err := p.storeEvents(rctx, []eventRec{e}); err != nil {
			p.log.Warn("moderation: suspicious record lost", "user_id", e.UserID, "request_id", e.RequestID, "error", err.Error())
			continue
		}
		kept++
	}
	return kept
}

// row is the events row of the record. The 0.1 columns it leaves zero
// (reason, error, cached, llm_model, turns, tokens) are what 0.2 on writes.
func (r *eventRec) row() model.Event {
	verdict, action := r.legacyColumns()
	fallbackID, fallbackReason := r.fallbackColumns()
	// events.mode (0.1) and level are what 0.15.x wrote of a pre or a post
	// request (level_source is no longer written: the binding decides).
	mode := ModeObserve
	if r.Timing == TimingPre {
		mode = ModeEnforce
	}
	keepUntil := r.KeepUntil
	return model.Event{CreatedAt: r.At, RequestID: r.RequestID, UserID: r.UserID, APIKeyID: r.APIKeyID, GroupID: r.GroupID,
		Model: r.Model, Protocol: r.Protocol, Mode: mode, Verdict: verdict, Action: action, Categories: r.HitCategories,
		Severity: r.Severity, Text: r.Text, TextChars: r.TextChars, TextHash: r.TextHash, LatencyMs: r.LatencyMs, Result: r.Result,
		Timing: r.Timing, FlowID: r.FlowID, FlowVersion: r.FlowVersion, HighestCategory: r.HighestCategory,
		HighestScore: r.HighestScore, HitCategories: r.HitCategories, Trace: r.Trace, InputFormat: r.InputFormat,
		InputMessage: r.InputMessage, InputMessageSize: r.InputMessageSize, ImageCount: r.ImageCount, KeepUntil: &keepUntil,
		QueueMs: r.QueueMs, Endpoint: r.Endpoint, SessionFp: r.SessionFp, Replayed: r.Replayed,
		FlowSource: nullIfEmpty(r.FlowSource), FlowFallbackID: fallbackID, FlowFallbackReason: fallbackReason,
		Level: &mode, SimHit: r.SimHit, SimConflict: r.SimConflict}
}

// nullIfEmpty is NULL for "".
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// returningID makes an INSERT of events read back the ids only, not every
// column with a database default (GORM always reads something back).
var returningID = clause.Returning{Columns: columns("id")}

// writeEvents persists a batch, all of it or nothing, and returns the ids of
// its records. The ids are drawn first and written with the rows: the ids a
// multi-row INSERT returns come in an order PostgreSQL does not promise to
// be the order of its rows, so they could not be told apart.
func (p *Plugin) writeEvents(ctx context.Context, evs []eventRec) ([]int64, error) {
	db, err := p.db(ctx)
	if err != nil {
		return nil, err
	}
	// Drawn ascending: a batch's records get them in order, as they did
	// one INSERT each.
	ids, err := pgdb.NextIDs(db, model.Prefix+"events", len(evs))
	if err != nil {
		return nil, err
	}
	rows := make([]model.Event, len(evs))
	for i := range evs {
		evs[i].storable()
		rows[i] = evs[i].row()
		rows[i].ID = ids[i]
	}
	if err := pgdb.InsertAll(db, rows, returningID); err != nil {
		return nil, err
	}
	return ids, nil
}

// afterWrite applies the watch list (§72.8) to the suspicious records of a
// written batch and stores the similarity entries they make (simStore). A
// replayed cached hit is not a new violation (history sent again would count
// once per turn): it does not watch the user (new-api escalate.go
// onSuspicious); neither does a similarity block, for the same reason.
func (p *Plugin) afterWrite(ctx context.Context, evs []eventRec, ids []int64) {
	p.simStore(ctx, evs, ids)
	c := p.cfg.Load()
	watchChanged := false
	for i, e := range evs {
		if !e.suspicious() || e.Replayed || e.SimHit || e.UserID <= 0 || p.isStaff(ctx, e.UserID) {
			continue
		}
		changed, err := p.recordWatchHit(ctx, c, e, ids[i])
		if err != nil {
			p.log.Warn("moderation: watch list update failed", "user_id", e.UserID, "error", err.Error())
		}
		watchChanged = watchChanged || changed
	}
	if watchChanged {
		p.watchChanged(ctx)
	}
}

func newEpoch() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:]) >> 1)
}

// recordWatchHit applies a violation to the watch list: auto_watch
// (enterWatch), then the count on the user's entry (one per request id,
// countWatchHit). changed = the set of watched users changed.
func (p *Plugin) recordWatchHit(ctx context.Context, c *config, e eventRec, eventID int64) (changed bool, err error) {
	db, err := p.db(ctx)
	if err != nil {
		return false, err
	}
	now := p.now().UTC()
	err = db.Transaction(func(tx *gorm.DB) error {
		changed = false
		if err := lockUser(tx, e.UserID); err != nil {
			return err
		}
		w, found, expired, err := liveWatchEntry(tx, e.UserID, now)
		if err != nil {
			return err
		}
		w, found, entered, err := enterWatch(tx, c, w, found, e.UserID, now)
		if err != nil {
			return err
		}
		changed = expired || entered
		if found {
			if err := countWatchHit(tx, c, w, e, eventID, now); err != nil {
				return err
			}
		}
		if changed {
			return bumpWatch(tx)
		}
		return nil
	})
	return changed, err
}

// liveWatchEntry returns the user's unexpired watch entry (found=false: the
// user is not watched); an expired one is removed first (expired).
func liveWatchEntry(tx *gorm.DB, uid int64, now time.Time) (w Watch, found, expired bool, err error) {
	if w, found, err = loadWatch(tx, uid); err != nil || !found {
		return w, false, false, err
	}
	if w.ExpiresAt != nil && !now.Before(*w.ExpiresAt) {
		return w, false, true, expireEntry(tx, w)
	}
	return w, true, false, nil
}

// enterWatch adds a user who is not on the list when auto_watch is on
// (CONTRACTS §72.8): one change, one history row. The list only records
// (0.16.0): it no longer decides how a user is moderated, so the level
// column is written observe for the 0.15.x nodes of a rolling upgrade (where
// observe is what decides nothing beyond their default level). entered: an
// entry was added.
func enterWatch(tx *gorm.DB, c *config, w Watch, found bool, uid int64, now time.Time) (Watch, bool, bool, error) {
	if found || !c.AutoWatch {
		return w, found, false, nil
	}
	exp := now.Add(c.watchFor)
	w = Watch{UserID: uid, Source: "auto", SinceAt: now, ExpiresAt: &exp, ViolationEpoch: newEpoch()}
	err := tx.Create(&model.Watch{UserID: w.UserID, Level: LevelObserve, Source: w.Source, SinceAt: now, ExpiresAt: &exp,
		ViolationEpoch: w.ViolationEpoch, UpdatedAt: now}).Error
	if err != nil {
		return w, false, false, err
	}
	err = watchEvent(tx, watchChange{uid: uid, action: "auto_add", reason: "首次可疑记录 / first suspicious record"})
	return w, err == nil, err == nil, err
}

// countWatchHit counts a hit on the entry w: the violation once per request
// id, and the expiry extended to watch_days from now (new-api
// ApplyWatchHit).
func countWatchHit(tx *gorm.DB, c *config, w Watch, e eventRec, eventID int64, now time.Time) error {
	counted := false
	if e.RequestID != "" {
		var err error
		counted, err = pgdb.Exists(tx, tx.Model(&model.Event{}).
			Where("user_id = ? AND request_id = ? AND counted AND id <> ?", e.UserID, e.RequestID, eventID))
		if err != nil {
			return err
		}
	}
	expArg := w.ExpiresAt
	if w.ExpiresAt != nil {
		exp := now.Add(c.watchFor)
		if w.ExpiresAt.After(exp) {
			exp = *w.ExpiresAt
		}
		expArg = &exp
	}
	inc := 0
	if !counted {
		inc = 1
		err := tx.Model(&model.Event{}).Where("id = ?", eventID).
			Updates(map[string]any{"counted": true, "violation_epoch": w.ViolationEpoch}).Error
		if err != nil {
			return err
		}
	}
	return tx.Model(&model.Watch{}).Where("user_id = ?", e.UserID).Updates(map[string]any{"hit_count": gorm.Expr("hit_count + 1"),
		"hits_since_seen": gorm.Expr("hits_since_seen + 1"), "violation_count": gorm.Expr("violation_count + ?", inc),
		"last_hit_at": now, "expires_at": expArg, "updated_at": now}).Error
}

// lockUser serializes the changes of one user's watch entry and record
// reviews: it locks the user's row of block_subjects, created on first use.
// The table is named after the bans of 0.15.x (which also locked it); it is
// kept, unrenamed, as the per-user lock, so the 0.15.x nodes of a rolling
// upgrade take the same lock.
func lockUser(tx *gorm.DB, uid int64) error {
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.BlockSubject{UserID: uid}).Error; err != nil {
		return err
	}
	return tx.Clauses(forUpdate()).Where("user_id = ?", uid).Take(&model.BlockSubject{}).Error
}

func (p *Plugin) kickRefresh() {
	select {
	case p.refreshNow <- struct{}{}:
	default:
	}
}

// refreshLoop runs the one-time upgrade conversions until they are done and
// polls the config / watch versions every refreshEvery while moderation is
// enabled, and at once when kicked.
func (p *Plugin) refreshLoop(ctx context.Context) {
	defer p.wg.Done()
	t := time.NewTicker(p.refreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !p.cfg.Load().Enabled && p.upgraded.Load() {
				continue
			}
		case <-p.refreshNow:
		}
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := p.upgradeOnce(rctx); err != nil && ctx.Err() == nil {
			p.log.Warn("moderation: upgrade conversion failed; retried", "error", err.Error())
		}
		if err := p.pollVersions(rctx); err != nil && ctx.Err() == nil {
			p.log.Debug("moderation: config reload failed", "error", err.Error())
		}
		if err := p.simSync(rctx); err != nil && ctx.Err() == nil {
			p.log.Debug("moderation: similarity index sync failed", "error", err.Error())
		}
		cancel()
	}
}

func (p *Plugin) onBroadcast(reload func(context.Context) error) func(context.Context, pluginsdk.Broadcast) error {
	return func(ctx context.Context, _ pluginsdk.Broadcast) error {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return reload(rctx)
	}
}
