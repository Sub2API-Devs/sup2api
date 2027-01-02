package account

import (
	"slices"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	timezoneField      = "timezone"
	telemetryModeField = "telemetry_mode"
)

// hubOnlyFields are account settings the form submits with the credentials and only codex-hub stores. Each is sent on
// its own, and only when it was submitted: codex-hub keeps the others, or gives a new account its defaults.
var hubOnlyFields = []struct {
	name  string
	valid func(string) bool
	want  string // what a value must be, in both languages
}{
	{
		timezoneField, codexprim.ValidAccountTimezone,
		"timezone must be proxy, global or an IANA time zone name such as Asia/Shanghai / timezone 必须是 proxy、global 或 IANA 时区名，例如 Asia/Shanghai",
	},
	{
		telemetryModeField, func(v string) bool { return slices.Contains([]string{AutoModeInherit, AutoModeOn, AutoModeOff}, v) },
		"telemetry_mode must be inherit, on or off / telemetry_mode 必须是 inherit、on 或 off",
	},
}

// takeHubOnlyFields moves the hubOnlyFields of m, whose strings are trimmed, out of it.
func (m credMap) takeHubOnlyFields() (map[string]string, *pluginv1.ValidateCredentialsResponse) {
	taken := make(map[string]string, len(hubOnlyFields))
	for _, f := range hubOnlyFields {
		raw, submitted := m[f.name]
		if !submitted {
			continue
		}
		v, _ := raw.(string)
		if !f.valid(v) {
			return nil, invalidCredField(f.name, "enum", f.want)
		}
		taken[f.name] = v
		delete(m, f.name)
	}
	return taken, nil
}

// HubAccountSettings is what codex-hub reports of an account's hubOnlyFields. A codex-hub older than one of them, which
// ignores it in an update, leaves it "".
type HubAccountSettings struct {
	Timezone          string `json:"timezone,omitempty"`
	EffectiveTimezone string `json:"effective_timezone,omitempty"`
	ProxyTimezone     string `json:"proxy_timezone,omitempty"` // "" while unknown
	HasProxy          bool   `json:"has_proxy,omitempty"`
	TelemetryMode     string `json:"telemetry_mode,omitempty"`
}

func parseHubAccountSettings(accObj gjson.Result) HubAccountSettings {
	return HubAccountSettings{
		Timezone:          accObj.Get(timezoneField).Str,
		EffectiveTimezone: accObj.Get("effective_timezone").Str,
		ProxyTimezone:     accObj.Get("proxy_timezone").Str,
		HasProxy:          accObj.Get("has_proxy").Bool(),
		TelemetryMode:     accObj.Get(telemetryModeField).Str,
	}
}
