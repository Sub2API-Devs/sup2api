package account

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	// ResetCreditsPath and ResetConsumePath are the ChatGPT wham reset-credit endpoints.
	ResetCreditsPath = "/backend-api/wham/rate-limit-reset-credits"
	ResetConsumePath = ResetCreditsPath + "/consume"

	accountRequestTimeout = 30 * time.Second
	resetLockTTL          = 2*accountRequestTimeout + 30*time.Second

	OutcomeReset           = "reset"
	OutcomeAlreadyRedeemed = "already_redeemed"
	OutcomeNothingToReset  = "nothing_to_reset"
	OutcomeNoCredit        = "no_credit"
)

// ResetCredit represents one official rate-limit reset credit entry.
type ResetCredit struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	GrantedAt   int64  `json:"granted_at"`
	ExpiresAt   *int64 `json:"expires_at"`
}

// ResetCreditsResponse holds parsed available_count and sorted ResetCredit entries.
type ResetCreditsResponse struct {
	AvailableCount int           `json:"available_count"`
	Credits        []ResetCredit `json:"credits"`
}

// ResetLockName returns the per-account lock name for spending a reset credit.
func ResetLockName(id int64) string {
	return "codex-reset:" + strconv.FormatInt(id, 10)
}

func sleepWithCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ParseResetCredits leniently decodes a GET /wham/rate-limit-reset-credits JSON body,
// sorting credits soonest-expiry-first with open-ended credits last.
func ParseResetCredits(body []byte) (ResetCreditsResponse, error) {
	if !gjson.ValidBytes(body) {
		return ResetCreditsResponse{}, errors.New("not JSON / 不是 JSON")
	}
	res := gjson.ParseBytes(body)
	out := ResetCreditsResponse{Credits: []ResetCredit{}}
	res.Get("credits").ForEach(func(_, c gjson.Result) bool {
		granted, _ := parseRFC3339Unix(c.Get("granted_at").String())
		cr := ResetCredit{
			ID:          c.Get("id").String(),
			Title:       c.Get("title").String(),
			Description: c.Get("description").String(),
			Status:      c.Get("status").String(),
			GrantedAt:   granted,
		}
		if exp, ok := parseRFC3339Unix(c.Get("expires_at").String()); ok {
			cr.ExpiresAt = &exp
		}
		out.Credits = append(out.Credits, cr)
		return true
	})
	slices.SortStableFunc(out.Credits, compareCreditExpiry)
	if n := res.Get("available_count"); n.Exists() {
		out.AvailableCount = int(n.Int())
	} else {
		for _, c := range out.Credits {
			if c.Status == "available" {
				out.AvailableCount++
			}
		}
	}
	return out, nil
}

func compareCreditExpiry(a, b ResetCredit) int {
	switch {
	case a.ExpiresAt == nil && b.ExpiresAt == nil:
		return 0
	case a.ExpiresAt == nil:
		return 1
	case b.ExpiresAt == nil:
		return -1
	}
	return cmp.Compare(*a.ExpiresAt, *b.ExpiresAt)
}

func parseRFC3339Unix(s string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}
