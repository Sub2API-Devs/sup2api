package persona

import "github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"

// managedConfigPlans is the exact 13-plan set from
// codex-rs/cloud-config/src/chatgpt.rs:28-35 (plan_requires_managed_config:
// is_business_like || is_education_like || enterprise | sci | sci_plus).
// NormalizePlanType additionally folds "hc" -> "enterprise" and "education" -> "edu".
// Plans "free", "go", "plus", "pro", "prolite", "promax", "team",
// "self_serve_business_prolite", and "self_serve_business_usage_based" are excluded.
var managedConfigPlans = map[string]bool{
	"business":                   true,
	"ent26":                      true,
	"hc_consumption":             true,
	"law":                        true,
	"finserv":                    true,
	"enterprise_cbp_automation":  true,
	"enterprise_cbp_usage_based": true,
	"enterprise":                 true,
	"edu":                        true,
	"edu_plus":                   true,
	"edu_pro":                    true,
	"sci":                        true,
	"sci_plus":                   true,
}

// IsManagedConfigPlan reports whether planType triggers /backend-api/wham/config/bundle.
func IsManagedConfigPlan(planType string) bool {
	return managedConfigPlans[codexprim.NormalizePlanType(planType)]
}
