package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	testKey = "sak_test"
	testUA  = "codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)"
)

var sensitive = []string{"access_token", "refresh_token", "id_token"}

// fakeConsole is the part of the console API the command uses, keeping
// the credentials as the core does: GET masks the sensitive fields, PATCH
// restores a masked one from the stored value and replaces the rest.
type fakeConsole struct {
	mu      sync.Mutex
	plugin  map[int64]string
	creds   map[int64]map[string]any
	patches int
}

func (f *fakeConsole) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		http.Error(w, `{"error":{}}`, http.StatusUnauthorized)
		return
	}
	data := func(v any, extra string) {
		b, _ := json.Marshal(v)
		_, _ = w.Write([]byte(`{"data":` + string(b) + extra + `}`))
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/p/codex/agent/default":
		data(map[string]string{"user_agent": testUA}, "")
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts":
		if r.URL.Query().Get("plugin_key") != "codex" {
			http.Error(w, "plugin_key", http.StatusBadRequest)
			return
		}
		// One row per page, to page through.
		ids := []int64{}
		for id, key := range f.plugin {
			if key == "codex" {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		p, _ := strconv.Atoi(r.URL.Query().Get("page"))
		rows := []map[string]int64{}
		if p >= 1 && p <= len(ids) {
			rows = append(rows, map[string]int64{"id": ids[p-1]})
		}
		data(rows, `,"page":{"page":`+strconv.Itoa(p)+`,"page_size":1,"total":`+strconv.Itoa(len(ids))+`}`)
	case strings.HasPrefix(r.URL.Path, "/api/v1/accounts/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/v1/accounts/"), 10, 64)
		stored, ok := f.creds[id]
		if !ok {
			http.Error(w, `{"error":{}}`, http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPatch {
			var in struct {
				Credentials map[string]any `json:"credentials"`
			}
			dec := json.NewDecoder(r.Body)
			dec.UseNumber()
			if err := dec.Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for _, k := range sensitive {
				if in.Credentials[k] == "******" {
					in.Credentials[k] = stored[k]
				}
			}
			f.creds[id] = in.Credentials
			f.patches++
			data(map[string]any{"id": id}, "")
			return
		}
		view := maps.Clone(stored)
		for _, k := range sensitive {
			if _, ok := view[k]; ok {
				view[k] = "******"
			}
		}
		data(map[string]any{"id": id, "name": "acct-" + strconv.FormatInt(id, 10), "plugin_key": f.plugin[id], "credentials": view}, "")
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeConsole) snapshot() map[int64]map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int64]map[string]any{}
	for id, c := range f.creds {
		out[id] = maps.Clone(c)
	}
	return out
}

const ownInst = "550e8400-e29b-41d4-a716-446655440000"

func newFake() *fakeConsole {
	return &fakeConsole{
		plugin: map[int64]string{1: "codex", 2: "codex", 3: "codex", 9: "openai"},
		creds: map[int64]map[string]any{
			// Neither: both are frozen.
			1: {"access_token": "at-1", "refresh_token": "rt-1", "expires_at": json.Number("1800000123")},
			// Own User-Agent, no installation_id.
			2: {"access_token": "at-2", "user_agent": "my-agent/1 (Linux 6.12.0; x86_64) xterm"},
			// Both of its own: untouched.
			3: {"access_token": "at-3", "user_agent": "my-agent/1 (Linux 6.12.0; x86_64) xterm", "installation_id": ownInst},
			// Another plugin's account.
			9: {"api_key": "sk"},
		},
	}
}

func runLines(t *testing.T, srv *httptest.Server, c config) (int, []change) {
	t.Helper()
	var out bytes.Buffer
	n, err := run(context.Background(), console{client: srv.Client(), base: srv.URL, key: testKey}, c, &out)
	if err != nil {
		t.Fatal(err)
	}
	var lines []change
	dec := json.NewDecoder(&out)
	for dec.More() {
		var ch change
		if err := dec.Decode(&ch); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, ch)
	}
	if len(lines) != n {
		t.Fatalf("%d lines for %d changes", len(lines), n)
	}
	return n, lines
}

func TestFreezeRun(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	before := f.snapshot()

	// Dry run: the plan, nothing written.
	n, lines := runLines(t, srv, config{})
	if n != 2 || f.patches != 0 || !reflect.DeepEqual(f.snapshot(), before) {
		t.Fatalf("dry run: %d changes, %d patches", n, f.patches)
	}
	if lines[0].ID != 1 || !reflect.DeepEqual(lines[0].Fields, []string{"user_agent", "installation_id"}) || lines[0].UserAgent != testUA || lines[0].Applied ||
		lines[1].ID != 2 || !reflect.DeepEqual(lines[1].Fields, []string{"installation_id"}) {
		t.Fatalf("dry run lines = %+v", lines)
	}

	// Apply: the tokens stay, the values are written, the others untouched.
	nApply, applyLines := runLines(t, srv, config{apply: true})
	if nApply != 2 || f.patches != 2 {
		t.Fatalf("apply: %d changes, %d patches", nApply, f.patches)
	}
	frozen := f.snapshot()
	a1 := frozen[1]
	if a1["access_token"] != "at-1" || a1["refresh_token"] != "rt-1" || a1["expires_at"] != json.Number("1800000123") ||
		a1["user_agent"] != testUA || a1["frozen_user_agent"] != testUA || a1["installation_id"] != applyLines[0].InstallationID {
		t.Fatalf("account 1 = %v", a1)
	}
	if frozen[2]["user_agent"] != before[2]["user_agent"] || frozen[2]["frozen_user_agent"] != nil || frozen[2]["installation_id"] != applyLines[1].InstallationID {
		t.Fatalf("account 2 = %v", frozen[2])
	}
	if !reflect.DeepEqual(frozen[3], before[3]) || !reflect.DeepEqual(frozen[9], before[9]) {
		t.Fatalf("untouched accounts changed: %v %v", frozen[3], frozen[9])
	}

	// Again: nothing to do.
	if n, _ := runLines(t, srv, config{apply: true}); n != 0 || f.patches != 2 || !reflect.DeepEqual(f.snapshot(), frozen) {
		t.Fatalf("second apply: %d changes, %d patches", n, f.patches)
	}

	// Rollback: only account 1's written User-Agent goes; installation_id stays.
	n, lines = runLines(t, srv, config{apply: true, rollback: true})
	if n != 1 || lines[0].ID != 1 || lines[0].Action != "rollback" {
		t.Fatalf("rollback = %+v", lines)
	}
	back := f.snapshot()
	if _, ok := back[1]["user_agent"]; ok || back[1]["frozen_user_agent"] != nil || back[1]["installation_id"] != a1["installation_id"] || back[1]["access_token"] != "at-1" {
		t.Fatalf("account 1 after rollback = %v", back[1])
	}
	if n, _ := runLines(t, srv, config{apply: true, rollback: true}); n != 0 {
		t.Fatalf("second rollback: %d changes", n)
	}
}

// -ids limits the run; another plugin's account is skipped.
func TestFreezeRunIDs(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	if n, lines := runLines(t, srv, config{apply: true, ids: []int64{2, 9}}); n != 1 || lines[0].ID != 2 || f.patches != 1 {
		t.Fatalf("ids run: %+v", lines)
	}
	if ids, err := parseIDs(" 1, 2,,"); err != nil || !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Fatalf("parseIDs = %v %v", ids, err)
	}
	if _, err := parseIDs("1,x"); err == nil {
		t.Fatal("parseIDs accepted x")
	}
}

// A refused request stops the run with the console's answer.
func TestFreezeRunRefused(t *testing.T) {
	srv := httptest.NewServer(newFake())
	defer srv.Close()
	_, err := run(context.Background(), console{client: srv.Client(), base: srv.URL, key: "sak_wrong"}, config{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
}
