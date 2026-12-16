package moderation

import (
	"context"
	"errors"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
)

// Every step of the cleanup stops when its context ends: the job returns an
// error, the batches and the watch expiry delete nothing more.
func TestCleanupStopsWithContext(t *testing.T) {
	p, _, _ := startDB(t, map[string]any{"enabled": true})
	ctx := context.Background()
	db, _ := p.db(ctx)
	if err := db.Exec(`INSERT INTO plg_moderation__events (user_id, mode, verdict, action, result, keep_until)
		SELECT 1, 'observe', 'pass', 'allow', 'pass', now() - interval '1 hour' FROM generate_series(1, 5)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO plg_moderation__watchlist (user_id, level, source, expires_at) VALUES (5,'observe','auto', now() - interval '1 minute')`).Error; err != nil {
		t.Fatal(err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	n, err := deleteBatches(done, db, &model.Event{}, db.Model(&model.Event{}).Select("ctid").Where("keep_until < now()"))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("batches after cancel = %d %v", n, err)
	}
	if n, err := p.expireWatch(done, time.Now()); n != 0 || err == nil {
		t.Fatalf("watch expiry after cancel = %d %v", n, err)
	}
	if out, err := p.RunJob(done, &pluginv1.RunJobRequest{JobId: JobCleanup}); err == nil {
		t.Fatalf("cleanup after cancel = %v", out)
	}
	var events, watch int64
	if err := db.Model(&model.Event{}).Count(&events).Error; err != nil || events != 5 {
		t.Fatalf("events = %d %v", events, err)
	}
	if err := db.Model(&model.Watch{}).Count(&watch).Error; err != nil || watch != 1 {
		t.Fatalf("watch entries = %d %v", watch, err)
	}
}

// A record says what decided it: a replayed cached hit (exact) or the
// auditors; the similarity block's "similar" is gone (0.16.1).
func TestEventMatch(t *testing.T) {
	if m := eventOf(model.Event{Replayed: true}).Match; m != MatchExact {
		t.Fatalf("replayed = %q", m)
	}
	if m := eventOf(model.Event{}).Match; m != MatchAuditor {
		t.Fatalf("auditor record = %q", m)
	}
}
