package e2e

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"sort"
	"strconv"
	"testing"

	"github.com/Sub2API-Devs/sup2api/sdk/pkgsig"
)

// Package is an in-memory .s2plugin (path -> content).
type Package map[string][]byte

// ReadPackage unzips a .s2plugin.
func ReadPackage(t testing.TB, data []byte) Package {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("read package: %v", err)
	}
	p := Package{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		p[f.Name] = b
	}
	return p
}

// Bytes zips the package (sorted paths; runtimes stay executable).
func (p Package) Bytes(t testing.TB) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(p))
	for n := range p {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		h := &zip.FileHeader{Name: n, Method: zip.Deflate}
		h.SetMode(0o644)
		if len(n) > 9 && n[:9] == "runtimes/" {
			h.SetMode(0o755)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(p[n])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Manifest decodes manifest.json into a generic map.
func (p Package) Manifest(t testing.TB) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(p[pkgsig.ManifestFile], &m); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	return m
}

// SetManifest re-encodes manifest.json.
func (p Package) SetManifest(t testing.TB, m map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p[pkgsig.ManifestFile] = raw
}

func sha256hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
