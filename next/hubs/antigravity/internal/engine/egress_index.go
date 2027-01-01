package engine

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// taintMark is one banned account that used an exit.
type taintMark struct {
	accountID int64
	banCode   string
}

// EgressPeerIndex finds the accounts sharing an exit IP, static proxy or /24, and the banned ones that used an exit.
type EgressPeerIndex struct {
	bySubnet24  map[string][]int64
	byIP        map[string][]int64
	byProxyFP   map[string][]int64
	proxyFPs    map[int64]string
	taintedIP   map[string][]taintMark
	taintedByFP map[string][]taintMark
}

// BuildEgressPeerIndex builds an O(1) lookup index over all accounts and the remembered exits of banned ones.
func BuildEgressPeerIndex(peers []AccountPeer, tainted ...TaintedEgress) *EgressPeerIndex {
	idx := &EgressPeerIndex{
		bySubnet24:  make(map[string][]int64),
		byIP:        make(map[string][]int64),
		byProxyFP:   make(map[string][]int64),
		proxyFPs:    make(map[int64]string),
		taintedIP:   make(map[string][]taintMark),
		taintedByFP: make(map[string][]taintMark),
	}
	for _, p := range peers {
		idx.addPeer(p)
	}
	for _, t := range tainted {
		idx.addTaint(t.IP, t.ProxyFP, taintMark{accountID: t.SourceAccountID, banCode: strings.TrimSpace(t.BanCode)})
	}
	for _, ids := range idx.bySubnet24 {
		slices.Sort(ids)
	}
	return idx
}

func (idx *EgressPeerIndex) addPeer(p AccountPeer) {
	ip, sub := "", ""
	if rep := ParseStoredEgressJSON(p.EgressJSON); rep != nil {
		ip = rep.IP
		sub = cmp.Or(rep.Subnet24, IPv4Subnet24(ip))
	}
	if sub = cmp.Or(sub, IPv4Subnet24(proxyFPHost(p.ProxyFP))); sub != "" {
		idx.bySubnet24[sub] = append(idx.bySubnet24[sub], p.ID)
	}
	if ip != "" {
		idx.byIP[ip] = append(idx.byIP[ip], p.ID)
	}
	if p.ProxyFP != "" {
		idx.byProxyFP[p.ProxyFP] = append(idx.byProxyFP[p.ProxyFP], p.ID)
		idx.proxyFPs[p.ID] = p.ProxyFP
	}
	if ban := strings.TrimSpace(p.BanCode); ban != "" {
		idx.addTaint(ip, p.ProxyFP, taintMark{accountID: p.ID, banCode: ban})
	}
}

func proxyFPHost(proxyFP string) string {
	hostPort, _, _ := strings.Cut(proxyFP, "#")
	if i := strings.LastIndexByte(hostPort, ':'); i > 0 {
		return hostPort[:i]
	}
	return ""
}

func (idx *EgressPeerIndex) addTaint(ip, proxyFP string, mark taintMark) {
	if ip != "" {
		idx.taintedIP[ip] = append(idx.taintedIP[ip], mark)
	}
	if proxyFP != "" {
		idx.taintedByFP[proxyFP] = append(idx.taintedByFP[proxyFP], mark)
	}
}

// proxyFPOf returns the fingerprint of proxyURL or, without one, that of the account's stored proxy.
func (idx *EgressPeerIndex) proxyFPOf(accountID int64, proxyURL string) string {
	if strings.TrimSpace(proxyURL) != "" || idx == nil {
		return StaticProxyFingerprint(proxyURL)
	}
	return idx.proxyFPs[accountID]
}

func (idx *EgressPeerIndex) subnetPeers(subnet24 string, selfID int64) []int64 {
	if idx == nil || subnet24 == "" {
		return nil
	}
	return othersThan(selfID, idx.bySubnet24[subnet24])
}

// sharedWith returns the other accounts using the same exit IP or static proxy.
func (idx *EgressPeerIndex) sharedWith(ip, proxyFP string, selfID int64) []int64 {
	if idx == nil {
		return nil
	}
	var ids []int64
	if ip != "" {
		ids = append(ids, idx.byIP[ip]...)
	}
	if proxyFP != "" {
		ids = append(ids, idx.byProxyFP[proxyFP]...)
	}
	slices.Sort(ids)
	return othersThan(selfID, slices.Compact(ids))
}

// taintedBy names a banned account other than selfID that used the exit, or returns "".
func (idx *EgressPeerIndex) taintedBy(ip, proxyFP string, selfID int64) string {
	if idx == nil {
		return ""
	}
	for _, marks := range [][]taintMark{idx.taintedIP[ip], idx.taintedByFP[proxyFP]} {
		for _, m := range marks {
			if m.accountID != selfID {
				return fmt.Sprintf("#%d (%s)", m.accountID, m.banCode)
			}
		}
	}
	return ""
}

func othersThan(selfID int64, ids []int64) []int64 {
	var out []int64
	for _, id := range ids {
		if id != selfID {
			out = append(out, id)
		}
	}
	return out
}

// StaticProxyFingerprint identifies a proxy that always leaves through the same exit, as "host:port#hash" with a hash
// of the credentials: a sticky session of a shared gateway is told apart by its user name. It is empty without a proxy
// and for a gateway that rotates the exit.
func StaticProxyFingerprint(proxyURL string) string {
	trimmed := strings.TrimSpace(proxyURL)
	u, err := url.Parse(trimmed)
	if trimmed == "" || err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	auth := "noauth"
	if u.User != nil {
		if rotatingGatewayRE.MatchString(host) && !hasStickySession(u.User.Username()) {
			return ""
		}
		pass, _ := u.User.Password()
		sum := sha256.Sum256([]byte(u.User.Username() + ":" + pass))
		auth = hex.EncodeToString(sum[:])[:12]
	} else if rotatingGatewayRE.MatchString(host) {
		return ""
	}
	return host + ":" + cmp.Or(u.Port(), defaultProxyPort(u.Scheme)) + "#" + auth
}

func defaultProxyPort(scheme string) string {
	switch strings.ToLower(scheme) {
	case "https":
		return "443"
	case "socks5", "socks5h":
		return "1080"
	default:
		return "80"
	}
}
