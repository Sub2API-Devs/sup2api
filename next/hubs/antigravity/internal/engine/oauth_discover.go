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
	egressJSON    string
	tokens        AccountTokens
}

func (e *Engine) resolveOnboardingProxy(ctx context.Context, accountID int64, explicitProxy string, clearProxy bool) string {
	if clearProxy {
		return ""
	}
	if explicitProxy != "" {
		return explicitProxy
	}
	if accountID > 0 && e.accounts != nil {
		if rec, err := e.accounts.GetAccountRecord(ctx, accountID); err == nil && rec != nil {
			return rec.ProxyURL
		}
	}
	return ""
}

func (e *Engine) maybeVerifyLoginEgress(ctx context.Context, accountID int64, proxyURL string) (string, error) {
	settings := e.Settings()
	if !settings.VerifyEgressOnLogin {
		return "", nil
	}
	var peers []AccountPeer
	if e.accounts != nil {
		peers, _ = e.accounts.ListAccountPeers(ctx)
	}
	rep, err := e.CheckProxyEgress(ctx, accountID, proxyURL, peers)
	if err != nil {
		return "", e.toHubError(err, proxyURL)
	}
	if rep.Verdict == "blocked" {
		msg := "Egress IP rejected by hub anti-ban policy / 出口 IP 未通过防封策略拦截"
		if len(rep.Warnings) > 0 {
			msg = strings.Join(rep.Warnings, "; ")
		}
		return "", &hubcore.HubError{
			HTTPStatus: http.StatusBadGateway,
			Code:       hubcore.CodeProxyError,
			Type:       hubcore.TypeUpstream,
			Message:    msg,
		}
	}
	raw, _ := json.Marshal(rep)
	return string(raw), nil
}

func (e *Engine) finalizeOnboardedAccount(ctx context.Context, args onboardBuildArgs) (*OnboardedAccountData, error) {
	prof, verifyURL, fatalErr := e.DiscoverGoogleAccount(ctx, args.accountID, args.tokens.AccessToken, args.proxyURL)
	if fatalErr != nil {
		return nil, fatalErr
	}
	email := cmp.Or(prof.Email, args.hintEmail)
	status := "active"
	statusReason := ""
	if verifyURL != "" {
		status = "error"
		statusReason = "verification_required: Google requires interactive account verification / Google 要求账号完成二次身份验证"
	}
	return &OnboardedAccountData{
		Name:          cmp.Or(args.name, email, prof.SubjectID, "antigravity-account"),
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
		VerifyURL:     verifyURL,
		Status:        status,
		StatusReason:  statusReason,
		EgressJSON:    args.egressJSON,
	}, nil
}

// DiscoverGoogleAccount queries userinfo + loadCodeAssist (+ onboardUser when project is empty).
// When Google responds with 403 VALIDATION_REQUIRED, verifyURL is returned without failing onboarding (§2.2 #11).
func (e *Engine) DiscoverGoogleAccount(ctx context.Context, accountID int64, accessToken, proxyURL string) (DiscoveredProfile, string, *hubcore.HubError) {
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
		return prof, "", e.toHubError(err, proxyURL, accessToken)
	}
	bodyBytes, rErr := readResponseBodyMaybeGzip(resp, 256*1024)
	_ = resp.Body.Close()
	if rErr != nil {
		return prof, "", nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		cf := ClassifyFailure(FailureInput{
			Status:      resp.StatusCode,
			ContentType: resp.Header.Get("Content-Type"),
			Headers:     resp.Header,
			Body:        bodyBytes,
		})
		if cf.HubErr != nil && cf.HubErr.Code == hubcore.CodeVerificationRequired {
			return prof, cf.VerifyURL, nil
		}
		if cf.HubErr != nil && (cf.HubErr.Code == hubcore.CodeAccountBanned || cf.HubErr.Code == hubcore.CodeProxyError || cf.HubErr.Code == hubcore.CodeUpstreamAuthRejected) {
			cf.HubErr.Message = e.Redact(cf.HubErr.Message, proxyURL, accessToken)
			return prof, "", cf.HubErr
		}
		return prof, "", nil
	}

	tierID, projectID, verifyURL := parseLoadCodeAssistJSON(bodyBytes)
	if tierID != "" {
		prof.PlanType = tierID
		prof.PlanLabel = TierLabelFor(tierID)
	}
	if projectID == "" && tierID != "" && verifyURL == "" {
		projectID = e.tryOnboardProject(ctx, accountID, accessToken, proxyURL, tierID)
	}
	prof.ProjectID = projectID
	return prof, verifyURL, nil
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

func parseLoadCodeAssistJSON(raw []byte) (tierID, projectID, verifyURL string) {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return "", "", ""
	}
	tierID = cmp.Or(readTierID(doc["paidTier"]), readTierID(doc["currentTier"]))
	projectID = extractCloudProjectField(doc)
	if tiers, ok := doc["ineligibleTiers"].([]any); ok {
		for _, item := range tiers {
			tm, _ := item.(map[string]any)
			rc := strings.ToUpper(firstString(tm, "reasonCode", "reason_code"))
			if rc == "VALIDATION_REQUIRED" && tierID == "" {
				verifyURL = SanitizeHTTPSURL(firstString(tm, "validationUrl", "validation_url", "verify_url"))
			}
		}
	}
	return tierID, projectID, verifyURL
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
