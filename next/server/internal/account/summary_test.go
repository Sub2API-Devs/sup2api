package account

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// GET /accounts/summary counts live accounts by status over the caller's
// range: every account with account:read, its own with account:read:own
// only; without either it is 403.
func TestAccountSummaryFollowsOwnerScope(t *testing.T) {
	authz := fakeAuthz{keys: map[int64][]string{}}
	e := setupWith(t, authz)
	admin := e.uid
	alice := e.addUser("alice-summary@example.test")
	nobody := e.addUser("nobody-summary@example.test")
	authz.keys[admin], authz.keys[alice], authz.keys[nobody] = adminKeys, supplierKeys, nil
	insert := func(owner int64, status string, schedulable bool, deleted bool) {
		t.Helper()
		e.exec1(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, owner_id, status, schedulable, deleted_at)
			VALUES ('s', 'anthropic', 'apikey', ''::bytea, $1, $2, $3, CASE WHEN $4 THEN now() END) RETURNING id`, owner, status, schedulable, deleted)
	}
	insert(alice, "active", true, false)
	insert(alice, "active", false, false)
	insert(alice, "disabled", true, false)
	insert(alice, "active", true, true) // deleted: not counted
	insert(admin, "active", true, false)
	insert(admin, "auto_disabled", true, false)
	// Nobody's (owner_id NULL): only the full range counts it.
	e.exec1(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, status) VALUES ('s', 'anthropic', 'apikey', ''::bytea, 'disabled') RETURNING id`)
	// Holding both levels is the full range.
	both := e.addUser("both-summary@example.test")
	authz.keys[both] = append(slices.Clone(adminKeys), supplierKeys...)

	summary := func(uid int64) (int, map[string]any) {
		t.Helper()
		return e.doAs(uid, "GET", "/accounts/summary", nil)
	}
	for _, tc := range []struct {
		uid                                      int64
		total, available, autoDisabled, disabled float64
	}{
		{alice, 3, 1, 1, 1},
		{admin, 6, 2, 2, 2},
		{both, 6, 2, 2, 2},
	} {
		code, out := summary(tc.uid)
		d := data(out)
		if code != 200 || d["total"] != tc.total || d["available"] != tc.available || d["auto_disabled"] != tc.autoDisabled || d["disabled"] != tc.disabled {
			t.Fatalf("user %d: %d %v", tc.uid, code, out)
		}
	}
	if code, _ := summary(nobody); code != 403 {
		t.Fatalf("without account read: %d", code)
	}
}

// GET /accounts/type-counts counts what GET /accounts lists with the same
// query by account type, leaving out the type filter itself: the caller's
// range, the status / q / group filters and the orphaned rule apply, while
// plugin_key and type (even type alone, which the list refuses) are ignored.
func TestAccountTypeCountsFollowListFilters(t *testing.T) {
	authz := fakeAuthz{keys: map[int64][]string{}}
	e := setupWith(t, authz)
	admin := e.uid
	alice := e.addUser("alice-typecounts@example.test")
	nobody := e.addUser("nobody-typecounts@example.test")
	authz.keys[admin], authz.keys[alice], authz.keys[nobody] = adminKeys, supplierKeys, nil
	insert := func(owner int64, plugin, typ, name, status string) int64 {
		t.Helper()
		return e.exec1(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, owner_id, status)
			VALUES ($1, $2, $3, ''::bytea, $4, $5) RETURNING id`, name, plugin, typ, owner, status)
	}
	insert(alice, "anthropic", "apikey", "a-pro-1", "active")
	insert(alice, "anthropic", "apikey", "a-free-2", "disabled")
	insert(alice, "relay", "relay_key", "r-pro-3", "active")
	grouped := insert(admin, "relay", "relay_key", "r-free-4", "active")
	insert(admin, "gone", "x", "g-pro-5", "active") // plugin not in the generation: orphaned
	deleted := insert(admin, "anthropic", "apikey", "a-del-6", "active")
	e.exec1(`UPDATE accounts SET deleted_at = now() WHERE id = $1 RETURNING id`, deleted)
	g := e.exec1(`INSERT INTO groups (name) VALUES ('typecounts') RETURNING id`)
	e.exec1(`INSERT INTO account_groups (account_id, group_id) VALUES ($1, $2) RETURNING account_id`, grouped, g)

	counts := func(uid int64, query string) map[string]float64 {
		t.Helper()
		code, out := e.doAs(uid, "GET", "/accounts/type-counts"+query, nil)
		if code != 200 {
			t.Fatalf("%q as %d: %d %v", query, uid, code, out)
		}
		d := data(out)
		got := map[string]float64{"total": d["total"].(float64)}
		for _, it := range d["items"].([]any) {
			m := it.(map[string]any)
			got[m["plugin_key"].(string)+"/"+m["type"].(string)] = m["count"].(float64)
		}
		return got
	}
	for _, tc := range []struct {
		uid   int64
		query string
		want  map[string]float64
	}{
		{admin, "", map[string]float64{"total": 4, "anthropic/apikey": 2, "relay/relay_key": 2}},
		// The type filter of the list is not applied, nor refused alone.
		{admin, "?plugin_key=relay&type=relay_key", map[string]float64{"total": 4, "anthropic/apikey": 2, "relay/relay_key": 2}},
		{admin, "?type=apikey", map[string]float64{"total": 4, "anthropic/apikey": 2, "relay/relay_key": 2}},
		{admin, "?status=active", map[string]float64{"total": 3, "anthropic/apikey": 1, "relay/relay_key": 2}},
		{admin, "?q=pro", map[string]float64{"total": 2, "anthropic/apikey": 1, "relay/relay_key": 1}},
		{admin, fmt.Sprintf("?group_id=%d", g), map[string]float64{"total": 1, "relay/relay_key": 1}},
		{admin, "?orphaned=all", map[string]float64{"total": 5, "anthropic/apikey": 2, "relay/relay_key": 2, "gone/x": 1}},
		{admin, "?orphaned=true", map[string]float64{"total": 1, "gone/x": 1}},
		// account:read:own counts the caller's own accounts only, as the list.
		{alice, "", map[string]float64{"total": 3, "anthropic/apikey": 2, "relay/relay_key": 1}},
		{admin, "?status=nope", map[string]float64{"total": 0}},
	} {
		if got := counts(tc.uid, tc.query); !maps.Equal(got, tc.want) {
			t.Fatalf("%q as %d: got %v, want %v", tc.query, tc.uid, got, tc.want)
		}
		// The total is what the list reports for the same query, type filter dropped.
		if !strings.Contains(tc.query, "type") {
			_, out := e.doAs(tc.uid, "GET", "/accounts"+tc.query, nil)
			if total := out["page"].(map[string]any)["total"].(float64); total != tc.want["total"] {
				t.Fatalf("%q as %d: list total %v, counts total %v", tc.query, tc.uid, total, tc.want["total"])
			}
		}
	}
	if code, out := e.do("GET", "/accounts/type-counts?group_id=x", nil); code != 400 {
		t.Fatalf("bad group_id: %d %v", code, out)
	}
	if code, _ := e.doAs(nobody, "GET", "/accounts/type-counts", nil); code != 403 {
		t.Fatalf("without account read: %d", code)
	}
}

// A q of digits, with or without the "#" the logs show, also finds the
// account of that id, listed first on every page size; the accounts whose
// name holds q still match, and the type counts agree with the
// list. Other q still search names only.
func TestAccountListSearchByID(t *testing.T) {
	e := setup(t)
	insert := func(name string) int64 {
		t.Helper()
		return e.exec1(`INSERT INTO accounts (name, plugin_key, type, credentials_enc, owner_id, status)
			VALUES ($1, 'anthropic', 'apikey', ''::bytea, $2, 'active') RETURNING id`, name, e.uid)
	}
	target := insert("search-target")
	named := insert(fmt.Sprintf("search-named-%d", target)) // newer: listed first without the pin
	insert("search-other")

	list := func(query string) (float64, []int64) {
		t.Helper()
		code, out := e.do("GET", "/accounts?"+query, nil)
		if code != 200 {
			t.Fatalf("%q: %d %v", query, code, out)
		}
		var ids []int64
		for _, it := range out["data"].([]any) {
			ids = append(ids, int64(it.(map[string]any)["id"].(float64)))
		}
		return out["page"].(map[string]any)["total"].(float64), ids
	}
	// The digits find the id's account and, after it, the names holding them;
	// "#<id>" finds the id's account and the names holding "#<id>" (none).
	id := fmt.Sprint(target)
	for _, tc := range []struct {
		q    string
		want []int64
	}{
		{id, []int64{target, named}},
		{"%23" + id, []int64{target}},
		{"%20%23" + id + "%20", []int64{target}},
	} {
		if total, ids := list("q=" + tc.q); total != float64(len(tc.want)) || !slices.Equal(ids, tc.want) {
			t.Fatalf("q=%s: total %v, ids %v, want %v", tc.q, total, ids, tc.want)
		}
		// The id's account stays on the first page however small.
		if total, ids := list("page_size=1&q=" + tc.q); total != float64(len(tc.want)) || !slices.Equal(ids, []int64{target}) {
			t.Fatalf("q=%s page_size=1: total %v, ids %v", tc.q, total, ids)
		}
		code, out := e.do("GET", "/accounts/type-counts?q="+tc.q, nil)
		if d := data(out); code != 200 || d["total"].(float64) != float64(len(tc.want)) ||
			len(d["items"].([]any)) != 1 || d["items"].([]any)[0].(map[string]any)["count"].(float64) != float64(len(tc.want)) {
			t.Fatalf("type-counts q=%s: %d %v", tc.q, code, out)
		}
	}
	// Not digits: names only.
	if total, ids := list("q=search-named"); total != 1 || !slices.Equal(ids, []int64{named}) {
		t.Fatalf("q=search-named: total %v, ids %v", total, ids)
	}
	if total, _ := list("q=%23search"); total != 0 {
		t.Fatalf("q=#search: total %v", total)
	}
	// Digits too long for an id are still part of a name.
	if total, _ := list("q=99999999999999999999"); total != 0 {
		t.Fatalf("q of 20 digits: total %v", total)
	}
}
