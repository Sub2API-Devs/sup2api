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
