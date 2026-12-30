package engine

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

type localHostClient struct {
	pluginv1.HostServiceClient
	host *LocalHost
}

func (c *localHostClient) SendAccountRequest(
	ctx context.Context,
	in *pluginv1.SendAccountRequestRequest,
	_ ...grpc.CallOption,
) (*pluginv1.ExecutionHTTPResponse, error) {
	if c.host == nil || c.host.bridge == nil {
		return &pluginv1.ExecutionHTTPResponse{TransportError: "bridge client not ready"}, nil
	}
	accountID := in.GetAccountId()
	proxyURL, err := c.resolveAccountProxyURL(ctx, accountID)
	if err != nil {
		return nil, err
	}

	if c.host.directForbidden(proxyURL) {
		return &pluginv1.ExecutionHTTPResponse{TransportError: proxyRequiredMessage}, nil
	}

	headers := cloneStringMap(in.GetHeaders())
	reboundObs := rebindToLiveProxy(headers, accountProxyFP(proxyURL))
	authHeader := lookupHeaderCI(headers, "authorization")
	usedBearer := extractBearerToken(headers)
	resp, err := c.dispatchAccountHTTP(ctx, accountID, proxyURL, in.GetMethod(), in.GetUrl(), headers, in.GetBody())
	if err != nil {
		return &pluginv1.ExecutionHTTPResponse{
			TransportError: RedactRuntimeSecrets(err.Error(), proxyURL, AccountCredentials{}, authHeader, usedBearer),
		}, nil
	}
	if resp.GetStatus() == http.StatusUnauthorized && accountID > 0 && c.host.refreshOn401 != nil && usedBearer != "" {
		resp = c.retrySendAfter401(ctx, accountID, proxyURL, usedBearer, in, headers, resp)
	}
	setReboundObs(resp, reboundObs)
	return resp, nil
}

// setReboundObs tells the sender which observation context replaced the one of its request. The header is internal, so
// a value from the upstream is dropped.
func setReboundObs(resp *pluginv1.ExecutionHTTPResponse, obs string) {
	delete(resp.GetHeaders(), simstate.ObsHeaderName)
	if obs == "" {
		return
	}
	if resp.Headers == nil {
		resp.Headers = make(map[string]string, 1)
	}
	resp.Headers[simstate.ObsHeaderName] = obs
}

func (c *localHostClient) resolveAccountProxyURL(ctx context.Context, accountID int64) (string, error) {
	if accountID <= 0 || c.host.accounts == nil {
		return "", nil
	}
	info, err := c.host.accounts.GetAccount(ctx, accountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return "", status.Error(codes.NotFound, "account not found")
		}
		return "", err
	}
	return info.ProxyURL, nil
}

func (c *localHostClient) retrySendAfter401(
	ctx context.Context,
	accountID int64,
	proxyURL, usedBearer string,
	in *pluginv1.SendAccountRequestRequest,
	headers map[string]string,
	firstResp *pluginv1.ExecutionHTTPResponse,
) *pluginv1.ExecutionHTTPResponse {
	freshCreds, rErr := c.host.refreshOn401(ctx, accountID, usedBearer)
	if rErr != nil || freshCreds == nil || freshCreds.AccessToken == "" || freshCreds.AccessToken == usedBearer {
		return firstResp
	}
	setBearerToken(headers, freshCreds.AccessToken)
	authHeader := lookupHeaderCI(headers, "authorization")
	retryResp, retryErr := c.dispatchAccountHTTP(ctx, accountID, proxyURL, in.GetMethod(), in.GetUrl(), headers, in.GetBody())
	if retryErr != nil {
		return &pluginv1.ExecutionHTTPResponse{
			TransportError: RedactRuntimeSecrets(retryErr.Error(), proxyURL, *freshCreds, authHeader, usedBearer),
		}
	}
	return retryResp
}

func (c *localHostClient) dispatchAccountHTTP(
	ctx context.Context,
	accountID int64,
	proxyURL, method, targetURL string,
	headers map[string]string,
	body []byte,
) (*pluginv1.ExecutionHTTPResponse, error) {
	httpResp, err := c.host.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: accountID,
		ProxyURL:  proxyURL,
		Method:    method,
		URL:       targetURL,
		Headers:   headers,
		Body:      body,
	})
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()
	respBody, err := readBoundedBody(httpResp.Body, maxAuxResponseBodyBytes)
	if err != nil {
		return nil, err
	}
	return &pluginv1.ExecutionHTTPResponse{
		Status:  int32(httpResp.StatusCode),
		Headers: flattenHTTPHeaders(httpResp.Header),
		Body:    respBody,
	}, nil
}

func (c *localHostClient) RefreshAccountQuota(
	ctx context.Context,
	in *pluginv1.RefreshAccountQuotaRequest,
	_ ...grpc.CallOption,
) (*pluginv1.RefreshAccountQuotaResponse, error) {
	if c.host == nil || c.host.refreshQuota == nil {
		return &pluginv1.RefreshAccountQuotaResponse{}, nil
	}
	if err := c.host.refreshQuota(ctx, in.GetAccountId()); err != nil {
		return &pluginv1.RefreshAccountQuotaResponse{Error: RedactText(err.Error())}, nil
	}
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func (c *localHostClient) SetAccountAutomaticState(
	ctx context.Context,
	in *pluginv1.SetAccountAutomaticStateRequest,
	_ ...grpc.CallOption,
) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	if c.host == nil || in.GetAccountId() <= 0 || in.GetState().GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR {
		return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
	}
	snap := QuotaSnapshotUpdate{ObservedAt: c.host.clock(), ClearAutoLimitReason: true}
	if c.host.enqueueQuota != nil {
		c.host.enqueueQuota(in.GetAccountId(), snap)
	} else if c.host.accounts != nil {
		_ = c.host.accounts.UpdateQuotaSnapshot(ctx, in.GetAccountId(), snap)
	}
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

func lookupHeaderCI(headers map[string]string, name string) string {
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), name) {
			return v
		}
	}
	return ""
}

func extractBearerToken(headers map[string]string) string {
	for k, v := range headers {
		if !strings.EqualFold(strings.TrimSpace(k), "authorization") {
			continue
		}
		trimmed := strings.TrimSpace(v)
		if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "Bearer ") {
			return strings.TrimSpace(trimmed[7:])
		}
	}
	return ""
}

func setBearerToken(headers map[string]string, token string) {
	for k := range headers {
		if strings.EqualFold(strings.TrimSpace(k), "authorization") {
			headers[k] = "Bearer " + token
			return
		}
	}
	headers["authorization"] = "Bearer " + token
}

func flattenHTTPHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vals := range h {
		lower := strings.ToLower(k)
		if lower == "set-cookie" {
			out[lower] = strings.Join(vals, "\n")
		} else if len(vals) > 0 {
			out[lower] = vals[0]
		}
	}
	return out
}
