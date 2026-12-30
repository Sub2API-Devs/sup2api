package engine

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type onboardBuildArgs struct {
	accountID     int64
	accountAPIKey string
	name          string
	proxyURL      string
	clearProxy    bool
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

// bindDiscoveredAccount points args at the account the Hub already has for email, with its proxy when the request
// brought none, and judges the proxy again for the account it now belongs to.
func (e *Engine) bindDiscoveredAccount(ctx context.Context, args *onboardBuildArgs, email string) error {
	if args.accountID > 0 {
		return nil
	}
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
	if err := e.bindDiscoveredAccount(ctx, &args, found.Email); err != nil {
		return nil, err
	}
	data.Name = args.name // the store names a new account after its email and keeps the name of an old one
	data.AuthType = "google_oauth"
	data.Email, data.ProjectID = found.Email, found.ProjectID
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

// parseCallbackCodeAndState reads the URL the browser ended up at, or its query. The state is required: it is what
// proves that the code answers this authorization and not one somebody else started.
func parseCallbackCodeAndState(raw string) (code, state string, err error) {
	query := strings.TrimSpace(raw)
	if query == "" {
		return "", "", invalidRequest("callback_url is required / 请输入回调 URL")
	}
	if u, pErr := url.Parse(query); pErr == nil && u.RawQuery != "" {
		query = u.RawQuery
	}
	q, _ := url.ParseQuery(query)
	if denied := strings.TrimSpace(q.Get("error")); denied != "" {
		return "", "", &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "oauth_access_denied",
			Message:    "Google OAuth returned error: " + clipString(denied, 200) + " / Google 拒绝了本次授权",
		}
	}
	code, state = strings.TrimSpace(q.Get("code")), strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" || strings.ContainsAny(code, "\r\n\x00\x03\x04\x1b") {
		return "", "", invalidRequest("Paste the complete callback URL: it must contain code and state / 请粘贴完整的回调地址，其中必须包含 code 和 state")
	}
	return code, state, nil
}
