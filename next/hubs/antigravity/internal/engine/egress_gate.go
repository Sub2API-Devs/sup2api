package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func egressRefusal(retryAfterSec int, message string) *hubcore.HubError {
	return &hubcore.HubError{
		HTTPStatus:    http.StatusBadGateway,
		RetryAfterSec: retryAfterSec,
		Type:          hubcore.TypeUpstream,
		Code:          hubcore.CodeProxyError,
		Message:       message,
	}
}

// checkRequiredProxy refuses to go on without a proxy under require_proxy, which would expose the Hub's own address.
func checkRequiredProxy(proxyURL string, settings HubSettings) *hubcore.HubError {
	if !settings.RequireProxy || strings.TrimSpace(proxyURL) != "" {
		return nil
	}
	return egressRefusal(120, "Account proxy is required by hub policy / 防封策略要求账号配置独立代理")
}

// checkEgressPolicy applies the block_* settings to what is known about the account's exit. The answer makes the
// caller use another account; it is no verdict on this one.
func checkEgressPolicy(acc AccountRecord, settings HubSettings, idx *EgressPeerIndex) *hubcore.HubError {
	if !settings.BlockSharedEgress && !settings.BlockTaintedIP && !settings.BlockDatacenterASN && !settings.BlockSameSubnet24 {
		return nil
	}
	var rep EgressReport
	if stored := ParseStoredEgressJSON(acc.EgressJSON); stored != nil {
		rep = *stored
	}
	proxyFP := StaticProxyFingerprint(acc.ProxyURL)
	if settings.BlockSharedEgress {
		if ids := idx.sharedWith(rep.IP, proxyFP, acc.ID); len(ids) > 0 {
			return egressRefusal(300, fmt.Sprintf("Exit IP or proxy is shared with account %s / 出口 IP 或代理与账号 %s 共用，已按策略拦截", formatAccountIDs(ids), formatAccountIDs(ids)))
		}
	}
	if settings.BlockTaintedIP {
		if by := idx.taintedBy(rep.IP, proxyFP, acc.ID); by != "" {
			return egressRefusal(600, fmt.Sprintf("Exit was used by banned account %s / 出口曾被已封禁账号 %s 使用，已按策略拦截", by, by))
		}
	}
	if settings.BlockDatacenterASN && isDatacenterExit(rep) {
		return egressRefusal(600, "Exit belongs to a datacenter network / 出口属于数据中心机房网段，已按策略拦截")
	}
	if settings.BlockSameSubnet24 {
		proxyHost, _, _ := inspectPlainProxyURL(acc.ProxyURL)
		subnet := cmp.Or(IPv4Subnet24(rep.IP), rep.Subnet24, IPv4Subnet24(proxyHost))
		if ids := idx.subnetPeers(subnet, acc.ID); len(ids) > 0 {
			return egressRefusal(300, fmt.Sprintf("Exit shares subnet %s with account %s / 出口与账号 %s 处于同一 /24 网段 %s，已按策略拦截", subnet, formatAccountIDs(ids), formatAccountIDs(ids), subnet))
		}
	}
	return nil
}

// isDatacenterExit judges by the recorded network name, so that a longer word list also covers earlier checks.
func isDatacenterExit(rep EgressReport) bool {
	kind, _, _ := ClassifyASNOrg(rep.Org)
	return rep.ASNKind == "idc" || kind == "idc"
}

// CheckAccountEgress tests the account's proxy and stores the report. What an earlier report knows about the exit, and
// this one cannot find out, is kept: the policies and the time zone go by it.
func (e *Engine) CheckAccountEgress(ctx context.Context, acc AccountRecord) (*EgressReport, error) {
	rep, err := e.CheckProxyEgress(ctx, acc.ID, acc.ProxyURL)
	if err != nil {
		return nil, err
	}
	if known := ParseStoredEgressJSON(acc.EgressJSON); known != nil && known.IP != "" {
		known.CheckedAt = rep.CheckedAt
		*rep = EvaluateEgressReport(*known, acc.ProxyURL, acc.ID, e.Peers(ctx).Egress, e.Settings())
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	defer e.InvalidatePeerCache()
	if !e.whileCurrent(acc, func() { err = e.accounts.SaveAccountEgress(ctx, acc.ID, string(raw)) }) {
		return nil, e.toHubError(staleAccountError(acc.ID), "")
	}
	return rep, err
}

// CheckProxyBinding decides whether accountID (0 for a new account) may get proxyURL, by what is known without a
// connection. A refusal is a 4xx: it is about the request, and a 5xx would make the plugin's event queue send the same
// change over and over.
func (e *Engine) CheckProxyBinding(ctx context.Context, accountID int64, proxyURL string) error {
	if err := e.checkSharedProxy(ctx, accountID, proxyURL); err != nil {
		return err
	}
	if strings.TrimSpace(proxyURL) == "" {
		return nil
	}
	rep := BuildStaticEgressReport(proxyURL, accountID, e.Peers(ctx).Egress, e.Settings())
	if rep.Verdict != "blocked" {
		return nil
	}
	return &hubcore.HubError{
		HTTPStatus: http.StatusConflict,
		Type:       hubcore.TypeInvalidRequest,
		Code:       "proxy_egress_blocked",
		Message:    strings.Join(rep.Warnings, "; "),
	}
}

// checkSharedProxy refuses a proxy that accounts other than accountID use, under block_shared_egress.
func (e *Engine) checkSharedProxy(ctx context.Context, accountID int64, proxyURL string) error {
	if !e.Settings().BlockSharedEgress {
		return nil
	}
	if ids := e.Peers(ctx).Egress.sharedWith("", StaticProxyFingerprint(proxyURL), accountID); len(ids) > 0 {
		return proxySharedError(ids)
	}
	return nil
}

func proxySharedError(ids []int64) error {
	return &hubcore.HubError{
		HTTPStatus: http.StatusConflict,
		Type:       hubcore.TypeInvalidRequest,
		Code:       "proxy_shared",
		Message:    fmt.Sprintf("Proxy is already used by account %s / 该代理已被账号 %s 使用，共享出口拦截已开启", formatAccountIDs(ids), formatAccountIDs(ids)),
	}
}
