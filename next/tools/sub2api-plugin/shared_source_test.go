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
