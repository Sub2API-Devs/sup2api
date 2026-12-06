package check

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// execManifest is minimal() with an exec helper under runtimes/.
func execManifest() *manifest.Manifest {
	m := minimal()
	m.HostPermissions = []manifest.HostPermission{{ID: "exec", Scope: map[string]any{"binaries": []any{"runtimes/{os}-{arch}/helper"}}}}
	return m
}

// A package carries the runtimes of the platforms the host checks; other
// platforms' runtimes, present or not, do not matter.
func TestValidatePlatforms(t *testing.T) {
	amd := map[string][]byte{"runtimes/linux-amd64/plugin": []byte("ELF"), "runtimes/linux-amd64/helper": []byte("ELF")}
	arm := map[string][]byte{"runtimes/linux-arm64/plugin": []byte("ELF"), "runtimes/linux-arm64/helper": []byte("ELF")}
	both := map[string][]byte{}
	for _, f := range []map[string][]byte{amd, arm} {
		for p, b := range f {
			both[p] = b
		}
	}
	host := func(goarch string) ValidateOptions {
		return ValidateOptions{HostVersion: "0.1.0", GOOS: "linux", GOARCH: goarch}
	}
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		opt   ValidateOptions
		want  map[string]string // field -> code; nil: valid
	}{
		{"single platform on its host", amd, host("amd64"), nil},
		{"single arm64 package on an arm64 host", arm, host("arm64"), nil},
		{"older two-platform package", both, host("arm64"), nil},
		{"package of the other platform", arm, host("amd64"), map[string]string{
			"entry.grpc.binaries": "binary_missing", "hostPermissions[0].scope.binaries[0]": "binary_missing"}},
		{"explicit platforms", amd, ValidateOptions{HostVersion: "0.1.0", Platforms: []string{"linux-amd64", "linux-arm64"}}, map[string]string{
			"entry.grpc.binaries": "binary_missing", "hostPermissions[0].scope.binaries[0]": "binary_missing"}},
		{"missing helper", map[string][]byte{"runtimes/linux-amd64/plugin": []byte("ELF")}, host("amd64"), map[string]string{
			"hostPermissions[0].scope.binaries[0]": "binary_missing"}},
		{"empty helper", map[string][]byte{"runtimes/linux-amd64/plugin": []byte("ELF"), "runtimes/linux-amd64/helper": {}}, host("amd64"), map[string]string{
			"hostPermissions[0].scope.binaries[0]": "binary_missing"}},
		{"tooling checks no binaries", nil, ValidateOptions{Tooling: true}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := codes(Validate(execManifest(), tc.files, tc.opt))
			if len(got) != len(tc.want) {
				t.Fatalf("codes = %v, want %v", got, tc.want)
			}
			for f, c := range tc.want {
				if got[f] != c {
					t.Fatalf("codes = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestPlatformKeys(t *testing.T) {
	if k := manifest.PlatformKey("linux", "arm64"); k != "linux-arm64" || !manifest.KnownPlatform(k) {
		t.Fatalf("PlatformKey = %q", k)
	}
	if manifest.KnownPlatform("darwin-arm64") {
		t.Fatal("darwin-arm64 is not a store platform")
	}
	for _, bad := range []string{"linux", "-amd64", "linux-", "linux-amd64-x"} {
		if _, _, ok := manifest.SplitPlatform(bad); ok {
			t.Errorf("SplitPlatform(%q) ok", bad)
		}
	}
}
