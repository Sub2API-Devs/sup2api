package wiredisguise

import (
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

// ModelProfile captures per-model wire capabilities and defaults from official
// codex-rs/models-manager/models.json (rust-v0.180.0).
type ModelProfile struct {
	UseResponsesLite               bool
	SupportsReasoning              bool
	DefaultReasoningEffort         string
	DefaultVerbosity               string
	SupportsVerbosity              bool
	SupportsReasoningSummaries     bool
	SupportsReasoningEffortUpdates bool
	ServiceTiers                   []string // bundled service_tiers plus serverCatalogTiers; flex is implied
	SupportsUltra                  bool
	NodeReplAutoReviewRequired     bool
	NodeReplDisabled               bool
	UltraEffort                    string
	DisallowMax                    bool
	SupportsPersistent             bool
	SupportsEffortNone             bool
	SupportsImageDetailOriginal    bool
}

// SupportedReasoningLevels returns the ordered list of reasoning effort levels
// supported by p in models.json.
func (p ModelProfile) SupportedReasoningLevels() []string {
	if !p.SupportsReasoning || p.DefaultReasoningEffort == "" {
		return nil
	}
	levels := []string{"low", "medium", "high", "xhigh"}
	if !p.DisallowMax {
		levels = append(levels, "max")
	}
	if p.SupportsUltra {
		levels = append(levels, "ultra")
	}
	if p.SupportsPersistent {
		levels = append(levels, "persistent")
	}
	return levels
}

var (
	profGPT63 = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: true,
		ServiceTiers: priorityTiers, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "xhigh", SupportsPersistent: true, SupportsEffortNone: true, SupportsImageDetailOriginal: true,
	}
	profGPT61And62 = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: true,
		ServiceTiers: priorityTiers, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "xhigh", SupportsImageDetailOriginal: true,
	}
	profGPT6Base = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT6Luna = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT6GenericPrefix = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "xhigh", SupportsImageDetailOriginal: true,
	}
	profGPT56Sol = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT56Base = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT56LunaAndReview = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profCodexAutoReview = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsEffortNone: true, SupportsImageDetailOriginal: true,
	}
	profDaybreakBlue = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profDaybreakRed = ModelProfile{
		UseResponsesLite: true, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "high",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT55 = ModelProfile{
		UseResponsesLite: false, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		ServiceTiers: priorityTiers, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "xhigh", DisallowMax: true, SupportsImageDetailOriginal: true,
	}
	// Models the official catalog no longer lists: no paid tier.
	profLegacyReasoning = ModelProfile{
		UseResponsesLite: false, SupportsReasoning: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		NodeReplAutoReviewRequired: false,
		UltraEffort:                "xhigh", DisallowMax: true,
	}
)

// exactModelCatalog maps all 15 official models-manager/models.json slugs (plus
// known variant slugs) to their exact wire capability profiles.
var exactModelCatalog = map[string]ModelProfile{
	"gpt-6.3-astra":            profGPT63,
	"gpt-6.2-sol":              profGPT61And62,
	"gpt-6.2-astra":            profGPT61And62,
	"gpt-6.1-sol":              profGPT61And62,
	"gpt-6.1-terra":            profGPT61And62,
	"gpt-6-astra":              profGPT61And62,
	"gpt-6":                    profGPT6Base,
	"gpt-6-sol":                profGPT6Base,
	"gpt-6-luna":               profGPT6Luna,
	"gpt-5.6-sol":              profGPT56Sol,
	"gpt-5.6":                  profGPT56Base,
	"gpt-5.6-terra":            profGPT56Base,
	"gpt-5.6-luna":             profGPT56LunaAndReview,
	"codex-auto-review":        profCodexAutoReview,
	"gpt-daybreak-blue-latest": profDaybreakBlue,
	"gpt-daybreak-red-latest":  profDaybreakRed,
	"gpt-5.5":                  profGPT55,
	"gpt-5":                    profLegacyReasoning,
}

type prefixModelRule struct {
	prefix  string
	profile ModelProfile
}

var prefixModelCatalog = []prefixModelRule{
	{"gpt-6.3", profGPT63},
	{"gpt-6.2", profGPT61And62},
	{"gpt-6.1", profGPT61And62},
	{"gpt-6-", profGPT6GenericPrefix},
	{"gpt-daybreak-red", profDaybreakRed},
	{"gpt-daybreak", profDaybreakBlue},
	{"gpt-5.6", profGPT56Base},
	{"gpt-5.5", profGPT55},
	{"gpt-5-", profLegacyReasoning},
	{"gpt-5.1", profLegacyReasoning},
	{"gpt-5.2", profLegacyReasoning},
	{"gpt-5.3", profLegacyReasoning},
	{"gpt-5.4", profLegacyReasoning},
	{"o1", profLegacyReasoning},
	{"o3", profLegacyReasoning},
	{"o4", profLegacyReasoning},
	{"gpt-4", ModelProfile{}},
	{"gpt-3.5", ModelProfile{}},
}

// ModelProfileFor resolves the wire capability profile for model.
// Unknown/future model slugs clone profGPT63 (#68654).
func ModelProfileFor(model string) ModelProfile {
	m := codexprim.CanonicalModelSlug(model)
	if m == "" {
		return ModelProfile{}
	}
	if prof, ok := exactModelCatalog[m]; ok {
		if extra := serverCatalogTiers[m]; len(extra) > 0 {
			prof.ServiceTiers = slices.Concat(prof.ServiceTiers, extra)
		}
		return prof
	}
	for _, rule := range prefixModelCatalog {
		if strings.HasPrefix(m, rule.prefix) {
			return rule.profile
		}
	}
	return profGPT63
}
