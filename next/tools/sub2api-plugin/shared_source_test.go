package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sharedModulePath = "github.com/Sub2API-Devs/sup2api/next/subhub-client"

// sharedFixture is a repository of the layout of next/: plugins/demo replaces
// the host contract modules and a module shared with other plugins.
type sharedFixture struct {
	t    *testing.T
	root string
}

func newSharedFixture(t *testing.T) *sharedFixture {
	t.Helper()
	f := &sharedFixture{t: t, root: t.TempDir()}
	f.write("sdk/go.mod", "module github.com/Sub2API-Devs/sup2api/next/sdk\n\ngo 1.27\n")
	f.write("sdk/sdk.go", "package sdk\n")
	f.write("runtime-contract/go.mod", "module github.com/Sub2API-Devs/sup2api/next/runtime-contract\n\ngo 1.27\n")
	f.write("runtime-contract/rc.go", "package rc\n")
	f.write("subhub-client/go.mod", "module "+sharedModulePath+"\n\ngo 1.27\n\n"+
		"replace github.com/Sub2API-Devs/sup2api/next/sdk => ../sdk\n")
	f.write("subhub-client/client.go", "package subhubclient\n")
	f.write("subhub-client/client_test.go", "package subhubclient\n")
	f.write("subhub-client/README.md", "# client\n")
	f.write("plugins/demo/manifest.json", demoManifest)
	f.write("plugins/demo/main.go", "package main\nfunc main() {}\n")
	f.replaces("../../subhub-client")
	return f
}

func (f *sharedFixture) write(name, body string) {
	f.t.Helper()
	writeFile(f.t, filepath.Join(f.root, filepath.FromSlash(name)), body)
}

// replaces writes the plugin's go.mod; client "" leaves the shared module out.
func (f *sharedFixture) replaces(client string) {
	f.t.Helper()
	mod := "module example.com/demo\n\ngo 1.27\n\n" +
		"replace github.com/Sub2API-Devs/sup2api/next/sdk => ../../sdk\n\n" +
		"replace github.com/Sub2API-Devs/sup2api/next/runtime-contract => ../../runtime-contract\n"
	if client != "" {
		mod += "\nreplace " + sharedModulePath + " => " + client + "\n"
	}
	f.write("plugins/demo/go.mod", mod)
}

func (f *sharedFixture) digest() string {
	f.t.Helper()
	d, err := pluginDigest(filepath.Join(f.root, "plugins", "demo"))
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func TestPluginDigestHashesSharedModule(t *testing.T) {
	for _, tc := range []struct {
		file    string
		changes bool
	}{
		{"sdk/sdk.go", false},
		{"runtime-contract/rc.go", false},
		{"subhub-client/client_test.go", false},
		{"subhub-client/README.md", false},
		{"subhub-client/go.sum", false},
		{"subhub-client/testdata/a.go", false},
		{"subhub-client/ui/a.spec.ts", false},
		{"subhub-client/ui/node_modules/a.ts", false},
		{"subhub-client/ui/dist/a.js", false},
		{"subhub-client/client.go", true},
		{"subhub-client/internal/new.go", true},
		{"subhub-client/ui/a.ts", true},
		{"subhub-client/defaults.json", true},
		{"subhub-client/internal/schema.sql", true},
		{"subhub-client/internal/words.txt", true},
		{"subhub-client/.hidden.json", false},
		{"subhub-client/ui/package-lock.json", false},
		{"subhub-client/ui/pnpm-lock.yaml", false},
		{"subhub-client/testdata/a.json", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			f := newSharedFixture(t)
			before := f.digest()
			f.write(tc.file, "package edited\n")
			if got := f.digest(); (got != before) != tc.changes {
				t.Fatalf("changed = %v, want %v", got != before, tc.changes)
			}
		})
	}
}

// A build follows links the digest would not.
func TestPluginDigestRefusesSharedSymlinks(t *testing.T) {
	for link, refused := range map[string]bool{
		"subhub-client/linked.go":            true,
		"subhub-client/internal":             true,
		"subhub-client/linked.json":          true,
		"subhub/plugin-ui/src/linked.ts":     true,
		"subhub-client/node_modules":         false,
		"subhub/plugin-ui/node_modules":      false,
		"plugins/demo/internal/linked.go":    false,
		"subhub-client/testdata/linked.json": false,
	} {
		t.Run(link, func(t *testing.T) {
			f := newSharedUIFixture(t)
			f.write(demoUIFile, demoUIImport)
			f.write("elsewhere/a.go", "package a\n")
			before := f.digest()
			at := filepath.Join(f.root, filepath.FromSlash(link))
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.root, "elsewhere", "a.go"), at); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			got, err := pluginDigest(filepath.Join(f.root, "plugins", "demo"))
			if refused != (err != nil) || err != nil && !strings.Contains(err.Error(), "symbolic link") {
				t.Fatalf("err = %v, want refused = %v", err, refused)
			}
			if !refused && got != before {
				t.Fatalf("a link that does not count changed the digest")
			}
		})
	}
}

// The digest of a plugin that replaces only the host contract modules is the
// one released versions are registered with.
func TestPluginDigestHostContractOnly(t *testing.T) {
	f := newSharedFixture(t)
	withShared := f.digest()
	f.replaces("")
	contractOnly := f.digest()
	if withShared == contractOnly {
		t.Fatal("the shared module does not count")
	}
	if err := os.Remove(filepath.Join(f.root, "plugins", "demo", "go.mod")); err != nil {
		t.Fatal(err)
	}
	if got := f.digest(); got != contractOnly {
		t.Fatalf("host contract replaces changed the digest: %s, want %s", contractOnly, got)
	}
}

// A contract module is recognized by what its go.mod declares as well.
func TestPluginDigestContractModuleByDeclaration(t *testing.T) {
	f := newSharedFixture(t)
	f.replaces("../../sdk")
	before := f.digest()
	f.write("sdk/sdk.go", "package sdk\n\nvar V = 1\n")
	if f.digest() != before {
		t.Fatal("editing the SDK under another replaced name changed the digest")
	}
}

func TestPluginDigestSharedModuleClosure(t *testing.T) {
	f := newSharedFixture(t)
	// client -> base -> client is a cycle.
	f.write("subhub-client/go.mod", "module "+sharedModulePath+"\n\ngo 1.27\n\nreplace example.com/base => ../base\n")
	f.write("base/go.mod", "module example.com/base\n\ngo 1.27\n\nreplace "+sharedModulePath+" => ../subhub-client\n")
	f.write("base/base.go", "package base\n")
	before := f.digest()
	f.write("base/base.go", "package base\n\nvar V = 1\n")
	if f.digest() == before {
		t.Fatal("editing a module the shared module replaces did not change the digest")
	}
}

func TestPluginDigestSharedModuleLocationIndependent(t *testing.T) {
	f := newSharedFixture(t)
	want := f.digest()
	if err := os.Rename(filepath.Join(f.root, "subhub-client"), filepath.Join(f.root, "moved")); err != nil {
		t.Fatal(err)
	}
	f.replaces("../../moved")
	if got := f.digest(); got != want {
		t.Fatalf("digest depends on where the module is: %s, want %s", got, want)
	}
	f.replaces("../../missing")
	if _, err := pluginDigest(filepath.Join(f.root, "plugins", "demo")); err == nil {
		t.Fatal("a missing shared module was ignored")
	}
}

// Every way to name the plugin's directory gives the same digest.
func TestPluginDigestRelativeDir(t *testing.T) {
	f := newSharedFixture(t)
	want := f.digest()
	t.Chdir(filepath.Join(f.root, "plugins"))
	for _, dir := range []string{"demo", "./demo/", "../plugins/demo"} {
		if got, err := pluginDigest(dir); err != nil || got != want {
			t.Fatalf("%s: %s (%v), want %s", dir, got, err, want)
		}
	}
}

func TestReleasedCheckCatchesSharedModuleChange(t *testing.T) {
	f := newReleasedFixture(t)
	shared := newSharedFixture(t)
	f.plugins = filepath.Join(shared.root, "plugins")
	f.register("tester", "0.1.0", shared.digest())
	if out, ok := f.check(t, "--strict"); !ok {
		t.Fatalf("unchanged sources refused: %s", out)
	}
	shared.write("subhub-client/client.go", "package subhubclient\n\nvar V = 1\n")
	out, ok := f.check(t, "--strict")
	if ok || !strings.Contains(out, "changed without a version bump") {
		t.Fatalf("ok = %v, want the change refused: %s", ok, out)
	}
	bumped := strings.Replace(demoManifest, `"0.1.0"`, `"0.1.1"`, 1)
	if bumped == demoManifest {
		t.Fatal("demoManifest has no version 0.1.0")
	}
	shared.write("plugins/demo/manifest.json", bumped)
	if out, ok := f.check(t, "--strict"); !ok {
		t.Fatalf("bumped version refused: %s", out)
	}
}

// The digest computed before shared modules counted: released versions are
// registered with such digests, so a plugin without one must keep it.
func TestPluginDigestWithoutSharedModuleIsUnchanged(t *testing.T) {
	const want = "sha256:773241cf969342abdcadf027c1dbf753e6781da0d88102c274b512313ca78ac9"
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "manifest.json"), "{\"key\": \"demo\"}\n")
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n")
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/demo\n\ngo 1.27\n\n"+
		"replace github.com/Sub2API-Devs/sup2api/next/sdk => ../../sdk\n\n"+
		"replace github.com/Sub2API-Devs/sup2api/next/runtime-contract => ../../runtime-contract\n")
	if got, err := pluginDigest(dir); err != nil || got != want {
		t.Fatalf("digest %s (%v), want %s", got, err, want)
	}
}

const (
	sharedUIFile = "subhub/plugin-ui/src/bilingual.ts"
	demoUIFile   = "plugins/demo/ui/native/src/entry.ts"
	demoUIImport = "export * from '../../../../../subhub/plugin-ui/src/bilingual'\n"
)

func newSharedUIFixture(t *testing.T) *sharedFixture {
	t.Helper()
	f := newSharedFixture(t)
	f.write(sharedUIFile, "export const a = 1\n")
	f.write(demoUIFile, "export {}\n")
	return f
}

// A plugin that does not build the shared UI in keeps the digest its released
// versions are registered with, whatever happens to the shared UI.
func TestPluginDigestWithoutSharedUI(t *testing.T) {
	for name, edit := range map[string]func(*sharedFixture){
		"no reference": func(*sharedFixture) {},
		"in a test": func(f *sharedFixture) {
			f.write("plugins/demo/ui/native/src/entry.spec.ts", demoUIImport)
		},
		"in a comment": func(f *sharedFixture) {
			f.write(demoUIFile, "// Like subhub/plugin-ui does.\nexport {}\n")
		},
		"in the build output": func(f *sharedFixture) {
			f.write("plugins/demo/ui/native/dist/entry.js", demoUIImport)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSharedUIFixture(t)
			edit(f)
			before := f.digest()
			f.write(sharedUIFile, "export const a = 2\n")
			if got := f.digest(); got != before {
				t.Fatalf("the shared UI changed the digest: %s, want %s", got, before)
			}
			if err := os.RemoveAll(filepath.Join(f.root, "subhub")); err != nil {
				t.Fatal(err)
			}
			if got := f.digest(); got != before {
				t.Fatalf("the shared UI is part of the digest: %s, want %s", got, before)
			}
		})
	}
}

func TestPluginDigestHashesSharedUI(t *testing.T) {
	for name, ref := range map[string][2]string{
		"relative import": {demoUIFile, demoUIImport},
		"package import":  {demoUIFile, `import { a } from "@subhub/plugin-ui"` + "\n"},
		"vue":             {"plugins/demo/ui/native/src/A.vue", "<script setup lang=\"ts\">\n" + demoUIImport + "</script>\n"},
		"tsconfig path":   {"plugins/demo/ui/native/tsconfig.json", `{"include": ["../../../../subhub/plugin-ui/src/*.ts"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSharedUIFixture(t)
			f.write(ref[0], ref[1])
			for file, changes := range map[string]bool{
				sharedUIFile:                              true,
				"subhub/plugin-ui/src/Dialog.vue":         true,
				"subhub/plugin-ui/src/dialog.css":         true,
				"subhub/plugin-ui/src/bilingual.spec.ts":  false,
				"subhub/plugin-ui/src/bilingual.test.ts":  false,
				"subhub/plugin-ui/README.md":              false,
				"subhub/plugin-ui/package-lock.json":      false,
				"subhub/plugin-ui/node_modules/a/main.js": false,
				"subhub/plugin-ui/dist/index.js":          false,
				"subhub/web-kit/src/bilingual.ts":         false,
			} {
				before := f.digest()
				f.write(file, "edited\n")
				if got := f.digest(); (got != before) != changes {
					t.Errorf("%s: changed = %v, want %v", file, got != before, changes)
				}
			}
			if err := os.RemoveAll(filepath.Join(f.root, "subhub")); err != nil {
				t.Fatal(err)
			}
			if _, err := pluginDigest(filepath.Join(f.root, "plugins", "demo")); err == nil {
				t.Error("a missing shared UI was ignored")
			}
		})
	}
}

// The codex plugin of this repository builds the shared UI in.
func TestSharedUIDirOfCodex(t *testing.T) {
	want, err := filepath.Abs(filepath.Join("..", "..", "subhub", "plugin-ui"))
	if err != nil {
		t.Fatal(err)
	}
	if want, err = filepath.EvalSymlinks(want); err != nil {
		t.Fatal(err)
	}
	if got, err := sharedUIDir(filepath.Join("..", "..", "plugins", "codex")); err != nil || got != want {
		t.Fatalf("%q (%v), want %q", got, err, want)
	}
}

func TestReleasedCheckCatchesSharedUIChange(t *testing.T) {
	f := newReleasedFixture(t)
	shared := newSharedUIFixture(t)
	shared.write(demoUIFile, demoUIImport)
	f.plugins = filepath.Join(shared.root, "plugins")
	f.register("tester", "0.1.0", shared.digest())
	if out, ok := f.check(t, "--strict"); !ok {
		t.Fatalf("unchanged sources refused: %s", out)
	}
	shared.write(sharedUIFile, "export const a = 2\n")
	out, ok := f.check(t, "--strict")
	if ok || !strings.Contains(out, "changed without a version bump") {
		t.Fatalf("ok = %v, want the change refused: %s", ok, out)
	}
}
