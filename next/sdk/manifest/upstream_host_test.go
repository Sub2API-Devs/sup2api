package manifest

import (
	"slices"
	"testing"
)

func TestUpstreamHostAllowed(t *testing.T) {
	m := &Manifest{
		ExternalServices: []string{"api.example.com", "Auth.Example.org:8443"},
		AccountTypes: []AccountType{
			{ID: "relay", UpstreamFields: []string{"base_url", "video_endpoint"}},
			{ID: "oauth", UpstreamFields: []string{}},
		},
	}
	settings := `{"base_url":"https://Relay.Test:9443/v1","video_endpoint":"video.test","other":"https://other.test"}`
	credentials := `{"base_url":"cred.test:8080"}`
	for _, tc := range []struct {
		host, accountType string
		want              bool
	}{
		{"api.example.com", "", true},
		{"API.example.com", "oauth", true},
		{"eu.api.example.com", "relay", true},
		{"notapi.example.com", "relay", false},
		{"auth.example.org", "", true},
		{"relay.test", "relay", true},
		{"video.test", "relay", true},
		{"cred.test", "relay", true},
		{"other.test", "relay", false},
		{"sub.relay.test", "relay", false},
		{"relay.test", "oauth", false},
		{"relay.test", "unknown", false},
		{"", "relay", false},
	} {
		if got := m.UpstreamHostAllowed(tc.host, tc.accountType, settings, credentials, "not json"); got != tc.want {
			t.Errorf("UpstreamHostAllowed(%q, %q) = %v, want %v", tc.host, tc.accountType, got, tc.want)
		}
	}
	var none *Manifest
	if none.UpstreamHostAllowed("api.example.com", "relay") {
		t.Error("no manifest allows a host")
	}
}

func TestUpstreamHostAllowedWithSettings(t *testing.T) {
	m := &Manifest{
		ExternalServices: []string{"api.example.com"},
		AccountTypes: []AccountType{
			{ID: "relay", UpstreamFields: []string{"base_url"}},
			{ID: "oauth", UpstreamFields: []string{}},
		},
		UI: &UI{
			Settings: &Form{
				Mode:           "native",
				Component:      "Settings",
				UpstreamFields: []string{"hub_base_url", "hub_addr", "ipv6_hub", "bare_ipv6_hub"},
			},
		},
	}
	pluginSettings := `{"hub_base_url":"https://Hub.Example.COM:18900/api","hub_addr":"10.20.30.40:18900","ipv6_hub":"http://[2001:db8::1]:18900","bare_ipv6_hub":"[::1]:18900","unlisted":"https://evil.test"}`
	accountSettings := `{"base_url":"https://acct.test:8443"}`

	wantHosts := []string{"hub.example.com", "10.20.30.40", "2001:db8::1", "::1"}
	gotHosts := m.SettingsAddressHosts(pluginSettings, "not json", `{"hub_base_url":"   "}`)
	if !slices.Equal(gotHosts, wantHosts) {
		t.Fatalf("SettingsAddressHosts = %v, want %v", gotHosts, wantHosts)
	}

	for _, tc := range []struct {
		host, settingsJSON, accountType string
		want                            bool
	}{
		{"hub.example.com", pluginSettings, "", true},
		{"HUB.example.com", pluginSettings, "oauth", true},
		{"10.20.30.40", pluginSettings, "", true},
		{"2001:db8::1", pluginSettings, "", true},
		{"::1", pluginSettings, "", true},
		{"sub.hub.example.com", pluginSettings, "oauth", false},
		{"evil.test", pluginSettings, "oauth", false},
		{"hub.example.com", `{}`, "oauth", false},
		{"hub.example.com", "", "oauth", false},
		{"api.example.com", "", "", true},
		{"acct.test", "", "relay", true},
		{"", pluginSettings, "relay", false},
	} {
		if got := m.UpstreamHostAllowedWithSettings(tc.host, tc.settingsJSON, tc.accountType, accountSettings); got != tc.want {
			t.Errorf("UpstreamHostAllowedWithSettings(%q, %q, %q) = %v, want %v", tc.host, tc.settingsJSON, tc.accountType, got, tc.want)
		}
	}

	var none *Manifest
	if none.SettingsAddressHosts(pluginSettings) != nil || none.UpstreamHostAllowedWithSettings("hub.example.com", pluginSettings, "") {
		t.Error("nil manifest should allow no settings hosts")
	}
	noUI := &Manifest{}
	if noUI.SettingsAddressHosts(pluginSettings) != nil {
		t.Error("manifest without ui.settings should return nil SettingsAddressHosts")
	}
}
