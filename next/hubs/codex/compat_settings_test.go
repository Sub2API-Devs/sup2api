package codexhub_test

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
)

// settingsSince097 turns an answer of 0.9.7 into the present one: three fields were added, and the configured identity
// is the default one when none was saved.
func settingsSince097(eng *engine.Engine) *strings.Replacer {
	return strings.NewReplacer(
		`,"session_pool_size":`, `,"require_proxy":false,"server_timezone":"`+eng.ServerTimezone()+`","session_pool_size":`,
		`,"turn_pool_size":`, `,"timezone":"server","turn_pool_size":`,
		`"configured_originator":""`, `"configured_originator":"`+engine.DefaultOriginator+`"`,
		`"configured_user_agent":""`, `"configured_user_agent":"`+eng.DefaultAgent().UserAgent+`"`,
	)
}
