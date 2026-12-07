package moderation

import (
	"context"
	"encoding/json"
	"testing"
)

// GET /watchlist marks the entries of moderators (made before the user
// became one).
func TestWatchListStaff(t *testing.T) {
	p, h, fh := startDB(t, map[string]any{"mode": ModeObserve})
	decodeData[Watch](t, h.Do("POST", "/watchlist", nil, map[string]any{"user_id": 5}))
	fh.Authz = func(uid int64, _ string) bool { return uid == 6 }
	ctx := context.Background()
	db, err := p.db(ctx)
	if err == nil {
		err = db.Exec(`INSERT INTO plg_moderation__watchlist (user_id, level, source, since_at, violation_epoch, locked, updated_at)
			VALUES (6, 'observe', 'manual', now(), 1, false, now())`).Error
	}
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Data []WatchItem `json:"data"`
	}
	if err := json.Unmarshal(h.Do("GET", "/watchlist", nil, nil).GetBody(), &out); err != nil {
		t.Fatal(err)
	}
	staff := map[int64]bool{}
	for _, it := range out.Data {
		staff[it.UserID] = it.Staff
	}
	if len(staff) != 2 || !staff[6] || staff[5] {
		t.Fatalf("staff = %v", staff)
	}
}
