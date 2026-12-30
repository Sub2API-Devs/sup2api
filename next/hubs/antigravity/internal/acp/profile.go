package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// AccountState is what agy knows about its account after a run: the credentials it left in the token file, and the
// profile it cached or reported over ACP. Empty fields are unknown.
type AccountState struct {
	RotatedRefresh  string // set only when agy rotated the refresh token away from the caller's
	AccessToken     string
	ExpiresAt       time.Time
	DiscoveredEmail string
	ProjectID       string
	PlanType        string // a tier ID such as "g1-pro-tier"
}

// placeholderProject is the name agy gives its local workspace project. It is no Google Cloud project, yet agy caches
// it as the default project ID of an account it knows no other for.
const placeholderProject = "default-cli-project"

var (
	reCloudProject = regexp.MustCompile(`^(?:[a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	reTierID       = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*-tier$`)
)

// tierNames maps the short names of the subscriptions to their tier IDs.
var tierNames = map[string]string{
	"free":       "free-tier",
	"standard":   "standard-tier",
	"pro":        "g1-pro-tier",
	"pro+":       "g1-pro-plus-tier",
	"pro plus":   "g1-pro-plus-tier",
	"ultra":      "g1-ultra-tier",
	"ultra lite": "g1-ultra-lite-tier",
}

func normalizeTier(raw string) string {
	name := strings.ToLower(strings.TrimSpace(raw))
	if reTierID.MatchString(name) {
		return name
	}
	name = strings.TrimSpace(strings.TrimPrefix(strings.NewReplacer("-", " ", "_", " ").Replace(name), "google ai "))
	return tierNames[name]
}

// tierInReply finds the subscription in the result of initialize or session/new. agy also uses
// _meta.antigravity.tier as a boolean that only says it can report one, so nothing but a string counts.
func tierInReply(raw json.RawMessage) string {
	var reply map[string]any
	if json.Unmarshal(raw, &reply) != nil {
		return ""
	}
	meta, _ := reply["_meta"].(map[string]any)
	agy, _ := meta["antigravity"].(map[string]any)
	for _, candidate := range []any{agy["tier"], agy["userTier"], agy["planType"], meta["tier"], reply["tier"]} {
		if text, _ := candidate.(string); normalizeTier(text) != "" {
			return normalizeTier(text)
		}
	}
	return ""
}

// readCloudProject returns the Google Cloud project agy works with for the account of homeDir.
func readCloudProject(homeDir string) string {
	gemDir := filepath.Join(homeDir, ".gemini")
	cacheDir := filepath.Join(gemDir, "antigravity-cli", "cache")
	if raw, err := os.ReadFile(filepath.Join(cacheDir, "default_project_id.txt")); err == nil {
		if id := cloudProjectID(string(raw)); id != "" {
			return id
		}
	}
	for _, file := range []string{
		filepath.Join(cacheDir, "onboarding.json"),
		filepath.Join(gemDir, "config", "projects", placeholderProject+".json"),
	} {
		if id := cloudProjectInJSON(file); id != "" {
			return id
		}
	}
	return ""
}

func cloudProjectInJSON(file string) string {
	raw, err := os.ReadFile(file)
	var doc map[string]any
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	for _, key := range []string{"projectId", "project_id", "cloudaicompanionProject"} {
		if text, _ := doc[key].(string); cloudProjectID(text) != "" {
			return cloudProjectID(text)
		}
	}
	return ""
}

func cloudProjectID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == placeholderProject || !reCloudProject.MatchString(id) {
		return ""
	}
	return id
}
