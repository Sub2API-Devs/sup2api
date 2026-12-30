package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

var (
	rotatingGatewayRE = regexp.MustCompile(`(?i)(?:^|\.)(?:pr\.oxylabs\.io|brd\.superproxy\.io|zproxy\.lum-superproxy\.io|gate\.(?:smartproxy|decodo)\.com|geo\.iproyal\.com|rotating\.|proxy\.packetstream\.io|resi\.|(?:us|eu|asia|global|rotating)\.proxy302\.com)`)
	pinnedIPUserRE    = regexp.MustCompile(`(?i)(?:^|[-_])ip[-_]\d{1,3}(?:\.\d{1,3}){3}\b`)
	stickySessUserRE  = regexp.MustCompile(`(?i)(?:sessid|session)[-_]`)
	stickyCCUserRE    = regexp.MustCompile(`(?i)(?:^|[-_])(?:cc|country)[-_]`)

	idcHighRiskRE = regexp.MustCompile(`(?i)SkyQuantum|Ether\s*Web|Latitude(?:\.sh)?|Packethub|Clouvider|G-?Core|Serverius|QuadraNet|FranTech|BuyVM|Stark\s*Industries|Free\s*Cloud|DigitalOcean|Vultr|Choopa|The\s*Constant|Linode|Akamai\s*Connected|Hetzner|OVH|Contabo|M247|Datacamp|CDN77|Zenlayer|HostRoyale|Leaseweb|Psychz|Multacom|ColoCrossing|\bCogent\b|\bGTT\b|Level\s*3|\bNTT\s*(?:America|Communications|Global|Ltd|PC)|Hurricane\s*Electric|Cloudflare|Fastly|Alibaba|Tencent|Amazon|AWS|Google\s*Cloud|Microsoft\s*Corporation|Oracle|Kamatera|\bHost\b|Hosting|Datacenter|Data\s*Center|Server|VPS|Colocation`)
	ispLowRiskRE  = regexp.MustCompile(`(?i)AT&T|Comcast|Verizon|Charter|Spectrum|Cox\s*Communications|Frontier|CenturyLink|Qwest|Lumen|T-Mobile|Windstream|Optimum|Altice|Mediacom|EarthLink|Sonic|Bell\s*Canada|Telus|Rogers|Virgin\s*Media|British\s*Telecom|\bBT\b|KDDI|\bNTT\s*(?:DOCOMO|East|West)|\bOCN\b|SoftBank|Chunghwa|Korea\s*Telecom|Singtel|StarHub`)
)

// IPv4Subnet24 extracts the /24 CIDR block of an IPv4 literal (e.g. "198.51.100.25" -> "198.51.100.0/24").
func IPv4Subnet24(rawIP string) string {
	ip := net.ParseIP(strings.TrimSpace(rawIP))
	if ip == nil {
		return ""
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d.0/24", ip4[0], ip4[1], ip4[2])
}

// ClassifyASNOrg categorizes a network owner (org or ASN name) into contract §2.4 enums ("isp"|"commercial"|"idc"|"unknown").
func ClassifyASNOrg(org string) (kind, risk, label string) {
	s := strings.TrimSpace(org)
	if s == "" {
		return "unknown", "medium", "Unknown ASN / 未检测 ASN"
	}
	if idcHighRiskRE.MatchString(s) {
		return "idc", "high", "Datacenter ASN / 高危数据中心机房段"
	}
	if ispLowRiskRE.MatchString(s) {
		return "isp", "low", "Residential ISP / 原生住宅宽带"
	}
	return "commercial", "medium", "Commercial Network / 普通商业网络"
}

// ParseStoredEgressJSON decodes persisted accounts.egress_json; returns nil when never checked.
func ParseStoredEgressJSON(raw string) *EgressReport {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	var rep EgressReport
	if json.Unmarshal([]byte(trimmed), &rep) != nil {
		return nil
	}
	if rep.IP == "" && rep.CheckedAt == "" {
		return nil
	}
	if rep.SubnetPeers == nil {
		rep.SubnetPeers = []int64{}
	}
	if rep.Warnings == nil {
		rep.Warnings = []string{}
	}
	return &rep
}

// EvaluateEgressReport computes subnet_peers, tainted_by, ASN risk, rotating proxy warnings, and verdict.
func EvaluateEgressReport(base EgressReport, proxyURL string, selfID int64, idx *EgressPeerIndex, settings HubSettings) EgressReport {
	out := base
	out.IP = strings.TrimSpace(out.IP)
	out.Subnet24 = cmp.Or(IPv4Subnet24(out.IP), out.Subnet24)
	out.Timezone = ResolveIANATimezone(out.Timezone, out.Country, selfID)
	out.ASNKind, out.ASNRisk, out.ASNLabel = ClassifyASNOrg(out.Org)
	out.SubnetPeers = []int64{}
	out.Warnings = []string{}
	out.TaintedBy = ""

	out.SubnetPeers = append(out.SubnetPeers, idx.subnetPeers(out.Subnet24, selfID)...)
	proxyFP := idx.proxyFPOf(selfID, proxyURL)
	out.TaintedBy = idx.taintedBy(out.IP, proxyFP, selfID)
	sharedWith := idx.sharedWith(out.IP, proxyFP, selfID)

	if strings.TrimSpace(proxyURL) != "" {
		host, isRot, rotWarn := inspectPlainProxyURL(proxyURL)
		out.ProxyHost = host
		out.ProxyRotating = isRot
		out.ProxyHostWarnings = nil
		if rotWarn != "" {
			out.ProxyHostWarnings = []string{rotWarn}
		}
	}
	isRotating := out.ProxyRotating
	out.Warnings = append(out.Warnings, out.ProxyHostWarnings...)
	if hrWarn := inspectHighRiskProxyHost(out.ProxyHost, settings.HighRiskProxyHosts); hrWarn != "" && !slices.Contains(out.Warnings, hrWarn) {
		out.Warnings = append(out.Warnings, hrWarn)
	}
	if isRotating && (out.ASNKind == "unknown" || out.Org == "") {
		out.ASNKind = "rotating"
		out.ASNRisk = "high"
		out.ASNLabel = "Rotating Proxy Gateway / 动态轮换代理网关"
	}
	if out.ASNKind == "idc" {
		out.Warnings = append(out.Warnings, "Datacenter ASN detected; residential ISP proxy recommended / 检测到机房 ASN，建议更换原生住宅代理")
	}
	if len(out.SubnetPeers) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("Shares /24 subnet %s with %d account(s) / 与 %d 个账号共享同一 /24 子网 %s", out.Subnet24, len(out.SubnetPeers), len(out.SubnetPeers), out.Subnet24))
	}
	if out.TaintedBy != "" {
		out.Warnings = append(out.Warnings, "Egress IP previously used by banned account "+out.TaintedBy+" / 出口 IP 曾被已封禁账号 "+out.TaintedBy+" 使用")
	}
	if len(sharedWith) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("Shares its exit IP or proxy with %s / 与账号 %s 共用同一出口 IP 或代理", formatAccountIDs(sharedWith), formatAccountIDs(sharedWith)))
	}

	blocked := (settings.BlockDatacenterASN && out.ASNKind == "idc") ||
		(settings.BlockSameSubnet24 && len(out.SubnetPeers) > 0) ||
		(settings.BlockTaintedIP && out.TaintedBy != "") ||
		(settings.BlockSharedEgress && len(sharedWith) > 0)
	if blocked {
		out.Verdict = "blocked"
	} else if out.ASNKind == "idc" || out.ASNKind == "rotating" || isRotating || len(out.SubnetPeers) > 0 || out.TaintedBy != "" || len(out.Warnings) > 0 {
		out.Verdict = "warn"
	} else {
		out.Verdict = "clean"
	}
	return out
}

func inspectPlainProxyURL(proxyURL string) (host string, isRotating bool, rotatingWarning string) {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return "", false, ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return "", false, ""
	}
	host = strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	user := ""
	if u.User != nil {
		user = u.User.Username()
	}
	if rotatingGatewayRE.MatchString(host) && !hasStickySession(user) {
		return host, true, fmt.Sprintf("Rotating proxy gateway %s lacks sticky session (cc + sessid) / 动态轮换网关 %s 未绑定国家与粘性会话", host, host)
	}
	return host, false, ""
}

func hasStickySession(proxyUser string) bool {
	return pinnedIPUserRE.MatchString(proxyUser) || (stickySessUserRE.MatchString(proxyUser) && stickyCCUserRE.MatchString(proxyUser))
}

func inspectHighRiskProxyHost(host string, highRiskHosts []string) string {
	if host == "" {
		return ""
	}
	for _, hr := range highRiskHosts {
		if host == hr || strings.HasSuffix(host, "."+hr) {
			return fmt.Sprintf("Proxy host %s is on the high-risk proxy list / 代理域名 %s 命中高危代理商名单", host, host)
		}
	}
	return ""
}

// BuildStaticEgressReport judges a proxy by what is known without any connection: its host, its credentials and the
// other accounts. A host that is an IPv4 address tells the exit's /24, but not the exit itself: one gateway address
// serves many sticky sessions.
func BuildStaticEgressReport(proxyURL string, accountID int64, idx *EgressPeerIndex, settings HubSettings) EgressReport {
	base := EgressReport{CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	host, _, _ := inspectPlainProxyURL(proxyURL)
	base.Subnet24 = IPv4Subnet24(host)
	return EvaluateEgressReport(base, proxyURL, accountID, idx, settings)
}

// CheckProxyEgress sends agy through proxyURL to Google and judges the proxy statically. Without a proxy there is
// nothing to test, only require_proxy to respect.
func (e *Engine) CheckProxyEgress(ctx context.Context, accountID int64, proxyURL string) (*EgressReport, error) {
	settings := e.Settings()
	if strings.TrimSpace(proxyURL) == "" {
		if err := checkRequiredProxy(proxyURL, settings); err != nil {
			return nil, err
		}
		rep := BuildStaticEgressReport("", accountID, e.Peers(ctx).Egress, settings)
		return &rep, nil
	}
	res, err := e.TestProxy(ctx, accountID, proxyURL)
	if err != nil {
		return nil, err
	}
	return &res.Egress, nil
}

// ProxyTestResult is the payload of POST /api/v1/proxies/test.
type ProxyTestResult struct {
	OK         bool         `json:"ok"`
	Status     string       `json:"status"`
	StatusCode int          `json:"status_code"`
	LatencyMs  int64        `json:"latency_ms"`
	TargetURL  string       `json:"target_url"`
	Message    string       `json:"message"`
	Egress     EgressReport `json:"egress"`
}

// TestProxy sends agy through proxyURL, or through the account's own proxy when that is empty, to Google.
func (e *Engine) TestProxy(ctx context.Context, accountID int64, proxyURL string) (*ProxyTestResult, error) {
	proxyURL, err := e.resolveOnboardingProxy(ctx, accountID, strings.TrimSpace(proxyURL), false)
	if err != nil {
		return nil, err
	}
	if proxyURL == "" {
		return nil, invalidRequest("proxy_url is required / 请填写代理地址")
	}
	if err := e.checkBridge(); err != nil {
		return nil, err
	}
	settings := e.Settings()
	latency, err := e.acpPool.TestProxy(ctx, settings.AgyBin, proxyURL)
	if err != nil {
		return nil, e.proxyTestError(ctx, err, proxyURL)
	}
	return &ProxyTestResult{
		OK: true, Status: "ok", StatusCode: http.StatusOK, LatencyMs: latency, TargetURL: acp.ProxyTestTarget,
		Message: fmt.Sprintf("agy reached Google through the proxy in %d ms / agy 已经由代理连通 Google，耗时 %d 毫秒", latency, latency),
		Egress:  BuildStaticEgressReport(proxyURL, accountID, e.Peers(ctx).Egress, settings),
	}, nil
}

func (e *Engine) proxyTestError(ctx context.Context, err error, proxyURL string) *hubcore.HubError {
	if he := abandonedCall(ctx, err); he != nil {
		return he
	}
	he := egressRefusal(0, e.Redact(err.Error(), proxyURL))
	var ae *acp.ACPError
	if errors.As(err, &ae) {
		he.Message = e.Redact(ae.Message, proxyURL)
		if ae.Status == http.StatusForbidden {
			he.HTTPStatus, he.Code = http.StatusForbidden, strings.ToLower(ae.ReasonCode)
		}
	}
	return he
}
