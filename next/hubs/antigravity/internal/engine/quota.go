package engine

import (
	"cmp"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	reFiveHourWin = regexp.MustCompile(`(?i)five[\s_-]*hour|(?:^|[^a-z0-9])5[\s_-]*h(?:our)?(?:$|[^a-z0-9])`)
	reWeeklyWin   = regexp.MustCompile(`(?i)weekly|(?:^|[^a-z0-9])7[\s_-]*d(?:ay)?(?:$|[^a-z0-9])`)
	reModelSuffix = regexp.MustCompile(`(?i)-(?:low|medium|high|xhigh|thinking|sonar)$`)
)

// ParseStoredQuotaJSON decodes persisted accounts.quota_json; returns nil when empty or never fetched.
func ParseStoredQuotaJSON(raw string) *QuotaDTO {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	var q QuotaDTO
	if json.Unmarshal([]byte(trimmed), &q) != nil {
		return nil
	}
	if q.FetchedAt == "" && len(q.Windows) == 0 && len(q.Models) == 0 {
		return nil
	}
	if q.Windows == nil {
		q.Windows = []QuotaWindowDTO{}
	}
	if q.Models == nil {
		q.Models = []ModelQuotaDTO{}
	}
	return &q
}

// ParseUpstreamQuotaPayloads merges retrieveUserQuota (buckets[]) and retrieveUserQuotaSummary / ACP /usage (groups[])
// into a normalized QuotaDTO and extracts weekly_reset_unix (seconds precision, > 86400).
func ParseUpstreamQuotaPayloads(rawModelQuota, rawSummary []byte, prevQuota *QuotaDTO, now time.Time) (QuotaDTO, int64) {
	if now.IsZero() {
		now = time.Now()
	}
	modelMap := make(map[string]ModelQuotaDTO)
	var win5h, win7d *QuotaWindowDTO

	collectQuotaDoc(rawModelQuota, modelMap, &win5h, &win7d)
	collectQuotaDoc(rawSummary, modelMap, &win5h, &win7d)

	if win5h == nil || win7d == nil {
		d5, d7 := deriveWindowsFromModels(modelMap, now)
		if win5h == nil {
			win5h = d5
		}
		if win7d == nil {
			win7d = d7
		}
	}
	if win7d == nil && prevQuota != nil {
		win7d = preserveActivePrevWeekly(prevQuota, now)
	}

	windows := make([]QuotaWindowDTO, 0, 2)
	if win5h != nil {
		windows = append(windows, *win5h)
	}
	var weeklyResetUnix int64
	if win7d != nil {
		windows = append(windows, *win7d)
		weeklyResetUnix = parseWeeklyResetUnix(win7d.ResetsAt)
	}

	models := make([]ModelQuotaDTO, 0, len(modelMap))
	for _, m := range modelMap {
		models = append(models, m)
	}
	slices.SortFunc(models, func(a, b ModelQuotaDTO) int { return cmp.Compare(a.Model, b.Model) })

	return QuotaDTO{
		Windows:   windows,
		Models:    models,
		FetchedAt: now.UTC().Format(time.RFC3339),
	}, weeklyResetUnix
}

func collectQuotaDoc(raw []byte, modelMap map[string]ModelQuotaDTO, win5h, win7d **QuotaWindowDTO) {
	if len(raw) == 0 {
		return
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return
	}
	// Handle ACP `/usage --output-format json` wrapper (`command.data.groups`).
	if cmd, ok := doc["command"].(map[string]any); ok {
		if data, ok := cmd["data"].(map[string]any); ok {
			collectQuotaGroups(data["groups"], modelMap, win5h, win7d)
		}
	}
	collectQuotaBuckets(doc["buckets"], modelMap, win5h, win7d)
	collectQuotaBuckets(doc["quotaBuckets"], modelMap, win5h, win7d)
	collectQuotaGroups(doc["groups"], modelMap, win5h, win7d)
	collectQuotaGroups(doc["quotaGroups"], modelMap, win5h, win7d)
}

func collectQuotaBuckets(rawList any, modelMap map[string]ModelQuotaDTO, win5h, win7d **QuotaWindowDTO) {
	list, _ := rawList.([]any)
	for _, item := range list {
		bm, _ := item.(map[string]any)
		if bm == nil {
			continue
		}
		id := firstString(bm, "modelId", "bucketId", "label", "name", "window")
		frac, ok := readRemainingFraction(bm)
		if id == "" || !ok {
			continue
		}
		resetAt := firstString(bm, "resetTime", "reset_time", "resetAt")
		usedPct := fractionToUsedPercent(frac)
		if reFiveHourWin.MatchString(id) || strings.EqualFold(id, "5h") {
			mergeWindowMax(win5h, "5h", usedPct, resetAt)
			continue
		}
		if reWeeklyWin.MatchString(id) || strings.EqualFold(id, "7d") || strings.EqualFold(id, "weekly") {
			mergeWindowMax(win7d, "7d", usedPct, resetAt)
			continue
		}
		mergeModelMax(modelMap, id, usedPct, resetAt)
	}
}

func collectQuotaGroups(rawGroups any, modelMap map[string]ModelQuotaDTO, win5h, win7d **QuotaWindowDTO) {
	groups, _ := rawGroups.([]any)
	for _, gItem := range groups {
		gm, _ := gItem.(map[string]any)
		if gm == nil {
			continue
		}
		gScope := strings.ToLower(firstString(gm, "name", "displayName") + " " + firstString(gm, "description"))
		isClaude := strings.Contains(gScope, "claude") || strings.Contains(gScope, "opus") || strings.Contains(gScope, "sonnet")
		buckets, _ := gm["buckets"].([]any)
		collectGroupBuckets(buckets, isClaude, modelMap, win5h, win7d)
	}
}

func collectGroupBuckets(buckets []any, isClaude bool, modelMap map[string]ModelQuotaDTO, win5h, win7d **QuotaWindowDTO) {
	for _, bItem := range buckets {
		bm, _ := bItem.(map[string]any)
		frac, ok := readRemainingFraction(bm)
		if !ok {
			continue
		}
		resetAt := firstString(bm, "resetTime", "reset_time", "resetAt")
		usedPct := fractionToUsedPercent(frac)
		label := firstString(bm, "window", "bucketId", "id", "displayName", "name")
		if strings.EqualFold(label, "5h") || reFiveHourWin.MatchString(label) {
			if !isClaude || *win5h == nil {
				mergeWindowMax(win5h, "5h", usedPct, resetAt)
			}
		} else if strings.EqualFold(label, "7d") || strings.EqualFold(label, "weekly") || reWeeklyWin.MatchString(label) {
			if !isClaude || *win7d == nil {
				mergeWindowMax(win7d, "7d", usedPct, resetAt)
			}
		} else if label != "" {
			mergeModelMax(modelMap, label, usedPct, resetAt)
		}
	}
}

func deriveWindowsFromModels(modelMap map[string]ModelQuotaDTO, now time.Time) (w5, w7 *QuotaWindowDTO) {
	for name, m := range modelMap {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "claude") || strings.Contains(lower, "opus") || strings.Contains(lower, "sonnet") {
			continue
		}
		rt, err := time.Parse(time.RFC3339, m.ResetsAt)
		if err != nil {
			continue
		}
		delta := rt.Sub(now)
		if delta > 0 && delta <= 12*time.Hour {
			mergeWindowMax(&w5, "5h", m.UsedPercent, m.ResetsAt)
		} else if delta > 24*time.Hour && delta <= 14*24*time.Hour {
			mergeWindowMax(&w7, "7d", m.UsedPercent, m.ResetsAt)
		}
	}
	return w5, w7
}

func preserveActivePrevWeekly(prev *QuotaDTO, now time.Time) *QuotaWindowDTO {
	for _, w := range prev.Windows {
		if w.Key != "7d" {
			continue
		}
		if rt, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && rt.After(now) {
			cp := w
			return &cp
		}
	}
	return nil
}

func parseWeeklyResetUnix(resetsAt string) int64 {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(resetsAt))
	if err != nil {
		return 0
	}
	sec := t.Unix()
	if sec <= 86400 {
		return 0
	}
	return sec
}

func fractionToUsedPercent(remaining float64) float64 {
	rem := min(max(remaining, 0.0), 1.0)
	used := (1.0 - rem) * 100.0
	return math.Round(used*10) / 10
}

func mergeWindowMax(dst **QuotaWindowDTO, key string, usedPct float64, resetsAt string) {
	if *dst == nil || usedPct > (*dst).UsedPercent {
		*dst = &QuotaWindowDTO{Key: key, UsedPercent: usedPct, ResetsAt: resetsAt}
	}
}

func mergeModelMax(dst map[string]ModelQuotaDTO, model string, usedPct float64, resetsAt string) {
	prev, exists := dst[model]
	if !exists || usedPct > prev.UsedPercent {
		dst[model] = ModelQuotaDTO{Model: model, UsedPercent: usedPct, ResetsAt: resetsAt}
	}
}

func readRemainingFraction(m map[string]any) (float64, bool) {
	for _, k := range []string{"remainingFraction", "remaining_fraction"} {
		if v, ok := m[k].(float64); ok {
			return v, true
		}
	}
	return 0, false
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
