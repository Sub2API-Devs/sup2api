package engine

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// maxAuthCodeBytes is far beyond any code of Google and within what a terminal takes as one line.
const maxAuthCodeBytes = 2048

const settleTimeout = 15 * time.Second

type onboardBuildArgs struct {
	accountID     int64
	accountAPIKey string
	name          string
	proxyURL      string
	clearProxy    bool
	hintEmail     string         // what an import says about its owner
	hinted        *AccountRecord // the account of hintEmail, when the sign-in borrowed its proxy
}

// admitOnboarding settles which proxy agy signs in through, and refuses the sign-in when that proxy may not be used.
func (e *Engine) admitOnboarding(ctx context.Context, accountID int64, explicitProxy string, clearProxy bool) (string, error) {
	if err := e.checkBridge(); err != nil {
		return "", err
	}
	proxyURL, err := e.resolveOnboardingProxy(ctx, accountID, strings.TrimSpace(explicitProxy), clearProxy)
	if err != nil {
		return "", err
	}
	if err := checkRequiredProxy(proxyURL, e.Settings()); err != nil {
		return "", err
	}
	return proxyURL, e.checkOnboardingProxy(ctx, accountID, proxyURL)
}

// resolveOnboardingProxy returns the proxy of the request or else the account's own. An account that cannot be read is
// an error: taking it for one without a proxy would expose the Hub's address.
func (e *Engine) resolveOnboardingProxy(ctx context.Context, accountID int64, explicitProxy string, clearProxy bool) (string, error) {
	if clearProxy {
		return "", nil
	}
	if explicitProxy != "" || accountID <= 0 {
		return explicitProxy, nil
	}
	rec, err := e.accounts.GetAccountRecord(ctx, accountID)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(rec.ProxyURL), nil
}

// hintedProxyAccount returns the account an import without a target and a proxy claims to be for, when that account has a
// proxy: agy must not sign in without it. The claim is settled by settleOwner. nil means that there is none.
func (e *Engine) hintedProxyAccount(ctx context.Context, in ImportAccountInput, hintEmail string) (*AccountRecord, error) {
	if in.AccountID > 0 || in.ClearProxy || strings.TrimSpace(in.ProxyURL) != "" || hintEmail == "" {
		return nil, nil
	}
	id, err := e.accounts.FindAccountByEmail(ctx, hintEmail)
	if err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, e.checkAmbiguousHint(ctx, hintEmail)
	}
	rec, err := e.accounts.GetAccountRecord(ctx, id)
	if err != nil || strings.TrimSpace(rec.ProxyURL) == "" {
		return nil, err
	}
	return rec, nil
}

// checkAmbiguousHint refuses an address that several accounts share when one of them has a proxy: which one to use is
// not for the Hub to guess, and using none would show its own address.
func (e *Engine) checkAmbiguousHint(ctx context.Context, email string) error {
	peers, err := e.accounts.ListAccountPeers(ctx)
	if err != nil {
		return err
	}
	for _, peer := range peers {
		if peer.ProxyFP != "" && strings.EqualFold(strings.TrimSpace(peer.Email), email) {
			return invalidRequest("Several accounts have this email; name account_id or proxy_url / 有多个账号使用该邮箱，请指定 account_id 或 proxy_url")
		}
	}
	return nil
}

// checkOnboardingProxy checks the proxy before any credentials go to Google through it. When the request names no
// account, the only account using the proxy is taken for the one that signs in, so that it is not refused for its own
// exit; bindDiscoveredAccount settles that once Google has named the account.
func (e *Engine) checkOnboardingProxy(ctx context.Context, accountID int64, proxyURL string) error {
	if accountID > 0 {
		return e.CheckProxyBinding(ctx, accountID, proxyURL)
	}
	exits, fp := e.Peers(ctx).Egress, StaticProxyFingerprint(proxyURL)
	owners := exits.sharedWith("", fp, 0)
	if e.Settings().BlockSharedEgress && len(owners) > 1 {
		return proxySharedError(owners)
	}
	// A banned owner is not assumed: its own taint would be overlooked, and a new account would sign in through it.
	if len(owners) == 1 && exits.taintedBy("", fp, 0) == "" {
		accountID = owners[0]
	}
	return e.CheckProxyBinding(ctx, accountID, proxyURL)
}

// settleOwner decides which account the credentials belong to. Only an email that Google named finds an existing one.
func (e *Engine) settleOwner(ctx context.Context, args *onboardBuildArgs, verifiedEmail string) error {
	switch {
	case args.hinted != nil:
		if !strings.EqualFold(verifiedEmail, args.hintEmail) {
			return &hubcore.HubError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "account_mismatch",
				Message:    "Imported token does not belong to the hinted account email / 导入令牌的实际邮箱与所填账号邮箱不一致",
			}
		}
		// The account keeps the proxy it has by now.
		args.accountID, args.proxyURL = args.hinted.ID, ""
		return nil
	case args.accountID > 0:
		return nil
	case verifiedEmail == "": // a new account, for which the proxy may not be another one's
		return e.CheckProxyBinding(ctx, 0, args.proxyURL)
	default:
		return e.bindDiscoveredAccount(ctx, args, verifiedEmail)
	}
}

// bindDiscoveredAccount points args at the account the Hub already has for email, with its proxy when the request
// brought none, and judges the proxy again for the account it now belongs to.
func (e *Engine) bindDiscoveredAccount(ctx context.Context, args *onboardBuildArgs, email string) error {
	existingID, err := e.accounts.FindAccountByEmail(ctx, email)
	if err != nil {
		return err
	}
	proxyURL, err := e.resolveOnboardingProxy(ctx, existingID, args.proxyURL, args.clearProxy)
	if err != nil {
		return err
	}
	if err := e.CheckProxyBinding(ctx, existingID, proxyURL); err != nil {
		return err
	}
	args.accountID, args.proxyURL = existingID, proxyURL
	return nil
}

// finalizeOnboardedAccount turns the outcome of a sign-in into what gets stored. An account waiting for verification is
// no failure: it is stored as such, for its credentials are good.
func (e *Engine) finalizeOnboardedAccount(ctx context.Context, args onboardBuildArgs, found *acp.DiscoveredAccount, signInErr error) (*OnboardedAccountData, error) {
	data := &OnboardedAccountData{Status: "active"}
	if signInErr != nil {
		var ae *acp.ACPError
		signedIn := found != nil && (found.RefreshToken != "" || found.AccessToken != "")
		if !signedIn || !errors.As(signInErr, &ae) || ae.ReasonCode != "VALIDATION_REQUIRED" {
			var secrets []string
			if found != nil {
				secrets = []string{found.RefreshToken, found.AccessToken}
			}
			return nil, e.onboardingError(ctx, signInErr, args.proxyURL, secrets...)
		}
		data.Status, data.VerifyURL = "error", SanitizeHTTPSURL(ae.VerifyURL)
		data.StatusReason = "verification_required: Google requires interactive account verification / Google 要求账号完成二次身份验证"
	}
	// The authorization code or the former refresh token is used up: a caller that hangs up now must not cost the new one.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	verifiedEmail := strings.TrimSpace(found.Email)
	if err := e.settleOwner(saveCtx, &args, verifiedEmail); err != nil {
		return nil, err
	}
	data.Name = args.name // the store names a new account after its email and keeps the name of an old one
	data.AuthType = "google_oauth"
	data.Email, data.EmailVerified, data.ProjectID = cmp.Or(verifiedEmail, args.hintEmail), verifiedEmail != "", found.ProjectID
	if found.PlanType != "" {
		data.PlanType, data.PlanLabel = found.PlanType, TierLabelFor(found.PlanType)
	}
	data.Tokens = AccountTokens{AccessToken: found.AccessToken, RefreshToken: found.RefreshToken, TokenType: "Bearer", ExpiresAt: found.ExpiresAt}
	if found.AccessToken == "" {
		data.Tokens.ExpiresAt = time.Time{}
	}
	data.ProxyURL, data.ClearProxy = args.proxyURL, args.clearProxy
	data.AccountID, data.AccountAPIKey = args.accountID, args.accountAPIKey
	return data, nil
}

// onboardingError maps the failure of a sign-in to the standard error contract, without any secret in it.
func (e *Engine) onboardingError(ctx context.Context, err error, proxyURL string, secrets ...string) error {
	if errors.Is(err, acp.ErrLoginSessionGone) {
		return oauthSessionGone()
	}
	if he := abandonedCall(ctx, err); he != nil {
		return he
	}
	var ae *acp.ACPError
	if !errors.As(err, &ae) {
		return e.toHubError(err, proxyURL, secrets...)
	}
	he := classifyACPError(ae, "").HubErr
	if ae.ReasonCode == acp.ReasonLoginFailed {
		he = &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "oauth_exchange_failed", Message: ae.Message}
	}
	he.Message = e.Redact(he.Message, proxyURL, secrets...)
	return he
}

// parseCallbackCodeAndState reads the URL the browser ended up at, or its query or fragment. The state is required: it
// is what proves that the code answers this authorization and not one somebody else started.
func parseCallbackCodeAndState(raw string) (code, state string, err error) {
	s := strings.ReplaceAll(strings.Trim(raw, "\"'<>` \t\r\n"), "&amp;", "&")
	if s == "" {
		return "", "", invalidRequest("callback_url is required / 请输入回调 URL")
	}
	s, fragment, _ := strings.Cut(s, "#")
	_, query, found := strings.Cut(s, "?")
	if !found && !strings.Contains(s, "://") && strings.Contains(s, "=") {
		query = s
	}
	q, qErr := url.ParseQuery(query)
	if qErr != nil {
		return "", "", invalidRequest("Paste the complete callback URL: it must contain code and state / 请粘贴完整的回调地址，其中必须包含 code 和 state")
	}
	if strings.TrimSpace(q.Get("code")) == "" && strings.TrimSpace(q.Get("error")) == "" && fragment != "" {
		if fq, fErr := url.ParseQuery(fragment); fErr == nil {
			q = fq
		}
	}
	if denied := strings.TrimSpace(q.Get("error")); denied != "" {
		return "", "", &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "oauth_access_denied",
			Message:    "Google OAuth returned error: " + clipString(denied, 200) + " / Google 拒绝了本次授权",
		}
	}
	code, state = strings.TrimSpace(q.Get("code")), strings.TrimSpace(q.Get("state"))
	if len(code) > maxAuthCodeBytes {
		return "", "", invalidRequest("The authorization code is too long / 授权码过长")
	}
	if code == "" || state == "" || strings.ContainsAny(code, "\r\n\x00\x03\x04\x1b") {
		return "", "", invalidRequest("Paste the complete callback URL: it must contain code and state / 请粘贴完整的回调地址，其中必须包含 code 和 state")
	}
	return code, state, nil
}
