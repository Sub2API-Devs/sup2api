package codex

import "testing"

// Cases follow os_info 3.14.0's own tests (version.rs, linux/*.rs), the
// crate behind the official User-Agent's OS segment.
func TestOSInfoVersionMatchesOSInfoCrate(t *testing.T) {
	for in, want := range map[string]string{
		"":          "Unknown",
		"version":   "version",
		"1":         "1.0.0",
		"1.":        "1.0.0",
		"1.2":       "1.2.0",
		"1.2.3.":    "1.2.3",
		" 1.2.3.  ": "1.2.3",
		"1.2.3.4":   "1.2.3.4",
		"13":        "13.0.0",
		"24.04":     "24.4.0",
		"+7":        "7.0.0",
		"1..2":      "1..2",
		"A.B.C":     "A.B.C",
		"-1":        "-1",
	} {
		if got := osInfoVersion(in); got != want {
			t.Errorf("osInfoVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOSInfoFromReleaseFiles(t *testing.T) {
	files := func(m map[string]string) func(string) (string, bool) {
		return func(p string) (string, bool) { c, ok := m[p]; return c, ok }
	}
	cases := []struct {
		name  string
		files map[string]string
		rpi   bool
		want  string
		ok    bool
	}{
		{"debian 13", map[string]string{"/etc/os-release": "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nID=debian\n"}, false, "Debian 13.0.0", true},
		{"raspbian", map[string]string{"/etc/os-release": "ID=debian\nVERSION_ID=\"12\"\n"}, true, "Raspberry Pi OS 12.0.0", true},
		{"ubuntu", map[string]string{"/etc/os-release": "ID=ubuntu\nVERSION_ID=\"24.04\"\n"}, false, "Ubuntu 24.4.0", true},
		{"arch no version", map[string]string{"/etc/os-release": "NAME=\"Arch Linux\"\nID=arch\nBUILD_ID=rolling\n"}, false, "Arch Linux Unknown", true},
		{"unknown id falls through", map[string]string{"/etc/os-release": "ID=wolfi\n", "/etc/alpine-release": "A.B.C\n"}, false, "Alpine Linux A.B.C", true},
		{"centos release file", map[string]string{"/etc/centos-release": "CentOS Linux release 7.9.2009 (Core)\n"}, false, "CentOS 7.9.2009", true},
		{"nothing", map[string]string{"/etc/os-release": "ID=wolfi\n"}, false, "", false},
	}
	for _, c := range cases {
		got, ok := osInfoFromReleaseFiles(files(c.files), c.rpi)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %q,%v want %q,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestOSInfoFromLSBRelease(t *testing.T) {
	cases := []struct {
		out  string
		want string
		ok   bool
	}{
		{"No LSB modules are available.\nDistributor ID:\tDebian\nDescription:\tDebian GNU/Linux 13 (trixie)\nRelease:\t13\nCodename:\ttrixie\n", "Debian 13.0.0", true},
		{"Distributor ID:\tUbuntu\nDescription:\tUbuntu 24.04.1 LTS\nRelease:\t24.04\nCodename:\tnoble\n", "Ubuntu 24.4.0", true},
		{"Distributor ID:\tArch\nRelease:\trolling\n", "Arch Linux Rolling Release", true},
		{"Distributor ID:\tPop\nRelease:\t22.04\n", "Pop!_OS 22.4.0", true},
		{"Distributor ID:\tDebian\n", "Debian Unknown", true},
		{"Distributor ID:\tWolfi\nRelease:\t1\n", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := osInfoFromLSBRelease(c.out, false)
		if got != c.want || ok != c.ok {
			t.Errorf("%q: got %q,%v want %q,%v", c.out, got, ok, c.want, c.ok)
		}
	}
	if got := macOSLabel("15.3"); got != "Mac OS 15.3.0" {
		t.Errorf("macOSLabel = %q", got)
	}
}
