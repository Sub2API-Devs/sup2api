package e2e

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// The test plugins of the suite (testplugins/, design #25 §PA.5): plugins
// written for the tests of the answer pipeline and of plugin converters,
// each a package of this module with its own manifest.json and tests.
const (
	// TestPluginAnswerLines is an account plugin that answers for its
	// routes (answer "plugin"): account type "lines" of the openai
	// platform, whose upstream (<base_url>/lines) answers in lines of JSON.
	TestPluginAnswerLines = "answerlines"
	// TestPluginTalk is a plugin that is nothing but a converter: platform
	// "talk" with the endpoint POST /talk/v1/say (protocol talk.say) and
	// both sides of its conversion.
	TestPluginTalk = "talk"
)

// TestPluginPackage builds the test plugin name for platforms ("linux-amd64",
// the platforms of the nodes: NodePlatforms) and packs it as a plugin of
// key's publisher, signed with key. The publisher must be verified or
// official for answerlines, whose account form is a native component.
func (e *Env) TestPluginPackage(name string, key *SigningKey, platforms ...string) Package {
	e.T.Helper()
	_, self, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(self), "testplugins", name)
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		e.T.Fatalf("test plugin %s: %v", name, err)
	}
	pkg := Package{"manifest.json": raw}
	m := pkg.Manifest(e.T)
	m["publisher"] = key.Publisher
	version := fmt.Sprint(m["version"])
	for _, platform := range platforms {
		goos, goarch, _ := strings.Cut(platform, "-")
		pkg["runtimes/"+manifest.PlatformKey(goos, goarch)+"/plugin"] = buildTestPlugin(e.T, dir, goos, goarch, name, version)
	}
	// What the manifest names besides the binary: the native UI entry.
	ui := filepath.Join(dir, "ui")
	err = filepath.WalkDir(ui, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		pkg[filepath.ToSlash(rel)], err = os.ReadFile(path)
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		e.T.Fatalf("test plugin %s: %v", name, err)
	}
	pkg.SetManifest(e.T, m)
	pkg.Sign(e.T, key)
	return pkg
}

// buildTestPlugin compiles the package in dir as plugin key at version:
// the host checks what the binary reports (GetInfo) against the package.
func buildTestPlugin(t testing.TB, dir, goos, goarch, key, version string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "plugin")
	sdk := "github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	cmd := exec.Command("go", "build", "-trimpath", "-o", out,
		"-ldflags", fmt.Sprintf("-s -w -X %s.buildKey=%s -X %s.buildVersion=%s", sdk, key, sdk, version), ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build test plugin %s: %v\n%s", key, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
