package simstate

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSimstateArchitectureGuards(t *testing.T) {
	allowedExternal := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore":          true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk":                        true,
		"github.com/tidwall/gjson":                                                  true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	prodFiles := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		prodFiles++
		raw, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		lines := bytes.Count(raw, []byte{'\n'})
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			lines++
		}
		if lines >= 380 {
			t.Errorf("production file %s has %d lines (must be < 380)", name, lines)
		}
		f, err := parser.ParseFile(fset, name, raw, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if ok && st.Fields != nil && len(st.Fields.List) > 32 {
				t.Errorf("%s: struct %s has %d flat fields (must be <= 32)", name, ts.Name.Name, len(st.Fields.List))
			}
			return true
		})
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(p, ".") && !allowedExternal[p] {
				t.Errorf("%s imports forbidden package %q (must remain acyclic and self-contained)", name, p)
			}
			if p == "os/exec" || p == "crypto/tls" || p == "net/http/cookiejar" || p == "net/http/httptrace" {
				t.Errorf("%s imports netguard-forbidden stdlib package %q", name, p)
			}
		}
	}
	if prodFiles == 0 {
		t.Fatal("expected non-zero production .go files in internal/simstate")
	}

	// Verify legacy shims and auth/OTel leakage are removed (per root AGENTS.md no-legacy-shim rule, [P1-1]).
	if _, hasDirect := reflect.TypeFor[ReasoningBindingEntry]().FieldByName("Direct"); hasDirect {
		t.Fatal("legacy ReasoningBindingEntry.Direct field must be deleted")
	}
	for _, forbiddenField := range []string{
		"AccountType", "AccessToken", "ChatGPTAccountID", "InstallationID",
		"PlanType", "FedRAMP", "UserAgent", "Originator",
	} {
		if _, leaked := reflect.TypeFor[PrepareInput]().FieldByName(forbiddenField); leaked {
			t.Fatalf("[P1-1] PrepareInput must not contain auth/persona field %q", forbiddenField)
		}
		if _, leaked := reflect.TypeFor[PrepareOutput]().FieldByName(forbiddenField); leaked {
			t.Fatalf("[P1-1] PrepareOutput must not contain auth/persona field %q", forbiddenField)
		}
	}
	var jar CookieJar
	if err := json.Unmarshal([]byte(`{"cookies":{"__cflb":"legacy-val"},"updated_at_ms":100}`), &jar); err != nil {
		t.Fatalf("Unmarshal CookieJar: %v", err)
	}
	if jar.Len() != 0 {
		t.Fatalf("legacy flat cookies map fallback must be removed, got %d entries", jar.Len())
	}
}

func TestUnifiedIsAuxHelperPredicateF02(t *testing.T) {
	cases := []struct {
		reqKind, threadSrc    string
		preferBorrow, isProbe bool
		want                  bool
	}{
		{"", "", false, false, false},
		{"responses", "user", false, false, false},
		{"prewarm", "user", false, false, false},
		{"compact", "user", false, false, false},
		{"compaction", "subagent", false, false, false},
		{"", "", false, true, true},
		{"", "user", true, false, true},
		{"probe", "", false, false, true},
		{"memory", "user", false, false, true},
		{"memory_consolidation", "", false, false, true},
		{"", "memory_consolidation", false, false, true},
		{"thread_title", "", false, false, true},
		{"", "thread_title", false, false, true},
		{"aux_helper", "", false, false, true},
	}
	for _, tc := range cases {
		if got := IsAuxHelper(tc.reqKind, tc.threadSrc, tc.preferBorrow, tc.isProbe); got != tc.want {
			t.Errorf("IsAuxHelper(%q, %q, %v, %v) = %v, want %v",
				tc.reqKind, tc.threadSrc, tc.preferBorrow, tc.isProbe, got, tc.want)
		}
	}
	if got := NormalizeAuxRequestKind("", "user", true, false); got != "aux_helper" {
		t.Fatalf("NormalizeAuxRequestKind PreferBorrow = %q, want aux_helper", got)
	}
	if got := NormalizeAuxRequestKind("memory", "user", true, false); got != "memory" {
		t.Fatalf("NormalizeAuxRequestKind memory = %q, want memory", got)
	}
}

func TestBroadcastMonotonicAcceptorF03(t *testing.T) {
	acc := AcceptBroadcast

	// 1. thr:meta:* rejects lower Revision, accepts equal or higher.
	if acc("thr:meta:7:t1", []byte(`{"rev":5}`), []byte(`{"rev":4}`)) {
		t.Fatal("thr:meta must reject incoming rev 4 < existing rev 5")
	}
	if !acc("thr:meta:7:t1", []byte(`{"rev":5}`), []byte(`{"rev":5}`)) ||
		!acc("thr:meta:7:t1", []byte(`{"rev":5}`), []byte(`{"rev":6}`)) {
		t.Fatal("thr:meta must accept incoming rev >= existing rev")
	}

	// 2. cli:pool:* rejects older SessionSeq or equal SessionSeq with older TurnSeq.
	if acc("cli:pool:7", []byte(`{"s_seq":10,"t_seq":3}`), []byte(`{"s_seq":9,"t_seq":99}`)) {
		t.Fatal("cli:pool must reject lower s_seq")
	}
	if acc("cli:pool:7", []byte(`{"s_seq":10,"t_seq":5}`), []byte(`{"s_seq":10,"t_seq":4}`)) {
		t.Fatal("cli:pool must reject equal s_seq with lower t_seq")
	}
	if !acc("cli:pool:7", []byte(`{"s_seq":10,"t_seq":5}`), []byte(`{"s_seq":10,"t_seq":6}`)) ||
		!acc("cli:pool:7", []byte(`{"s_seq":10,"t_seq":5}`), []byte(`{"s_seq":11,"t_seq":1}`)) {
		t.Fatal("cli:pool must accept newer (s_seq, t_seq)")
	}

	// 3. cli:state:* rejects older RebindGeneration or equal RebindGeneration with older TokenGeneration.
	if acc("cli:state:7", []byte(`{"token_gen":4}`), []byte(`{"token_gen":3}`)) {
		t.Fatal("cli:state must reject lower token_gen")
	}
	if acc("cli:state:7", []byte(`{"rebind_gen":2,"token_gen":1}`), []byte(`{"rebind_gen":1,"token_gen":99}`)) {
		t.Fatal("cli:state must reject lower rebind_gen even with higher token_gen")
	}
	if !acc("cli:state:7", []byte(`{"rebind_gen":1,"token_gen":99}`), []byte(`{"rebind_gen":2,"token_gen":1}`)) {
		t.Fatal("cli:state must accept higher rebind_gen")
	}
	if !acc("cli:state:7", []byte(`{"token_gen":4}`), []byte(`{"token_gen":4}`)) ||
		!acc("cli:state:7", []byte(`{"token_gen":4}`), []byte(`{"token_gen":5}`)) {
		t.Fatal("cli:state must accept token_gen >= existing")
	}
}
