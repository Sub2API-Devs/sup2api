package codexprim

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTimezoneNames(t *testing.T) {
	for name, want := range map[string]string{
		"UTC": "Etc/UTC", "Etc/UTC": "Etc/UTC", "Asia/Shanghai": "Asia/Shanghai", "America/Argentina/Buenos_Aires": "America/Argentina/Buenos_Aires",
	} {
		loc, ok := LoadTimezone(name)
		if !ok || loc.String() != want || !ValidHubTimezone(name) || !ValidAccountTimezone(name) {
			t.Errorf("%s = %v, %v", name, loc, ok)
		}
	}
	for _, name := range []string{"", " ", "Local", "CST", "EST", "GMT", "UTC+8", "+08:00", "Mars/Olympus", "../UTC", "/etc/localtime", "asia/shanghai/"} {
		if loc, ok := LoadTimezone(name); ok || ValidHubTimezone(name) || ValidAccountTimezone(name) {
			t.Errorf("%q was accepted as %v", name, loc)
		}
	}
	if !ValidHubTimezone(TimezoneServer) || ValidHubTimezone(TimezoneProxy) || ValidHubTimezone(TimezoneGlobal) {
		t.Error("wrong keywords for the hub")
	}
	if ValidAccountTimezone(TimezoneServer) || !ValidAccountTimezone(TimezoneProxy) || !ValidAccountTimezone(TimezoneGlobal) {
		t.Error("wrong keywords for an account")
	}
}

func TestAccountTimezoneResolve(t *testing.T) {
	berlin, _ := LoadTimezone("Europe/Berlin") // the server
	const tokyo = "Asia/Tokyo"                 // the hub, when it names one
	for name, tc := range map[string]struct {
		acc         AccountTimezone
		server, hub string // wanted with the hub following the server, and naming tokyo
	}{
		"named":               {AccountTimezone{Setting: "America/New_York", HasProxy: true, ProxyZone: "Asia/Shanghai"}, "America/New_York", "America/New_York"},
		"named UTC":           {AccountTimezone{Setting: "UTC"}, "Etc/UTC", "Etc/UTC"},
		"before the upgrade":  {AccountTimezone{Setting: "Etc/UTC", HasProxy: true, ProxyZone: "Asia/Shanghai"}, "Etc/UTC", "Etc/UTC"},
		"global":              {AccountTimezone{Setting: TimezoneGlobal, HasProxy: true, ProxyZone: "Asia/Shanghai"}, "Europe/Berlin", tokyo},
		"proxy":               {AccountTimezone{Setting: TimezoneProxy, HasProxy: true, ProxyZone: "Asia/Shanghai"}, "Asia/Shanghai", "Asia/Shanghai"},
		"proxy in UTC":        {AccountTimezone{Setting: TimezoneProxy, HasProxy: true, ProxyZone: "UTC"}, "Etc/UTC", "Etc/UTC"},
		"proxy not found yet": {AccountTimezone{Setting: TimezoneProxy, HasProxy: true}, "Etc/UTC", "Etc/UTC"},
		"no proxy":            {AccountTimezone{Setting: TimezoneProxy}, "Etc/UTC", "Etc/UTC"},
		"proxy removed":       {AccountTimezone{Setting: TimezoneProxy, ProxyZone: "Asia/Shanghai"}, "Etc/UTC", "Etc/UTC"},
	} {
		if got := tc.acc.Resolve(TimezoneServer, berlin).String(); got != tc.server {
			t.Errorf("%s: %s, want %s", name, got, tc.server)
		}
		if got := tc.acc.Resolve(tokyo, berlin).String(); got != tc.hub {
			t.Errorf("%s with a hub zone: %s, want %s", name, got, tc.hub)
		}
	}
	// The name and the date come from one value.
	loc := AccountTimezone{Setting: "Asia/Shanghai"}.Resolve(TimezoneServer, berlin)
	if day := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC).In(loc).Format(time.DateOnly); day != "2027-01-01" {
		t.Errorf("date in %s = %s", loc, day)
	}
}

func TestServerTimezone(t *testing.T) {
	dir := t.TempDir()
	link := func(target string) string {
		path := filepath.Join(dir, filepath.Base(target)+"-link")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	paris := link("/usr/share/zoneinfo/Europe/Paris")
	for name, tc := range map[string]struct{ tz, localtime, want string }{
		"TZ":                 {"Asia/Shanghai", paris, "Asia/Shanghai"},
		"TZ=UTC":             {"UTC", paris, "Etc/UTC"},
		"unusable TZ":        {"CST-8", paris, "Europe/Paris"},
		"localtime":          {"", paris, "Europe/Paris"},
		"relative localtime": {"", link("../usr/share/zoneinfo/America/Chicago"), "America/Chicago"},
		"localtime in UTC":   {"", link("/usr/share/zoneinfo/UTC"), "Etc/UTC"},
		"strange link":       {"", link("/srv/clock"), "Etc/UTC"},
		"nothing":            {"", filepath.Join(dir, "missing"), "Etc/UTC"},
	} {
		if got := serverTimezone(tc.tz, tc.localtime).String(); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	t.Setenv("TZ", "Asia/Tokyo")
	if got := ServerTimezone().String(); got != "Asia/Tokyo" {
		t.Errorf("ServerTimezone = %s", got)
	}
}
