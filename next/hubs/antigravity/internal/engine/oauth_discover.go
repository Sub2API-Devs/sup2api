package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type onboardBuildArgs struct {
	accountID     int64
	accountAPIKey string
	name          string
	hintEmail     string
	authType      string
	proxyURL      string
	clearProxy    bool
	egress        loginEgress
	tokens        AccountTokens
}

func (e *Engine) resolveOnboardingProxy(ctx context.Context, accountID int64, explicitProxy string, clearProxy bool) string {
	if clearProxy {
		return ""
	}
	if explicitProxy != "" {
		return explicitProxy
	}
	if accountID > 0 {
		if rec, err := e.accounts.GetAccountRecord(ctx, accountID); err == nil && rec != nil {
			return rec.ProxyURL
		}
	}
	return ""
}

// loginEgress is the exit check made before Google is contacted: the report, and the account it was judged for.
type loginEgress struct {
	accountID int64
	json      string
}

// checkTargetProxyBinding checks the exit before any credentials go to Google through it. When the request names no
// account, the only account using the proxy is taken for the one that signs in, so that it is not refused for its own
// exit; bindDiscoveredAccount settles that once Google has named the account.
func (e *Engine) checkTargetProxyBinding(ctx context.Context, accountID int64, proxyURL string) (loginEgress, error) {
	if accountID > 0 {
		raw, err := e.CheckProxyBinding(ctx, accountID, proxyURL)
		return loginEgress{accountID: accountID, json: raw}, err
	}
	settings, exits, fp := e.Settings(), e.Peers(ctx).Egress, StaticProxyFingerprint(proxyURL)
	ids := exits.sharedWith("", fp, 0)
	if settings.BlockSharedEgress && len(ids) > 1 {
		return loginEgress{}, proxySharedError(ids)
	}
	var checkID int64
	// A banned owner is not assumed: its own taint would be overlooked, and a new account would sign in through it.
	if len(ids) == 1 && (!settings.BlockTaintedIP || exits.taintedBy("", fp, 0) == "") {
		checkID = ids[0]
	}
	raw, err := e.maybeVerifyLoginEgress(ctx, checkID, proxyURL)
	return loginEgress{accountID: checkID, json: raw}, err
}

// bindDiscoveredAccount points args at the account the Hub already has for subjectID, with its proxy when the request
// brought none. The exit is judged again when it, or the account it was judged for, turns out to be another one.
func (e *Engine) bindDiscoveredAccount(ctx context.Context, args *onboardBuildArgs, subjectID string) error {
	if args.accountID > 0 {
		return nil
	}
	existingID, err := e.accounts.FindAccountBySubject(ctx, subjectID)
	if err != nil {
		return err
	}
	nextProxy := e.resolveOnboardingProxy(ctx, existingID, args.proxyURL, args.clearProxy)
	if err := e.checkSharedProxy(ctx, existingID, nextProxy); err != nil {
		return err
	}
	if nextProxy != args.proxyURL || existingID != args.egress.accountID || args.egress.json == "" {
		raw, err := e.maybeVerifyLoginEgress(ctx, existingID, nextProxy)
		if err != nil {
			return err
		}
		args.egress = loginEgress{accountID: existingID, json: raw}
	}
	args.accountID, args.proxyURL = existingID, nextProxy
	return nil
}

// maybeVerifyLoginEgress inspects the exit of a proxy an account is about to get. A refusal is a 4xx: it is about the
// request, and a 5xx would make the plugin's event queue send the same change over and over.
func (e *Engine) maybeVerifyLoginEgress(ctx context.Context, accountID int64, proxyURL string) (string, error) {
	settings := e.Settings()
	if !settings.VerifyEgressOnLogin {
		return "", nil
	}
	rep, err := e.CheckProxyEgress(ctx, accountID, proxyURL)
	if err != nil && ctx.Err() != nil {
		return "", e.toHubError(err, proxyURL)
	}
	if err != nil {
		return "", &hubcore.HubError{
			HTTPStatus: http.StatusUnprocessableEntity,
			Type:       hubcore.TypeInvalidRequest,
			Code:       "proxy_unreachable",
			Message:    e.Redact(err.Error(), proxyURL),
		}
	}
	if rep.Verdict == "blocked" {
		msg := "Egress IP rejected by hub anti-ban policy / 出口 IP 未通过防封策略拦截"
		if len(rep.Warnings) > 0 {
			msg = strings.Join(rep.Warnings, "; ")
		}
		return "", &hubcore.HubError{
			HTTPStatus: http.StatusConflict,
			Type:       hubcore.TypeInvalidRequest,
			Code:       "proxy_egress_blocked",
			Message:    msg,
		}
	}
	raw, _ := json.Marshal(rep)
	return string(raw), nil
}

func (e *Engine) finalizeOnboardedAccount(ctx context.Context, args onboardBuildArgs) (*OnboardedAccountData, error) {
	prof, verify, fatalErr := e.DiscoverGoogleAccount(ctx, args.accountID, args.tokens.AccessToken, args.proxyURL)
	if fatalErr != nil {
		return nil, fatalErr
	}
	if err := e.bindDiscoveredAccount(ctx, &args, prof.SubjectID); err != nil {
		return nil, err
	}
	email := cmp.Or(prof.Email, args.hintEmail)
	status := "active"
	statusReason := ""
	if verify.Required {
		status = "error"
		statusReason = "verification_required: Google requires interactive account verification / Google 要求账号完成二次身份验证"
	}
	return &OnboardedAccountData{
		Name:          args.name, // the store names a new account after its email and keeps the name of an old one
		AuthType:      cmp.Or(args.authType, "google_oauth"),
		Email:         email,
		SubjectID:     prof.SubjectID,
		PlanType:      prof.PlanType,
		PlanLabel:     prof.PlanLabel,
		ProjectID:     prof.ProjectID,
		Tokens:        args.tokens,
		ProxyURL:      args.proxyURL,
		ClearProxy:    args.clearProxy,
		AccountID:     args.accountID,
		AccountAPIKey: args.accountAPIKey,
		VerifyURL:     verify.URL,
		Status:        status,
		StatusReason:  statusReason,
		EgressJSON:    args.egress.json,
	}, nil
}

// Verification says whether Google wants the owner to verify the account first, and where. URL may be unknown.
type Verification struct {
	Required bool
	URL      string
}

// DiscoverGoogleAccount queries userinfo + loadCodeAssist (+ onboardUser when project is empty). An account waiting
// for verification is no error: it is stored as such (§2.2 #11).
func (e *Engine) DiscoverGoogleAccount(ctx context.Context, accountID int64, accessToken, proxyURL string) (DiscoveredProfile, Verification, *hubcore.HubError) {
	var prof DiscoveredProfile
	if email, sub := e.fetchGoogleUserInfo(ctx, accountID, accessToken, proxyURL); email != "" || sub != "" {
		prof.Email = email
		prof.SubjectID = sub
	}

	caBody := map[string]any{
		"metadata": map[string]any{"ideType": AntigravityIDEType},
		"mode":     "FULL_ELIGIBILITY_CHECK",
	}
	rawBody, _ := json.Marshal(caBody)
	resp, err := e.postV1InternalOnce(ctx, AccountRecord{ID: accountID, ProxyURL: proxyURL}, accessToken, "loadCodeAssist", rawBody, false)
	if err != nil {
		return prof, Verification{}, e.toHubError(err, proxyURL, accessToken)
	}
	bodyBytes, rErr := readResponseBodyMaybeGzip(resp, 256*1024)
	_ = resp.Body.Close()
	if rErr != nil {
		return prof, Verification{}, nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		cf := ClassifyFailure(FailureInput{
			Status:      resp.StatusCode,
			ContentType: resp.Header.Get("Content-Type"),
			Headers:     resp.Header,
			Body:        bodyBytes,
		})
		if cf.HubErr != nil && cf.HubErr.Code == hubcore.CodeVerificationRequired {
			return prof, Verification{Required: true, URL: cf.VerifyURL}, nil
		}
		if cf.HubErr != nil && (cf.HubErr.Code == hubcore.CodeAccountBanned || cf.HubErr.Code == hubcore.CodeProxyError || cf.HubErr.Code == hubcore.CodeUpstreamAuthRejected) {
			cf.HubErr.Message = e.Redact(cf.HubErr.Message, proxyURL, accessToken)
			return prof, Verification{}, cf.HubErr
		}
		return prof, Verification{}, nil
	}

	tierID, projectID, verify := parseLoadCodeAssistJSON(bodyBytes)
	if tierID != "" {
		prof.PlanType = tierID
		prof.PlanLabel = TierLabelFor(tierID)
	}
	if projectID == "" && tierID != "" && !verify.Required {
		projectID = e.tryOnboardProject(ctx, accountID, accessToken, proxyURL, tierID)
	}
	prof.ProjectID = projectID
	return prof, verify, nil
}

func (e *Engine) fetchGoogleUserInfo(ctx context.Context, accountID int64, accessToken, proxyURL string) (email, sub string) {
	settings := e.Settings()
	uiURL := cmp.Or(strings.TrimSpace(e.endpoints.OAuthUserInfoURL), DefaultOAuthUserInfoURL)
	resp, err := e.transport.Do(ctx, transport.Request{
		AccountID:    accountID,
		ProxyURL:     proxyURL,
		RequireProxy: settings.RequireProxy,
		Profile:      settings.UTLSProfile,
		PreferHTTP2:  settings.UTLSHTTP2,
		Method:       http.MethodGet,
		URL:          uiURL,
		Headers:      map[string]string{"Authorization": "Bearer " + accessToken, "Accept": "application/json"},
	})
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	return strings.ToLower(firstString(doc, "email")), firstString(doc, "id", "sub")
}

func (e *Engine) tryOnboardProject(ctx context.Context, accountID int64, accessToken, proxyURL, tierID string) string {
	rawReq, _ := json.Marshal(map[string]any{"tierId": tierID})
	resp, err := e.postV1InternalOnce(ctx, AccountRecord{ID: accountID, ProxyURL: proxyURL}, accessToken, "onboardUser", rawReq, false)
	if err != nil {
		return ""
	}
	raw, rErr := readResponseBodyMaybeGzip(resp, 128*1024)
	_ = resp.Body.Close()
	if rErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	inner := unwrapResponseMap(doc)
	return extractCloudProjectField(inner)
}

// parseLoadCodeAssistJSON reads the tier and project of an account. One that has no project and is told to verify
// itself cannot work yet, even if Google already offers it the free tier.
func parseLoadCodeAssistJSON(raw []byte) (tierID, projectID string, verify Verification) {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return "", "", verify
	}
	tierID = cmp.Or(readTierID(doc["paidTier"]), readTierID(doc["currentTier"]))
	projectID = extractCloudProjectField(doc)
	tiers, _ := doc["ineligibleTiers"].([]any)
	if projectID != "" {
		return tierID, projectID, verify
	}
	for _, item := range tiers {
		tm, _ := item.(map[string]any)
		link := SanitizeHTTPSURL(firstString(tm, "validationUrl", "validation_url", "verify_url"))
		if strings.EqualFold(firstString(tm, "reasonCode", "reason_code"), "VALIDATION_REQUIRED") || link != "" {
			verify = Verification{Required: true, URL: cmp.Or(verify.URL, link)}
		}
	}
	return tierID, projectID, verify
}

func readTierID(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		return firstString(x, "id", "tierId")
	}
	return ""
}

func extractCloudProjectField(doc map[string]any) string {
	if doc == nil {
		return ""
	}
	switch p := doc["cloudaicompanionProject"].(type) {
	case string:
		if strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p)
		}
	case map[string]any:
		if id := firstString(p, "id", "projectId"); id != "" {
			return id
		}
	}
	return firstString(doc, "projectId", "project")
}
