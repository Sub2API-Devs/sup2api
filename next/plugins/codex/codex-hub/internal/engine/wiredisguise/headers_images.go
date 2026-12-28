package wiredisguise

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
)

// ImageTurnIDHeader is X_CODEX_IMAGE_TURN_ID_HEADER in codex-rs/ext/image-generation/src/backend.rs.
const ImageTurnIDHeader = "x-codex-image-turn-id"

// DefaultImageExtensionChatModel is the default main conversation model reported in
// extension-request x-codex-turn-metadata when no active session model is known.
const DefaultImageExtensionChatModel = "gpt-6.3-astra"

// BuildImageTurnMetadataHeader builds the bounded header-form x-codex-turn-metadata
// ASCII JSON matching codex-rs/core/src/turn_metadata.rs:current_meta_value_for_extension_request.
func BuildImageTurnMetadataHeader(ids TurnIdentity, agent persona.Agent, chatModel string) string {
	ids = ids.withAgentDefaults(agent)
	effUA := cmp.Or(agent.UserAgent, persona.DefaultUserAgent)
	effOrig := ids.effectiveOriginator()
	p := persona.ResolvePersona(effUA, effOrig, persona.OfficialVersion)
	codexVer := cmp.Or(strings.TrimSpace(p.AppVersion), strings.TrimSpace(ids.AppVersion), persona.OfficialVersion)
	effModel := cmp.Or(strings.TrimSpace(chatModel), DefaultImageExtensionChatModel)
	effSandbox := ids.effectiveSandbox()
	finalSandbox := cmp.Or(ids.ExplicitSandbox, effSandbox)
	effSandboxMode := resolveConvergedTurnSandboxMode(finalSandbox, "", false)
	autoReview := codexprim.Supports0180WireFeatures(codexVer) && effSandboxMode == "workspace-write"

	profile := ModelProfileFor(effModel)
	m := map[string]any{
		"session_id":                     cmp.Or(ids.SessionID, ids.ThreadID),
		"thread_id":                      ids.ThreadID,
		"turn_id":                        ids.TurnID,
		"thread_source":                  "user",
		"sandbox":                        finalSandbox,
		"sandbox_mode":                   effSandboxMode,
		"auto_review_enabled":            autoReview,
		"node_repl_auto_review_required": profile.NodeReplAutoReviewRequired,
		"node_repl_disabled":             profile.NodeReplDisabled,
		"analytics_enabled":              !ids.TelemetryDisabled,
		"model":                          effModel,
		"codex_version":                  codexVer,
	}
	if profile.SupportsReasoning && profile.DefaultReasoningEffort != "" {
		m["reasoning_effort"] = profile.DefaultReasoningEffort
	}
	switch {
	case strings.EqualFold(effOrig, persona.TUIOriginator) || strings.EqualFold(effOrig, "codex_tui"):
		m["turn_trigger"] = "user"
	case effOrig == persona.LegacyOriginator || effOrig == "codex_exec":
		m["turn_trigger"] = "exec"
	}
	turnFloor := max(uuidV7TimestampMs(ids.TurnID), uuidV7TimestampMs(ids.ThreadID), uuidV7TimestampMs(ids.ContextWindowID))
	if ids.NowMs >= minPlausibleUUIDv7Ms && turnFloor > ids.NowMs {
		turnFloor = ids.NowMs
	}
	if ts := max(ids.NowMs, turnFloor); ts > 0 {
		m["turn_started_at_unix_ms"] = ts
	}
	return fitTurnMetadataASCII(m, false, effSandbox)
}

// BuildImagesHeaders constructs the outbound HTTP headers for official codex-rs 0.180.0
// POST /backend-api/codex/images/generations and /images/edits requests
// (codex-api/src/endpoint/images.rs & ext/image-generation/src/backend.rs).
func BuildImagesHeaders(
	auth HeaderAuthInput,
	agent persona.Agent,
	turnID, headerTurnMeta, cookieHeader, obsHeader string,
) map[string]string {
	h := buildBaseCodexHeaders(auth, agent, "*/*")
	setValidHeader(h, ImageTurnIDHeader, strings.TrimSpace(turnID))
	setValidHeader(h, "x-codex-turn-metadata", strings.TrimSpace(headerTurnMeta))
	setValidHeader(h, CookieHeader, strings.TrimSpace(cookieHeader))
	setValidHeader(h, ObsCtxHeader, strings.TrimSpace(obsHeader))
	return h
}
