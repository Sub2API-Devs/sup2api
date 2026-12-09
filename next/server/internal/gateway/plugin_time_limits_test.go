package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The two time limits on plugins (CONTRACTS §112.16): how long a plugin
// writing an answer may stay silent, and how long one call of a plugin's
// converter may take. Both are off unless the administrator sets them: 0,
// the default, is no limit; anything else lies between one second and one
// hour.
func TestPluginTimeLimitSettings(t *testing.T) {
	d := defaultGatewaySettings().normalized()
	require.Zero(t, d.PluginAnswerIdleTimeoutMs)
	require.Zero(t, d.ConverterCallTimeoutMs)
	require.Zero(t, d.pluginAnswerIdle())
	require.Zero(t, d.ConverterCallTimeout())

	for stored, want := range map[int]int{0: 0, -1: 0, 1: 1000, 1000: 1000, 30000: 30000, 3600000: 3600000, 3600001: 3600000} {
		got := GatewaySettings{PluginAnswerIdleTimeoutMs: stored, ConverterCallTimeoutMs: stored}.normalized()
		require.Equal(t, want, got.PluginAnswerIdleTimeoutMs, "stored %d", stored)
		require.Equal(t, want, got.ConverterCallTimeoutMs, "stored %d", stored)
		require.Equal(t, time.Duration(want)*time.Millisecond, got.pluginAnswerIdle())
		require.Equal(t, time.Duration(want)*time.Millisecond, got.ConverterCallTimeout())
	}

	i := func(v int) *int { return &v }
	for _, ok := range []int{0, 1000, 3600000} {
		require.Empty(t, (&gatewaySettingsInput{PluginAnswerIdleTimeoutMs: i(ok), ConverterCallTimeoutMs: i(ok)}).validate(context.Background()), "%d", ok)
	}
	for _, bad := range []int{-1, 999, 3600001} {
		fe := (&gatewaySettingsInput{PluginAnswerIdleTimeoutMs: i(bad), ConverterCallTimeoutMs: i(bad)}).validate(core.WithLocale(context.Background(), "zh"))
		require.Equal(t, []core.FieldError{
			{Field: "plugin_answer_idle_timeout_ms", Code: "out_of_range", Message: "取值为 0（不限）或 1000 到 3600000"},
			{Field: "converter_call_timeout_ms", Code: "out_of_range", Message: "取值为 0（不限）或 1000 到 3600000"},
		}, fe, "%d", bad)
	}
	v := defaultGatewaySettings()
	(&gatewaySettingsInput{PluginAnswerIdleTimeoutMs: i(5000)}).applyTo(&v)
	require.Equal(t, 5000, v.PluginAnswerIdleTimeoutMs)
	require.Zero(t, v.ConverterCallTimeoutMs, "absent keeps the value")
}

// The limits are read and written with the other gateway settings.
func TestPluginTimeLimitSettingsSaved(t *testing.T) {
	e := newDBEnv(t)
	code, res := e.api("GET", "/settings/gateway", nil)
	require.Equal(t, 200, code, res.Raw)
	require.True(t, res.Get("data.plugin_answer_idle_timeout_ms").Exists(), res.Raw)
	require.Zero(t, res.Get("data.plugin_answer_idle_timeout_ms").Int())
	require.Zero(t, res.Get("data.converter_call_timeout_ms").Int())

	code, res = e.api("PUT", "/settings/gateway", map[string]any{"plugin_answer_idle_timeout_ms": 500})
	require.Equal(t, 400, code, res.Raw)
	require.Equal(t, "plugin_answer_idle_timeout_ms", res.Get("error.details.fields.0.field").String())

	code, res = e.api("PUT", "/settings/gateway", map[string]any{"plugin_answer_idle_timeout_ms": 60000, "converter_call_timeout_ms": 5000})
	require.Equal(t, 200, code, res.Raw)
	require.EqualValues(t, 60000, res.Get("data.plugin_answer_idle_timeout_ms").Int())
	require.Equal(t, time.Minute, e.gw.settings.get(context.Background()).gateway.pluginAnswerIdle())
	require.Equal(t, 5*time.Second, e.gw.settings.get(context.Background()).gateway.ConverterCallTimeout())

	code, res = e.api("PUT", "/settings/gateway", map[string]any{"plugin_answer_idle_timeout_ms": 0})
	require.Equal(t, 200, code, res.Raw)
	require.Zero(t, res.Get("data.plugin_answer_idle_timeout_ms").Int(), "0 turns the limit off again")
	require.EqualValues(t, 5000, res.Get("data.converter_call_timeout_ms").Int())
}
