package pgdb_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// pgxModule is spelt in two pieces so that a search of the sources for pgx
// imports does not find this file.
const pgxModule = "github.com/jackc/" + "pgx"

// pgxDir is the one package outside the core that imports pgx: the driver's
// configuration (where the dial hook of the egress tunnel to the plugin's
// database goes) and the array type come from there for the core, the
// gateway and the SDK alike.
const pgxDir = "runtime-contract/gormpg/"

// noGoDirs hold dependencies, build output, Rust or web sources.
var noGoDirs = map[string]bool{
	"node_modules": true, "vendor": true, "target": true,
	"rust-bridge": true, "web-kit": true, "plugin-ui": true,
}

// No Go file of the SDK, the plugins, the gateway, the tools, the end-to-end
// tests, protocol-codec, runtime-contract, the shared Hub modules or the Hubs
// imports pgx but those of pgxDir,
// test files, testdata and overlays included (CONTRACTS §2, "插件数据库"):
// plugins speak GORM through Host.DB. The core has its own rule
// ([pgx-import] in internal/store/gormguard). The sibling directories are
// checked when the SDK sits in the repository; alone, the SDK is checked by
// itself.
func TestNoPgxImports(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen, roots := 0, 0
	pluginsSeen := map[string]bool{}
	for _, dir := range []string{"sdk", "runtime-contract", "next/plugins", "next/gateway", "next/tools", "next/e2e", "next/protocol-codec", "next/subhub", "next/subhub-client", "next/hubs"} {
		root := filepath.Join(repo, dir)
		if _, err := os.Stat(root); err != nil {
			continue
		}
		roots++
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && noGoDirs[d.Name()]:
				return filepath.SkipDir
			case d.IsDir() && dir == "next/plugins" && isNestedPluginModule(root, path):
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(path, ".go"):
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repo, path)
			rel = filepath.ToSlash(rel)
			seen++
			if dir == "next/plugins" {
				if relPlugin, err := filepath.Rel(root, path); err == nil {
					if plugin, _, _ := strings.Cut(filepath.ToSlash(relPlugin), "/"); plugin != "" && plugin != "." {
						pluginsSeen[plugin] = true
					}
				}
			}
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if (p == pgxModule || strings.HasPrefix(p, pgxModule+"/")) && !strings.HasPrefix(rel, pgxDir) {
					t.Errorf("%s imports %s: use the *gorm.DB of Host.DB (sdk/pgdb), and %s for what needs the driver", rel, p, pgxDir)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	switch {
	case seen == 0:
		t.Fatal("no Go file found")
	case roots > 1 && seen < 100:
		t.Fatalf("only %d Go files in the repository: the walk missed the tree", seen)
	case roots > 1 && len(pluginsSeen) < 17:
		t.Fatalf("only %d plugins scanned under next/plugins, want at least 17", len(pluginsSeen))
	}
}

// isNestedPluginModule reports whether path is a standalone Go module nested
// below a top-level plugin directory (next/plugins/<plugin>/<sub...>/go.mod).
func isNestedPluginModule(pluginsRoot, path string) bool {
	rel, err := filepath.Rel(pluginsRoot, path)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	if rel == "." || !strings.Contains(rel, "/") {
		return false
	}
	st, err := os.Stat(filepath.Join(path, "go.mod"))
	return err == nil && st.Mode().IsRegular()
}

func TestIsNestedPluginModule(t *testing.T) {
	pluginsRoot := t.TempDir()
	mustWrite := func(rel string) {
		t.Helper()
		full := filepath.Join(pluginsRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("module test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("codex/go.mod")
	mustWrite("codex/internal/svc.go")
	mustWrite("codex/codex-hub/go.mod")
	mustWrite("codex/companions/worker/go.mod")

	for _, tc := range []struct {
		rel  string
		want bool
	}{
		{".", false},
		{"codex", false},
		{"codex/internal", false},
		{"codex/codex-hub", true},
		{"codex/companions", false},
		{"codex/companions/worker", true},
	} {
		got := isNestedPluginModule(pluginsRoot, filepath.Join(pluginsRoot, filepath.FromSlash(tc.rel)))
		if got != tc.want {
			t.Errorf("isNestedPluginModule(%q) = %v, want %v", tc.rel, got, tc.want)
		}
	}
}
