package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type familyPeerEntry struct {
	id     int64
	email  string
	banned bool
}

// WeeklyQuotaIndex provides O(1) Google One family-group peer detection by exact weekly_reset_unix second.
type WeeklyQuotaIndex struct {
	bySecond map[int64][]familyPeerEntry
}

// BuildWeeklyQuotaIndex constructs an O(1) weekly reset second index across all accounts.
func BuildWeeklyQuotaIndex(peers []AccountPeer) *WeeklyQuotaIndex {
	idx := &WeeklyQuotaIndex{bySecond: make(map[int64][]familyPeerEntry)}
	for _, p := range peers {
		sec := resolveAccountWeeklyUnix(p.WeeklyResetUnix, ParseStoredQuotaJSON(p.QuotaJSON))
		if sec <= 86400 {
			continue
		}
		idx.bySecond[sec] = append(idx.bySecond[sec], familyPeerEntry{
			id:     p.ID,
			email:  p.Email,
			banned: strings.TrimSpace(p.BanCode) != "",
		})
	}
	return idx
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

func formatAccountIDs(ids []int64) string {
	tags := make([]string, 0, len(ids))
	for _, id := range ids {
		tags = append(tags, "#"+strconv.FormatInt(id, 10))
	}
	return strings.Join(tags, ", ")
}

func formatPeerIDsMessage(ids []int64, banned bool) string {
	joined := formatAccountIDs(ids)
	if banned {
		return fmt.Sprintf("Shares exact weekly quota reset second with banned account %s / 与已封禁账号 %s 周配额同秒重置，疑似同一 Google One 家庭组连坐高危", joined, joined)
	}
	return fmt.Sprintf("Shares exact weekly quota reset second with %s / 与账号 %s 周配额同秒重置，疑似同一 Google One 家庭组", joined, joined)
}
