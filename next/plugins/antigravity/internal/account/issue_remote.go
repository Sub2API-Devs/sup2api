package account

import (
	"cmp"
	"net/url"
	"strings"

	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// issueFromRemoteSummary reads a pending verification or ban from the hub's
// account state, false when there is none.
func issueFromRemoteSummary(sum AccountSummary, nowUnix int64) (subhubclient.AccountIssue, bool) {
	verifyURL := cleanIssueURL(sum.VerifyURL)
	appealURL := cleanIssueURL(sum.AppealURL)
	st := strings.ToLower(strings.TrimSpace(sum.RemoteStatus))
	switch {
	case appealURL != "" || st == "banned" || st == subhubclient.CodeAccountBanned || strings.TrimSpace(sum.BanCode) != "":
		msg := cmp.Or(strings.TrimSpace(sum.StatusReason), strings.TrimSpace(sum.BanCode))
		return subhubclient.AccountIssue{
			Code:           subhubclient.CodeAccountBanned,
			Message:        msg,
			VerifyURL:      verifyURL,
			AppealURL:      appealURL,
			DetectedAtUnix: cmp.Or(sum.UpdatedAt, nowUnix),
		}, true
	case verifyURL != "" || st == subhubclient.CodeVerificationRequired || needsVerification(sum.StatusReason):
		return subhubclient.AccountIssue{
			Code:           subhubclient.CodeVerificationRequired,
			Message:        strings.TrimSpace(sum.StatusReason),
			VerifyURL:      verifyURL,
			AppealURL:      appealURL,
			DetectedAtUnix: cmp.Or(sum.UpdatedAt, nowUnix),
		}, true
	default:
		return subhubclient.AccountIssue{}, false
	}
}

// needsVerification recognizes an account the hub took in although Google wants
// a verification and named no page for it: only the reason tells.
func needsVerification(statusReason string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(statusReason)), subhubclient.CodeVerificationRequired)
}

func cleanIssueURL(raw string) string {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return s
}
