package install

import (
	"context"
	"testing"
)

// seenRefresher records, for each local refresh, the plugin's kv status in
// the database at that moment.
type seenRefresher struct {
	e    revokedEnv
	seen []string
}

func (r *seenRefresher) RefreshPlugin(_ context.Context, key string) {
	r.seen = append(r.seen, key+":"+r.e.statuses("0.1.0")["kv"])
}

// A grant write refreshes this node's instances before it returns, after
// its commit: the next Host call on this node already sees it.
func TestGrantWritesRefreshTheLocalInstancesAfterCommit(t *testing.T) {
	e := revokedEnv{env: newEnv(t), t: t}
	ctx := context.Background()
	e.upload("0.1.0", true)
	if err := e.consent("0.1.0", ConsentRequest{}); err != nil {
		t.Fatal(err)
	}
	e.activate("0.1.0", true)
	r := &seenRefresher{e: e}
	e.svc.d.Local = r
	if err := e.svc.RevokeGrant(ctx, "mini", "kv", e.admin); err != nil {
		t.Fatal(err)
	}
	if len(r.seen) != 1 || r.seen[0] != "mini:"+GrantRevoked {
		t.Fatalf("refreshes after the revocation = %v", r.seen)
	}
	if _, err := e.svc.SetGrant(ctx, "mini", "kv", nil, e.admin); err != nil {
		t.Fatal(err)
	}
	if len(r.seen) != 2 || r.seen[1] != "mini:"+GrantGranted {
		t.Fatalf("refreshes after the grant = %v", r.seen)
	}
}
