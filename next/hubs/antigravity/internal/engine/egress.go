package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
)

var (
	rotatingGatewayRE = regexp.MustCompile(`(?i)(?:^|\.)(?:pr\.oxylabs\.io|brd\.superproxy\.io|zproxy\.lum-superproxy\.io|gate\.(?:smartproxy|decodo)\.com|geo\.iproyal\.com|rotating\.|proxy\.packetstream\.io|resi\.|(?:us|eu|asia|global|rotating)\.proxy302\.com)`)
	pinnedIPUserRE    = regexp.MustCompile(`(?i)(?:^|[-_])ip[-_]\d{1,3}(?:\.\d{1,3}){3}\b`)
	stickySessUserRE  = regexp.MustCompile(`(?i)(?:sessid|session)[-_]`)
	stickyCCUserRE    = regexp.MustCompile(`(?i)(?:^|[-_])(?:cc|country)[-_]`)

	idcHighRiskRE = regexp.MustCompile(`(?i)SkyQuantum|Ether\s*Web|Latitude(?:\.sh)?|Packethub|Clouvider|G-?Core|Serverius|QuadraNet|FranTech|BuyVM|Stark\s*Industries|Free\s*Cloud|DigitalOcean|Vultr|Choopa|The\s*Constant|Linode|Akamai\s*Connected|Hetzner|OVH|Contabo|M247|Datacamp|CDN77|Zenlayer|HostRoyale|Leaseweb|Psychz|Multacom|ColoCrossing|Cogent\s*(?:Cloud|Communications)|Alibaba|Tencent|Amazon|AWS|Google\s*Cloud|Microsoft\s*Corporation|Oracle|Kamatera|\bHost\b|Hosting|Datacenter|Data\s*Center|Server|VPS|Colocation`)
	ispLowRiskRE  = regexp.MustCompile(`(?i)AT&T|Comcast|Verizon|Charter|Spectrum|Cox\s*Communications|Frontier|CenturyLink|Qwest|Lumen|T-Mobile|Windstream|Optimum|Altice|Mediacom|EarthLink|Sonic|Bell\s*Canada|Telus|Rogers|Virgin\s*Media|British\s*Telecom|\bBT\b|KDDI|NTT|SoftBank|Chunghwa|Korea\s*Telecom|Singtel|StarHub`)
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

// ClassifyASNOrg categorizes an ipinfo org/ASN string into contract §2.4 enums ("isp"|"commercial"|"idc"|"unknown").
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

// EgressPeerIndex holds precomputed O(1) maps of peer /24 subnets and tainted banned-account IPs.
type EgressPeerIndex struct {
	bySubnet24  map[string][]int64
	taintedByIP map[string]string
}

// BuildEgressPeerIndex builds an O(1) lookup index across all persisted accounts in the Hub.
func BuildEgressPeerIndex(peers []AccountPeer) *EgressPeerIndex {
	idx := &EgressPeerIndex{
		bySubnet24:  make(map[string][]int64),
		taintedByIP: make(map[string]string),
	}
	for _, p := range peers {
		rep := ParseStoredEgressJSON(p.EgressJSON)
		if rep == nil || rep.IP == "" {
			continue
		}
		sub := rep.Subnet24
		if sub == "" {
			sub = IPv4Subnet24(rep.IP)
		}
		if sub != "" {
			idx.bySubnet24[sub] = append(idx.bySubnet24[sub], p.ID)
		}
		if strings.TrimSpace(p.BanCode) != "" && idx.taintedByIP[rep.IP] == "" {
			idx.taintedByIP[rep.IP] = fmt.Sprintf("#%d (%s)", p.ID, strings.TrimSpace(p.BanCode))
		}
	}
	for k := range idx.bySubnet24 {
		slices.Sort(idx.bySubnet24[k])
	}
	return idx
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
	out.Subnet24 = IPv4Subnet24(out.IP)
	out.Timezone = ResolveIANATimezone(out.Timezone, out.Country, selfID)
	out.ASNKind, out.ASNRisk, out.ASNLabel = ClassifyASNOrg(out.Org)
	out.SubnetPeers = []int64{}
	out.Warnings = []string{}
	out.TaintedBy = ""

	if idx != nil && out.Subnet24 != "" {
		for _, pid := range idx.bySubnet24[out.Subnet24] {
			if pid != selfID {
				out.SubnetPeers = append(out.SubnetPeers, pid)
			}
		}
	}
	if idx != nil && out.IP != "" {
		if tb := idx.taintedByIP[out.IP]; tb != "" && !strings.HasPrefix(tb, fmt.Sprintf("#%d ", selfID)) {
			out.TaintedBy = tb
		}
	}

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

	blocked := (settings.BlockDatacenterASN && out.ASNKind == "idc") ||
		(settings.BlockSameSubnet24 && len(out.SubnetPeers) > 0) ||
		(settings.BlockTaintedIP && out.TaintedBy != "")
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
	if rotatingGatewayRE.MatchString(host) {
		hasSticky := pinnedIPUserRE.MatchString(user) || (stickySessUserRE.MatchString(user) && stickyCCUserRE.MatchString(user))
		if !hasSticky {
			return host, true, fmt.Sprintf("Rotating proxy gateway %s lacks sticky session (cc + sessid) / 动态轮换网关 %s 未绑定国家与粘性会话", host, host)
		}
	}
	return host, false, ""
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

// CheckProxyEgress performs a live egress probe against settings.EgressCheckURL through transport.Pool.
func (e *Engine) CheckProxyEgress(ctx context.Context, accountID int64, proxyURL string, peers []AccountPeer) (*EgressReport, error) {
	settings := e.Settings()
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	resp, err := e.transport.Do(probeCtx, transport.Request{
		AccountID:    accountID,
		ProxyURL:     proxyURL,
		RequireProxy: settings.RequireProxy,
		Profile:      settings.UTLSProfile,
		PreferHTTP2:  settings.UTLSHTTP2,
		Method:       http.MethodGet,
		URL:          settings.EgressCheckURL,
		Headers: map[string]string{
			"Accept":     "application/json",
			"User-Agent": "curl/8.5.0",
		},
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("egress check HTTP %d / 出口体检返回 HTTP %d", resp.StatusCode, resp.StatusCode)
	}
	var payload struct {
		IP       string `json:"ip"`
		Country  string `json:"country"`
		Region   string `json:"region"`
		City     string `json:"city"`
		Timezone string `json:"timezone"`
		Org      string `json:"org"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || strings.TrimSpace(payload.IP) == "" {
		return nil, fmt.Errorf("egress endpoint returned invalid IP JSON / 出口检测服务未返回有效 IP")
	}
	idx := BuildEgressPeerIndex(peers)
	evaluated := EvaluateEgressReport(EgressReport{
		IP:        strings.TrimSpace(payload.IP),
		Country:   strings.ToUpper(strings.TrimSpace(payload.Country)),
		Region:    strings.TrimSpace(payload.Region),
		City:      strings.TrimSpace(payload.City),
		Timezone:  strings.TrimSpace(payload.Timezone),
		Org:       strings.TrimSpace(payload.Org),
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}, proxyURL, accountID, idx, settings)
	return &evaluated, nil
}
