package main

import (
	"path/filepath"
	"testing"
)

func TestPluginDigestSkipsNestedGoModule(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "manifest.json"), demoManifest)
	writeFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")
	writeFile(t, filepath.Join(dir, "ui", "native", "src", "index.ts"), "export const v = 1\n")

	want, err := pluginDigest(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Adding a nested standalone Go module (with .go, ui/ and web/ files)
	// must not change the parent plugin's source digest.
	hub := filepath.Join(dir, "codex-hub")
	writeFile(t, filepath.Join(hub, "go.mod"), "module example.com/codex-hub\n\ngo 1.27\n")
	writeFile(t, filepath.Join(hub, "main.go"), "package main\nfunc main() {}\n")
	writeFile(t, filepath.Join(hub, "internal", "hub.go"), "package internal\nvar Version = 1\n")
	writeFile(t, filepath.Join(hub, "ui", "app.ts"), "export const hubUI = 1\n")
	writeFile(t, filepath.Join(hub, "web", "index.html"), "<!doctype html><title>hub</title>\n")

	deep := filepath.Join(dir, "companions", "worker")
	writeFile(t, filepath.Join(deep, "go.mod"), "module example.com/worker\n\ngo 1.27\n")
	writeFile(t, filepath.Join(deep, "worker.go"), "package worker\n")
	writeFile(t, filepath.Join(deep, "ui", "panel.ts"), "export const panel = true\n")

	got, err := pluginDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("digest after adding nested Go modules = %q, want %q", got, want)
	}

	// Editing .go, ui/ and web/ files inside the nested module must also keep
	// the plugin digest unchanged.
	writeFile(t, filepath.Join(hub, "main.go"), "package main\nfunc main() { println(\"edited\") }\n")
	writeFile(t, filepath.Join(hub, "ui", "app.ts"), "export const hubUI = 2\n")
	writeFile(t, filepath.Join(hub, "web", "index.html"), "<!doctype html><title>hub v2</title>\n")
	got, err = pluginDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("digest after editing nested Go module = %q, want %q", got, want)
	}

	// Regular plugin subdirectories without a go.mod file are still hashed.
	writeFile(t, filepath.Join(dir, "internal", "plugin.go"), "package internal\n")
	changed, err := pluginDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if changed == want {
		t.Fatal("adding a Go file in the plugin itself did not change pluginDigest")
	}
}

// A nested module the plugin's go.mod replaces a dependency with is compiled
// into the plugin, so its sources count; other nested modules still do not.
func TestPluginDigestHashesReplacedNestedGoModule(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "manifest.json"), demoManifest)
	writeFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/demo\n\ngo 1.27\n\n"+
		"require example.com/lib v0.0.0\n\nreplace example.com/lib => ./third_party/lib\n")
	for _, nested := range []string{"third_party/lib", "service"} {
		writeFile(t, filepath.Join(dir, nested, "go.mod"), "module example.com/nested\n\ngo 1.27\n")
		writeFile(t, filepath.Join(dir, nested, "a.go"), "package a\n")
	}
	digest := func() string {
		t.Helper()
		d, err := pluginDigest(dir)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	before := digest()
	writeFile(t, filepath.Join(dir, "service", "a.go"), "package a\n\nvar V = 1\n")
	if got := digest(); got != before {
		t.Fatalf("editing a standalone nested module changed the digest: %q, want %q", got, before)
	}
	writeFile(t, filepath.Join(dir, "third_party", "lib", "a.go"), "package a\n\nvar V = 1\n")
	if digest() == before {
		t.Fatal("editing a replaced nested module did not change the digest")
	}
}
