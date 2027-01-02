package pkgsig

import "testing"

func TestSharedDigest(t *testing.T) {
	amd := map[string][]byte{
		ManifestFile:                  []byte(`{"key":"demo"}`),
		"ui/native/entry.js":          []byte("export default {}"),
		"runtimes/linux-amd64/plugin": []byte("ELF amd64"),
		SignatureFile:                 []byte(`{"sig":"a"}`),
	}
	arm := map[string][]byte{
		ManifestFile:                  []byte(`{"key":"demo"}`),
		"ui/native/entry.js":          []byte("export default {}"),
		"runtimes/linux-arm64/plugin": []byte("ELF arm64"),
	}
	a, err := SharedDigest(amd)
	if err != nil {
		t.Fatal(err)
	}
	b, err := SharedDigest(arm)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("platform packages of one version: %s != %s", a, b)
	}
	arm["ui/native/entry.js"] = []byte("export default {x: 1}")
	if c, _ := SharedDigest(arm); c == a {
		t.Fatal("a changed UI file must change the shared digest")
	}
	arm["../escape"] = []byte("bad")
	if _, err := SharedDigest(arm); err == nil {
		t.Fatal("invalid path must fail")
	}
	delete(arm, "../escape")
	delete(arm, ManifestFile)
	if _, err := SharedDigest(arm); err == nil {
		t.Fatal("no manifest.json must fail")
	}
}
