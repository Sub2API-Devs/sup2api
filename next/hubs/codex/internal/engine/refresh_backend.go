package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type refreshWireBody struct {
	ClientID      string `json:"client_id"`
	GrantType     string `json:"grant_type"`
	RefreshReason string `json:"refresh_reason"`
	RefreshToken  string `json:"refresh_token"`
}

// refreshBackend is the hubcore.TokenBackend of an Engine.
type refreshBackend struct{ e *Engine }

// refreshData is the hubcore.TokenState.Platform of this Hub.
type refreshData struct {
	info  *AccountRuntimeInfo // as loaded
	creds AccountCredentials  // belong to the tokens of the TokenState
	done  *finishedRefresh    // only after a refresh
}

// finishedRefresh is an answer of the token endpoint the client simulation has to hear of, once it is recorded.
type finishedRefresh struct {
	account *pluginv1.Account
	old     AccountCredentials
	outcome account.RefreshOutcome
	reason  string
	at      time.Time
}

// refusedRefresh travels in hubcore.RefreshError.Err from the refusal to its record.
type refusedRefresh struct {
	*RefreshError
	done *finishedRefresh
}

func (r *refusedRefresh) Unwrap() error { return r.RefreshError }

func tokenStateOf(creds AccountCredentials) hubcore.TokenState {
	state := hubcore.TokenState{AccessToken: creds.AccessToken, RefreshToken: creds.RefreshToken}
	if exp := effectiveTokenExpiry(creds); exp > 0 {
		state.ExpiresAt = time.Unix(exp, 0).UTC()
	}
	return state
}

// LoadTokens implements hubcore.TokenBackend.
func (b refreshBackend) LoadTokens(ctx context.Context, accountID int64) (hubcore.AccountView, hubcore.TokenState, error) {
	info, err := b.e.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return hubcore.AccountView{}, hubcore.TokenState{}, err
	}
	creds := info.ResolvedCredentials()
	state := tokenStateOf(creds)
	state.Platform = refreshData{info: info, creds: creds}
	return hubcore.AccountView{ID: accountID, ProxyURL: info.ProxyURL}, state, nil
}

// SaveTokens implements hubcore.TokenBackend. The answer of a login that was replaced meanwhile must not reach the
// client simulation: it would change the session state of the new one.
func (b refreshBackend) SaveTokens(ctx context.Context, accountID int64, usedRefreshToken string, next hubcore.TokenState, _ hubcore.RefreshOutput) error {
	data, ok := next.Platform.(refreshData)
	if !ok || data.done == nil {
		return errors.New("engine: refresh without credentials")
	}
	err := b.e.accounts.SaveRefreshedCredentials(ctx, refreshUpdate(accountID, usedRefreshToken, data))
	if errors.Is(err, hubcore.ErrCredentialsChanged) {
		return err
	}
	b.e.syncRefreshOutcome(ctx, data.done)
	b.e.acctSvc.StoreSubscription(ctx, accountID, data.done.outcome.Subscription)
	return err
}

// MarkRefreshRejected implements hubcore.TokenBackend.
func (b refreshBackend) MarkRefreshRejected(ctx context.Context, accountID int64, usedRefreshToken, reason string) error {
	return b.e.accounts.MarkRefreshRejected(ctx, accountID, usedRefreshToken, reason)
}

// onRefreshRejected tells the client simulation of a recorded refusal.
func (e *Engine) onRefreshRejected(ctx context.Context, _ int64, err *hubcore.RefreshError) {
	var refused *refusedRefresh
	if errors.As(err, &refused) {
		e.syncRefreshOutcome(ctx, refused.done)
	}
}

func refreshUpdate(accountID int64, usedRefreshToken string, data refreshData) TokenRefreshUpdate {
	creds, sub := data.creds, data.done.outcome.Subscription
	up := TokenRefreshUpdate{
		AccountID:               accountID,
		UsedRefreshToken:        usedRefreshToken,
		Credentials:             creds,
		Email:                   creds.Email,
		ChatGPTAccountID:        creds.ChatGPTAccountID,
		PlanType:                creds.PlanType,
		SubscriptionActiveUntil: creds.SubscriptionActiveUntil,
		InstallationID:          creds.InstallationID,
	}
	if exp := effectiveTokenExpiry(creds); exp > 0 {
		t := time.Unix(exp, 0).UTC()
		up.TokenExpiresAt = &t
	}
	if sub.VerifiedAt > 0 {
		t := time.Unix(sub.VerifiedAt, 0).UTC()
		up.SubscriptionVerifiedAt = &t
	} else if sub.Plan != "" || sub.ActiveUntil != "" {
		t := data.done.at.UTC()
		up.SubscriptionVerifiedAt = &t
	}
	return up
}

// requestRefresh is one request to the token endpoint, through the account's proxy.
func (e *Engine) requestRefresh(ctx context.Context, in hubcore.RefreshInput) (hubcore.RefreshOutput, error) {
	data, ok := in.Current.Platform.(refreshData)
	if !ok {
		return hubcore.RefreshOutput{}, errors.New("engine: refresh without an account")
	}
	if err := e.checkProxyRequired(data.info.ProxyURL); err != nil {
		return hubcore.RefreshOutput{}, err
	}
	agent := data.creds.ResolveAgent(e.Settings())
	bodyBytes, _ := json.Marshal(refreshWireBody{
		ClientID:      CodexClientID,
		GrantType:     "refresh_token",
		RefreshReason: string(in.Reason),
		RefreshToken:  data.creds.RefreshToken,
	})
	headers := map[string]string{
		"Content-Type": "application/json",
		"Originator":   agent.Originator,
		"User-Agent":   agent.UserAgent,
	}
	if personaTLSProfile(agent.UserAgent, agent.Originator) == "native" {
		headers[codexprim.InternalTLSProfileHeader] = "native"
	}

	parseReq := &pluginv1.ParseRefreshResponseRequest{Account: data.info.ToProtoAccount()}
	httpResp, doErr := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: 0,
		Ephemeral: true,
		ProxyURL:  data.info.ProxyURL,
		Method:    http.MethodPost,
		URL:       e.ep.Auth + "/oauth/token",
		Headers:   headers,
		Body:      bodyBytes,
	})
	if doErr != nil {
		parseReq.TransportError = RedactRuntimeSecrets(doErr.Error(), data.info.ProxyURL, data.creds)
	} else {
		defer httpResp.Body.Close()
		respBody, rErr := readBoundedBody(httpResp.Body, maxAuxResponseBodyBytes)
		if rErr != nil {
			parseReq.TransportError = RedactRuntimeSecrets(rErr.Error(), data.info.ProxyURL, data.creds)
		} else {
			parseReq.Status = int32(httpResp.StatusCode)
			parseReq.Headers = flattenHTTPHeaders(httpResp.Header)
			parseReq.Body = respBody
		}
	}

	outcome, err := account.ParseRefreshResponse(parseReq, e.now())
	if err != nil {
		return hubcore.RefreshOutput{}, err
	}
	done := &finishedRefresh{account: parseReq.Account, old: data.creds, outcome: outcome, reason: string(in.Reason), at: e.now()}
	if outcome.Result.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_UNSPECIFIED {
		return hubcore.RefreshOutput{}, e.refreshFailure(ctx, data, parseReq, done)
	}
	creds, err := mergeCredentialsPatch(data.creds, outcome.Result.GetCredentialsPatchJson(), in.Account.ID)
	if err != nil {
		return hubcore.RefreshOutput{}, fmt.Errorf("apply refresh credentials patch: %w", err)
	}
	state := tokenStateOf(creds)
	return hubcore.RefreshOutput{
		AccessToken: state.AccessToken, NewRefreshToken: state.RefreshToken, ExpiresAt: state.ExpiresAt,
		Platform: refreshData{info: data.info, creds: creds, done: done},
	}, nil
}

func (e *Engine) refreshFailure(ctx context.Context, data refreshData, req *pluginv1.ParseRefreshResponseRequest, done *finishedRefresh) error {
	res := done.outcome.Result
	failed := &RefreshError{
		Kind:       RefreshFailureTransient,
		AccountID:  data.info.ID,
		StatusCode: int(req.GetStatus()),
		OAuthCode:  account.OAuthErrorCode(req.GetBody()),
		Message:    RedactRuntimeSecrets(res.GetErrorMessage(), data.info.ProxyURL, data.creds),
	}
	if res.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED {
		e.syncRefreshOutcome(ctx, done)
		return failed
	}
	failed.Kind = RefreshFailureAuthRejected
	return &hubcore.RefreshError{
		Kind: hubcore.RefreshAuthRejected, AccountID: failed.AccountID, StatusCode: failed.StatusCode, OAuthCode: failed.OAuthCode,
		Message: failed.Message, Err: &refusedRefresh{RefreshError: failed, done: done},
	}
}

// plainRefreshError turns an error of the coordinator into what this Hub answers with: its own *RefreshError, or the
// error the refresh failed with.
func plainRefreshError(err error) error {
	var own *RefreshError
	if errors.As(err, &own) {
		return own
	}
	var re *hubcore.RefreshError
	if !errors.As(err, &re) {
		return err
	}
	if re.Err != nil && !errors.Is(re.Err, hubcore.ErrCredentialsChanged) {
		return re.Err
	}
	kind := RefreshFailureTransient
	if re.Kind == hubcore.RefreshAuthRejected {
		kind = RefreshFailureAuthRejected
	}
	return &RefreshError{Kind: kind, AccountID: re.AccountID, StatusCode: re.StatusCode, OAuthCode: re.OAuthCode, Message: re.Message}
}
