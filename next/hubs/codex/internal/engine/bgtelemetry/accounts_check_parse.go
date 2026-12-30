package bgtelemetry

import (
	"cmp"
	"strings"

	"github.com/tidwall/gjson"
)

func normalizeAccountRoutingOverride(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "no_constraint":
		return ""
	case "us":
		return "us"
	case "us_cr":
		return "us_cr"
	default:
		return ""
	}
}

// ParseAccountsCheckPlanType extracts plan_type from GET /backend-api/wham/accounts/check.
func ParseAccountsCheckPlanType(body []byte, chatgptAccountID string) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	root := gjson.ParseBytes(body)
	targetID := strings.TrimSpace(chatgptAccountID)
	defaultID := strings.TrimSpace(root.Get("default_account_id").Str)
	accounts := root.Get("accounts")
	if accounts.IsArray() {
		return parseAccountsArrayPlanType(accounts, targetID, defaultID)
	}
	if accounts.IsObject() {
		return parseAccountsObjectPlanType(root, accounts, targetID, defaultID)
	}
	return strings.ToLower(strings.TrimSpace(root.Get("plan_type").Str))
}

func parseAccountsArrayPlanType(accounts gjson.Result, targetID, defaultID string) string {
	var defPlan, firstPlan string
	for _, entry := range accounts.Array() {
		id := cmp.Or(strings.TrimSpace(entry.Get("id").Str), strings.TrimSpace(entry.Get("account_id").Str))
		pt := strings.ToLower(strings.TrimSpace(entry.Get("plan_type").Str))
		if pt == "" {
			continue
		}
		if targetID != "" && strings.EqualFold(id, targetID) {
			return pt
		}
		if defaultID != "" && strings.EqualFold(id, defaultID) && defPlan == "" {
			defPlan = pt
		}
		if firstPlan == "" {
			firstPlan = pt
		}
	}
	return cmp.Or(defPlan, firstPlan)
}

func parseAccountsObjectPlanType(root, accounts gjson.Result, targetID, defaultID string) string {
	for _, key := range []string{targetID, defaultID, "default"} {
		if key == "" {
			continue
		}
		if pt := extractMapAccountPlan(lookupObjectKeyCI(accounts, key)); pt != "" {
			return pt
		}
	}
	for _, ord := range root.Get("account_ordering").Array() {
		if pt := extractMapAccountPlan(lookupObjectKeyCI(accounts, ord.Str)); pt != "" {
			return pt
		}
	}
	var fallback string
	accounts.ForEach(func(_, v gjson.Result) bool {
		if pt := extractMapAccountPlan(v); pt != "" {
			fallback = pt
			return false
		}
		return true
	})
	return fallback
}

func extractMapAccountPlan(entry gjson.Result) string {
	if !entry.Exists() {
		return ""
	}
	if pt := strings.TrimSpace(entry.Get("account.plan_type").Str); pt != "" {
		return strings.ToLower(pt)
	}
	return strings.ToLower(strings.TrimSpace(entry.Get("plan_type").Str))
}

// ParseAccountsCheckRoutingOverride extracts the active workspace routing constraint
// ("us" or "us_cr") from GET /backend-api/wham/accounts/check, ignoring "NO_CONSTRAINT" or empty
// per codex-rs/backend-client/src/types.rs & codex-rs/model-provider/src/workspace_routing.rs.
func ParseAccountsCheckRoutingOverride(body []byte, chatgptAccountID string) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	root := gjson.ParseBytes(body)
	targetID := strings.TrimSpace(chatgptAccountID)
	defaultID := strings.TrimSpace(root.Get("default_account_id").Str)
	accounts := root.Get("accounts")

	if accounts.IsArray() {
		if val, matched := extractArrayRoutingOverride(accounts, targetID, defaultID); matched {
			return val
		}
	} else if accounts.IsObject() {
		if val, matched := extractObjectRoutingOverride(root, accounts, targetID, defaultID); matched {
			return val
		}
	}
	if top := strings.TrimSpace(root.Get("routing.account_routing_override").Str); top != "" {
		return normalizeAccountRoutingOverride(top)
	}
	return normalizeAccountRoutingOverride(root.Get("account_routing_override").Str)
}

func extractArrayRoutingOverride(accounts gjson.Result, targetID, defaultID string) (string, bool) {
	var defVal, firstVal string
	var hasDef, hasFirst bool
	for _, entry := range accounts.Array() {
		id := cmp.Or(strings.TrimSpace(entry.Get("id").Str), strings.TrimSpace(entry.Get("account_id").Str))
		val, present := extractEntryRoutingOverride(entry)
		if targetID != "" && strings.EqualFold(id, targetID) {
			if present {
				return val, true
			}
			return "", false
		}
		if !present {
			continue
		}
		if defaultID != "" && strings.EqualFold(id, defaultID) && !hasDef {
			defVal, hasDef = val, true
		}
		if !hasFirst {
			firstVal, hasFirst = val, true
		}
	}
	if targetID != "" {
		return "", false
	}
	if hasDef {
		return defVal, true
	}
	return firstVal, hasFirst
}

func extractObjectRoutingOverride(root, accounts gjson.Result, targetID, defaultID string) (string, bool) {
	if targetID != "" {
		entry := lookupObjectKeyCI(accounts, targetID)
		if entry.Exists() {
			val, present := extractEntryRoutingOverride(entry)
			return val, present
		}
		return "", false
	}
	for _, key := range []string{defaultID, "default"} {
		if key != "" {
			if val, present := extractEntryRoutingOverride(lookupObjectKeyCI(accounts, key)); present {
				return val, true
			}
		}
	}
	for _, ord := range root.Get("account_ordering").Array() {
		if val, present := extractEntryRoutingOverride(lookupObjectKeyCI(accounts, ord.Str)); present {
			return val, true
		}
	}
	var fallback string
	var found bool
	accounts.ForEach(func(_, v gjson.Result) bool {
		if val, present := extractEntryRoutingOverride(v); present {
			fallback, found = val, true
			return false
		}
		return true
	})
	return fallback, found
}

func extractEntryRoutingOverride(entry gjson.Result) (string, bool) {
	if !entry.Exists() {
		return "", false
	}
	for _, path := range []string{"account.account_routing_override", "account_routing_override", "routing.account_routing_override"} {
		if r := entry.Get(path); r.Type == gjson.String && strings.TrimSpace(r.Str) != "" {
			return normalizeAccountRoutingOverride(r.Str), true
		}
	}
	return "", false
}

func lookupObjectKeyCI(obj gjson.Result, target string) gjson.Result {
	if target == "" || !obj.IsObject() {
		return gjson.Result{}
	}
	if exact := obj.Get(gjson.Escape(target)); exact.Exists() {
		return exact
	}
	var matched gjson.Result
	obj.ForEach(func(k, v gjson.Result) bool {
		if strings.EqualFold(strings.TrimSpace(k.Str), target) {
			matched = v
			return false
		}
		return true
	})
	return matched
}
