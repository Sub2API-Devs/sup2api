package codexprim

import "testing"

func TestTimezoneSettings(t *testing.T) {
	for v, want := range map[string]struct{ hub, account bool }{
		"server":           {true, false},
		"proxy":            {false, true},
		"global":           {false, true},
		"UTC":              {true, true},
		"Etc/UTC":          {true, true},
		"Asia/Shanghai":    {true, true},
		"":                 {},
		"Local":            {},
		"EST":              {},
		"Mars/Base":        {},
		"../etc/localtime": {},
	} {
		if hub, account := ValidHubTimezone(v), ValidAccountTimezone(v); hub != want.hub || account != want.account {
			t.Errorf("%q: hub %v, account %v, want %+v", v, hub, account, want)
		}
	}
}
