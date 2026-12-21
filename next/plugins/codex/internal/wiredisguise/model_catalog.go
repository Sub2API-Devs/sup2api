package wiredisguise

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

// ModelProfile captures per-model wire capabilities and defaults from official
// codex-rs/models-manager/models.json (rust-v0.179.0).
type ModelProfile struct {
	UseResponsesLite               bool
	DefaultReasoningEffort         string
	DefaultVerbosity               string
	SupportsVerbosity              bool
	SupportsReasoningSummaries     bool
	SupportsReasoningEffortUpdates bool
	SupportsPriorityTier           bool
	SupportsUltra                  bool
	NodeReplAutoReviewRequired     bool
	UltraEffort                    string
	DisallowMax                    bool
	SupportsPersistent             bool
	SupportsImageDetailOriginal    bool
}

// SupportedReasoningLevels returns the ordered list of reasoning effort levels
// supported by p in models.json.
func (p ModelProfile) SupportedReasoningLevels() []string {
	if p.DefaultReasoningEffort == "" {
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
		UseResponsesLite: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: true,
		SupportsPriorityTier: true, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "xhigh", SupportsPersistent: true, SupportsImageDetailOriginal: true,
	}
	profGPT61And62 = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: true,
		SupportsPriorityTier: true, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "xhigh", SupportsImageDetailOriginal: true,
	}
	profGPT6Base = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT6Luna = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT6GenericPrefix = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: true, NodeReplAutoReviewRequired: true,
		UltraEffort: "xhigh", SupportsImageDetailOriginal: true,
	}
	profGPT56Sol = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT56Base = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT56LunaAndReview = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profDaybreakBlue = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "low", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: false, SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profDaybreakRed = ModelProfile{
		UseResponsesLite: true, DefaultReasoningEffort: "medium", DefaultVerbosity: "high",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: false, SupportsUltra: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "max", SupportsImageDetailOriginal: true,
	}
	profGPT55 = ModelProfile{
		UseResponsesLite: false, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, SupportsUltra: false, NodeReplAutoReviewRequired: false,
		UltraEffort: "xhigh", DisallowMax: true, SupportsImageDetailOriginal: true,
	}
	profLegacyReasoning = ModelProfile{
		UseResponsesLite: false, DefaultReasoningEffort: "medium", DefaultVerbosity: "low",
		SupportsVerbosity: true, SupportsReasoningSummaries: true, SupportsReasoningEffortUpdates: false,
		SupportsPriorityTier: true, NodeReplAutoReviewRequired: false,
		UltraEffort: "xhigh", DisallowMax: true,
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
	"codex-auto-review":        profGPT56LunaAndReview,
	"gpt-daybreak-blue-latest": profDaybreakBlue,
	"gpt-daybreak-red-latest":  profDaybreakRed,
	"gpt-5.5":                  profGPT55,
}

type prefixModelRule struct {
	prefix  string
	profile ModelProfile
}

var prefixModelCatalog = []prefixModelRule{
	{"gpt-6.3", profGPT63},
	{"gpt-6.2", profGPT61And62},
	{"gpt-6.1", profGPT61And62},
	{"gpt-6", profGPT6GenericPrefix},
	{"gpt-daybreak-red", profDaybreakRed},
	{"gpt-daybreak", profDaybreakBlue},
	{"gpt-5.6", profGPT56Base},
	{"gpt-5.5", profGPT55},
	{"gpt-5", profLegacyReasoning},
	{"o1", profLegacyReasoning},
	{"o3", profLegacyReasoning},
	{"o4", profLegacyReasoning},
}

// ModelProfileFor resolves the wire capability profile for model.
func ModelProfileFor(model string) ModelProfile {
	m := codexprim.CanonicalModelSlug(model)
	if m == "" {
		return ModelProfile{}
	}
	if prof, ok := exactModelCatalog[m]; ok {
		return prof
	}
	for _, rule := range prefixModelCatalog {
		if strings.HasPrefix(m, rule.prefix) {
			return rule.profile
		}
	}
	if strings.Contains(m, "codex") {
		return profLegacyReasoning
	}
	return ModelProfile{}
}
