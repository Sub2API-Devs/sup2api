package engine

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// CheckPreFlightQuotaGate enforces non-probe family-group collateral protection and quota gates.
func CheckPreFlightQuotaGate(
	acc AccountRecord,
	model, upstreamModel string,
	isProbe bool,
	settings HubSettings,
	idx *WeeklyQuotaIndex,
	now time.Time,
) *hubcore.HubError {
	if isProbe {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	q := ParseStoredQuotaJSON(acc.QuotaJSON)
	if err := checkBannedFamilyGroup(acc, q, settings, idx, now); err != nil {
		return err
	}
	if !settings.QuotaGateEnabled || q == nil {
		return nil
	}
	return checkAccountLocalQuota(q, model, cmp.Or(upstreamModel, model), settings.MinRemainingFraction, now)
}

// checkBannedFamilyGroup refuses an account whose family group has a banned member, until the shared weekly reset.
func checkBannedFamilyGroup(acc AccountRecord, q *QuotaDTO, settings HubSettings, idx *WeeklyQuotaIndex, now time.Time) *hubcore.HubError {
	resetUnix := resolveAccountWeeklyUnix(acc.WeeklyResetUnix, q)
	if !settings.BlockBannedFamilyGroup || resetUnix <= now.Unix() {
		return nil
	}
	group := idx.FamilyGroupFor(acc.ID, resetUnix)
	if group == nil || !group.HasBannedPeer {
		return nil
	}
	return &hubcore.HubError{
		HTTPStatus:    http.StatusTooManyRequests,
		RetryAfterSec: max(int(resetUnix-now.Unix()), 60),
		Type:          hubcore.TypeRateLimit,
		Code:          hubcore.CodeAccountQuotaExhausted,
		Message:       "Blocked to prevent collateral ban: shared Google One family group contains banned peer / 同 Google One 家庭组存在已封禁关联账号，前置阻断防连坐",
	}
}

func resolveAccountWeeklyUnix(stored int64, q *QuotaDTO) int64 {
	if stored > 86400 || q == nil {
		return stored
	}
	for _, w := range q.Windows {
		if w.Key == "7d" {
			return parseWeeklyResetUnix(w.ResetsAt)
		}
	}
	return 0
}

func isQuotaExhausted(usedPercent, minRem float64) bool {
	rem := math.Round((100.0-usedPercent)*10) / 1000.0
	return usedPercent >= 100.0 || rem <= minRem
}

const (
	familyGemini = "gemini"
	familyClaude = "claude"
)

// modelFamily names the quota pool of a model or bucket: Claude models have one of their own.
func modelFamily(name string) string {
	lower := strings.ToLower(name)
	for _, mark := range []string{"claude", "opus", "sonnet", "haiku"} {
		if strings.Contains(lower, mark) {
			return familyClaude
		}
	}
	return familyGemini
}

// checkAccountLocalQuota looks at the quota pool the requested model draws from. Its own bucket decides when there is
// one. Otherwise the 5h/7d windows do, which are those of the Gemini pool: they say nothing about Claude models.
func checkAccountLocalQuota(q *QuotaDTO, model, echoModel string, minRem float64, now time.Time) *hubcore.HubError {
	if waitSec, known := modelBucketState(q.Models, model, minRem, now); known {
		if waitSec == 0 {
			return nil
		}
		return hubcore.NewModelQuotaExhaustedError(echoModel, "Model quota bucket exhausted / 当前模型配额桶已耗尽", waitSec)
	}
	if modelFamily(model) == familyClaude {
		return nil
	}
	for _, w := range q.Windows {
		waitSec := secondsUntilReset(w.ResetsAt, now)
		if waitSec == 0 || !isQuotaExhausted(w.UsedPercent, minRem) {
			continue
		}
		msg := fmt.Sprintf("Account %s quota window is exhausted / 账号 %s 配额窗口已耗尽", w.Key, w.Key)
		if len(q.Models) > 0 { // other pools of the account may go on
			return hubcore.NewModelQuotaExhaustedError(echoModel, msg, waitSec)
		}
		return &hubcore.HubError{
			HTTPStatus:    http.StatusTooManyRequests,
			RetryAfterSec: waitSec,
			Type:          hubcore.TypeRateLimit,
			Code:          hubcore.CodeAccountQuotaExhausted,
			Message:       msg,
		}
	}
	return nil
}

// modelBucketState finds the buckets of model. known is false when none has a reset ahead; waitSec is how long an
// exhausted one lasts, 0 when quota is left.
func modelBucketState(buckets []ModelQuotaDTO, model string, minRem float64, now time.Time) (waitSec int, known bool) {
	baseFam := strings.ToLower(reModelSuffix.ReplaceAllString(strings.TrimSpace(model), ""))
	if i := slices.IndexFunc(buckets, func(m ModelQuotaDTO) bool { return strings.EqualFold(m.Model, model) }); i >= 0 {
		buckets = buckets[i : i+1]
	}
	for _, m := range buckets {
		if !matchesModelBucket(m.Model, model, baseFam) {
			continue
		}
		wait := secondsUntilReset(m.ResetsAt, now)
		if wait == 0 {
			continue
		}
		known = true
		if isQuotaExhausted(m.UsedPercent, minRem) {
			waitSec = max(waitSec, wait)
		}
	}
	return waitSec, known
}

// secondsUntilReset returns 0 for a reset that is past or unreadable, and at least 60 otherwise.
func secondsUntilReset(resetsAt string, now time.Time) int {
	rt, err := time.Parse(time.RFC3339, resetsAt)
	if err != nil || !rt.After(now) {
		return 0
	}
	return max(hubcore.RetryAfterSeconds(rt.Sub(now)), 60)
}

func matchesModelBucket(bucketModel, reqModel, baseFam string) bool {
	if strings.EqualFold(bucketModel, reqModel) {
		return true
	}
	lb := strings.ToLower(bucketModel)
	return baseFam != "" && (lb == baseFam || strings.HasPrefix(lb, baseFam+"-"))
}
