package engine

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type familyPeerEntry struct {
	id         int64
	email      string
	banned     bool
	weeklyUsed float64
}

// WeeklyQuotaIndex provides O(1) Google One family-group peer detection by exact weekly_reset_unix second.
type WeeklyQuotaIndex struct {
	bySecond map[int64][]familyPeerEntry
}

// BuildWeeklyQuotaIndex constructs an O(1) weekly reset second index across all accounts.
func BuildWeeklyQuotaIndex(peers []AccountPeer) *WeeklyQuotaIndex {
	idx := &WeeklyQuotaIndex{bySecond: make(map[int64][]familyPeerEntry)}
	for _, p := range peers {
		sec, wkUsed := extractPeerWeeklyState(p)
		if sec <= 86400 {
			continue
		}
		idx.bySecond[sec] = append(idx.bySecond[sec], familyPeerEntry{
			id:         p.ID,
			email:      p.Email,
			banned:     strings.TrimSpace(p.BanCode) != "",
			weeklyUsed: wkUsed,
		})
	}
	return idx
}

func extractPeerWeeklyState(p AccountPeer) (int64, float64) {
	sec := p.WeeklyResetUnix
	q := ParseStoredQuotaJSON(p.QuotaJSON)
	if q == nil {
		return sec, 0
	}
	var wkUsed float64
	for _, w := range q.Windows {
		if w.Key == "7d" {
			wkUsed = w.UsedPercent
			if sec <= 86400 {
				sec = parseWeeklyResetUnix(w.ResetsAt)
			}
		}
	}
	return sec, wkUsed
}

// FamilyGroupFor returns shared Google One family-group peers for (selfID, weeklyResetUnix), or nil if unshared.
func (idx *WeeklyQuotaIndex) FamilyGroupFor(selfID, weeklyResetUnix int64) *FamilyGroupInfo {
	if idx == nil || weeklyResetUnix <= 86400 {
		return nil
	}
	bucket := idx.bySecond[weeklyResetUnix]
	if len(bucket) < 2 {
		return nil
	}
	peerIDs := make([]int64, 0, len(bucket)-1)
	peerEmails := make([]string, 0, len(bucket)-1)
	bannedIDs := []int64{}
	for _, item := range bucket {
		if item.id == selfID {
			continue
		}
		peerIDs = append(peerIDs, item.id)
		if item.email != "" {
			peerEmails = append(peerEmails, item.email)
		}
		if item.banned {
			bannedIDs = append(bannedIDs, item.id)
		}
	}
	if len(peerIDs) == 0 {
		return nil
	}
	hasBanned := len(bannedIDs) > 0
	severity := "warn"
	msg := formatPeerIDsMessage(peerIDs, false)
	if hasBanned {
		severity = "blocked"
		msg = formatPeerIDsMessage(bannedIDs, true)
	}
	return &FamilyGroupInfo{
		ResetAt:       time.Unix(weeklyResetUnix, 0).UTC().Format(time.RFC3339),
		ResetUnix:     weeklyResetUnix,
		PeerIDs:       peerIDs,
		PeerEmails:    peerEmails,
		BannedPeerIDs: bannedIDs,
		HasBannedPeer: hasBanned,
		Severity:      severity,
		Message:       msg,
	}
}

func formatPeerIDsMessage(ids []int64, banned bool) string {
	tags := make([]string, 0, len(ids))
	for _, id := range ids {
		tags = append(tags, "#"+strconv.FormatInt(id, 10))
	}
	joined := strings.Join(tags, ", ")
	if banned {
		return fmt.Sprintf("Shares exact weekly quota reset second with banned account %s / 与已封禁账号 %s 周配额同秒重置，疑似同一 Google One 家庭组连坐高危", joined, joined)
	}
	return fmt.Sprintf("Shares exact weekly quota reset second with %s / 与账号 %s 周配额同秒重置，疑似同一 Google One 家庭组", joined, joined)
}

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
	resetUnix := resolveAccountWeeklyUnix(acc.WeeklyResetUnix, q)
	fg := idx.FamilyGroupFor(acc.ID, resetUnix)
	if settings.BlockBannedFamilyGroup && fg != nil && fg.HasBannedPeer && resetUnix > now.Unix() {
		ra := max(int(resetUnix-now.Unix()), 60)
		return &hubcore.HubError{
			HTTPStatus:    http.StatusTooManyRequests,
			RetryAfterSec: ra,
			Type:          hubcore.TypeRateLimit,
			Code:          hubcore.CodeAccountQuotaExhausted,
			Message:       "Blocked to prevent collateral ban: shared Google One family group contains banned peer / 同 Google One 家庭组存在已封禁关联账号，前置阻断防连坐",
		}
	}
	if !settings.QuotaGateEnabled {
		return nil
	}
	if err := checkSharedFamilyWeeklyExhausted(resetUnix, idx, settings.MinRemainingFraction, now); err != nil {
		return err
	}
	return checkAccountLocalQuota(q, model, cmp.Or(upstreamModel, model), settings.MinRemainingFraction, now)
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

func checkSharedFamilyWeeklyExhausted(resetUnix int64, idx *WeeklyQuotaIndex, minRem float64, now time.Time) *hubcore.HubError {
	if idx == nil || resetUnix <= now.Unix() {
		return nil
	}
	for _, peer := range idx.bySecond[resetUnix] {
		rem := (100.0 - peer.weeklyUsed) / 100.0
		if peer.weeklyUsed >= 100.0 || (minRem > 0 && rem <= minRem) {
			ra := max(int(resetUnix-now.Unix()), 60)
			return &hubcore.HubError{
				HTTPStatus:    http.StatusTooManyRequests,
				RetryAfterSec: ra,
				Type:          hubcore.TypeRateLimit,
				Code:          hubcore.CodeAccountQuotaExhausted,
				Message:       "Shared Google One family group weekly quota is exhausted / 同一 Google One 家庭组共享周配额已耗尽",
			}
		}
	}
	return nil
}

func checkAccountLocalQuota(q *QuotaDTO, model, echoModel string, minRem float64, now time.Time) *hubcore.HubError {
	if q == nil {
		return nil
	}
	for _, w := range q.Windows {
		rt, err := time.Parse(time.RFC3339, w.ResetsAt)
		if err != nil || !rt.After(now) {
			continue
		}
		rem := (100.0 - w.UsedPercent) / 100.0
		if w.UsedPercent >= 100.0 || (minRem > 0 && rem <= minRem) {
			return &hubcore.HubError{
				HTTPStatus:    http.StatusTooManyRequests,
				RetryAfterSec: max(int(math.Ceil(rt.Sub(now).Seconds())), 60),
				Type:          hubcore.TypeRateLimit,
				Code:          hubcore.CodeAccountQuotaExhausted,
				Message:       fmt.Sprintf("Account %s quota window is exhausted / 账号 %s 配额窗口已耗尽", w.Key, w.Key),
			}
		}
	}
	baseFam := strings.ToLower(reModelSuffix.ReplaceAllString(strings.TrimSpace(model), ""))
	for _, m := range q.Models {
		if !matchesModelBucket(m.Model, model, baseFam) {
			continue
		}
		rt, err := time.Parse(time.RFC3339, m.ResetsAt)
		if err != nil || !rt.After(now) {
			continue
		}
		rem := (100.0 - m.UsedPercent) / 100.0
		if m.UsedPercent >= 100.0 || (minRem > 0 && rem <= minRem) {
			ra := max(int(math.Ceil(rt.Sub(now).Seconds())), 60)
			return hubcore.NewModelQuotaExhaustedError(echoModel, "Model quota bucket exhausted / 当前模型配额桶已耗尽", ra)
		}
	}
	return nil
}

func matchesModelBucket(bucketModel, reqModel, baseFam string) bool {
	if strings.EqualFold(bucketModel, reqModel) {
		return true
	}
	lb := strings.ToLower(bucketModel)
	return baseFam != "" && (lb == baseFam || strings.HasPrefix(lb, baseFam+"-"))
}
