package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"hash/fnv"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
)

// CookieJar stores the bounded per-(account, proxy_fp) ChatGPT Cloudflare and
// load-balancer affinity cookies with RFC 6265 expiry/domain/path/secure matching
// and a deterministic per-jar SipHash-2-4 serialization order.
type CookieJar struct {
	Entries     map[string]CookieEntry `json:"entries,omitempty"`
	OrderSeed   uint64                 `json:"order_seed,omitempty"`
	UpdatedAtMs int64                  `json:"updated_at_ms"`
}

// Clone returns a deep copy of CookieJar.
func (j CookieJar) Clone() CookieJar {
	out := CookieJar{
		OrderSeed:   j.OrderSeed,
		UpdatedAtMs: j.UpdatedAtMs,
	}
	if len(j.Entries) > 0 {
		out.Entries = maps.Clone(j.Entries)
	}
	return out
}

// Len returns the number of currently stored entries in the jar.
func (j CookieJar) Len() int { return len(j.Entries) }

// EnsureOrderSeed initializes OrderSeed deterministically once per jar lifecycle.
func (j *CookieJar) EnsureOrderSeed(accountID int64, proxyFP string) {
	if j.OrderSeed != 0 {
		return
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte("codex-cookie-seed:" + strconv.FormatInt(accountID, 10) + ":" + proxyFP))
	seed := h.Sum64()
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	j.OrderSeed = seed
}

// ApplySetCookies updates the jar using the default ChatGPT Responses URL context.
func (j *CookieJar) ApplySetCookies(setCookies []string, now time.Time) bool {
	return j.ApplySetCookiesFromURL(defaultCookieJarURL, setCookies, now)
}

// ApplySetCookiesFromURL updates the jar from raw Set-Cookie headers received from rawURL,
// enforcing RFC 6265 Max-Age > Expires, Domain/HostOnly, Path, Secure, and expiry pruning.
func (j *CookieJar) ApplySetCookiesFromURL(rawURL string, setCookies []string, now time.Time) bool {
	nowMs := now.UnixMilli()
	changed := j.pruneExpired(nowMs)
	if len(setCookies) == 0 {
		if changed {
			j.UpdatedAtMs = nowMs
		}
		return changed
	}
	u, ok := parseCookieContextURL(rawURL)
	if !ok {
		return changed
	}
	if j.OrderSeed == 0 {
		j.EnsureOrderSeed(0, u.Hostname())
	}

	for _, raw := range setCookies {
		if j.applyOneSetCookie(raw, u, nowMs) {
			changed = true
		}
	}
	if changed {
		j.UpdatedAtMs = nowMs
	}
	return changed
}

func (j *CookieJar) applyOneSetCookie(raw string, u *url.URL, nowMs int64) bool {
	entry, del, valid := parseAllowedSetCookieForURL(raw, u, nowMs)
	if !valid {
		return false
	}
	sKey := cookieStorageKey(entry.Name, entry.Domain, entry.Path)
	if del {
		return j.deleteCookieEntry(sKey, entry, u.Hostname())
	}
	if j.Entries == nil {
		j.Entries = make(map[string]CookieEntry)
	}
	if prev, exists := j.Entries[sKey]; exists {
		if prev == entry {
			return false
		}
		j.Entries[sKey] = entry
		return true
	}
	if len(j.Entries) >= MaxCookiesPerJar {
		victim := pickCookieEvictionVictim(j.Entries)
		if victim == "" {
			return false
		}
		delete(j.Entries, victim)
	}
	j.Entries[sKey] = entry
	return true
}

func (j *CookieJar) deleteCookieEntry(sKey string, entry CookieEntry, reqHost string) bool {
	changed := false
	if _, exists := j.Entries[sKey]; exists {
		delete(j.Entries, sKey)
		changed = true
	}
	for k, cur := range j.Entries {
		if cur.Name == entry.Name && cur.Path == entry.Path &&
			(cur.Domain == "" || domainMatches(reqHost, cur.Domain, cur.HostOnly)) {
			delete(j.Entries, k)
			changed = true
		}
	}
	return changed
}

func (j *CookieJar) pruneExpired(nowMs int64) bool {
	if len(j.Entries) == 0 || nowMs <= 0 {
		return false
	}
	changed := false
	for k, e := range j.Entries {
		if e.ExpiresAtMs > 0 && nowMs >= e.ExpiresAtMs {
			delete(j.Entries, k)
			changed = true
		}
	}
	return changed
}

func pickCookieEvictionVictim(m map[string]CookieEntry) string {
	var chlVictim, anyVictim string
	for k, e := range m {
		if strings.HasPrefix(e.Name, allowedCookiePrefix) && (chlVictim == "" || k > chlVictim) {
			chlVictim = k
		}
		if anyVictim == "" || k > anyVictim {
			anyVictim = k
		}
	}
	return cmp.Or(chlVictim, anyVictim)
}

// HeaderValue formats unexpired cookies matching the default ChatGPT Responses URL.
func (j CookieJar) HeaderValue() string { return j.MergedHeaderValue("") }

// MergedHeaderValue merges jar cookies using the default ChatGPT Responses URL.
func (j CookieJar) MergedHeaderValue(existing string) string {
	var refNow time.Time
	if j.UpdatedAtMs > 0 {
		refNow = time.UnixMilli(j.UpdatedAtMs)
	}
	return j.MergedHeaderValueForURL(defaultCookieJarURL, existing, refNow)
}

// HeaderValueForURL formats unexpired cookies matching targetURL at now.
func (j CookieJar) HeaderValueForURL(targetURL string, now time.Time) string {
	return j.MergedHeaderValueForURL(targetURL, "", now)
}

// MergedHeaderValueForURL formats all unexpired cookies matching targetURL ordered by
// deterministic per-jar SipHash-2-4 permutation BEFORE extra cookies in existing.
func (j CookieJar) MergedHeaderValueForURL(targetURL, existing string, now time.Time) string {
	ex := strings.TrimSpace(existing)
	u, ok := parseCookieContextURL(cmp.Or(strings.TrimSpace(targetURL), defaultCookieJarURL))
	if !ok {
		return ex
	}
	matched := j.selectMatchingEntries(u, now)
	if len(matched) == 0 {
		return ex
	}
	j.sortEntriesSipHash(matched)
	return formatMergedCookieHeader(matched, ex)
}

func (j CookieJar) selectMatchingEntries(u *url.URL, now time.Time) []CookieEntry {
	var nowMs int64
	if !now.IsZero() {
		nowMs = now.UnixMilli()
	}
	targetHost := strings.ToLower(u.Hostname())
	targetPath := cmp.Or(u.Path, "/")
	secureOK := isSecureOrLoopbackURL(u)

	var matched []CookieEntry
	byNameIdx := make(map[string]int, len(j.Entries))
	for _, e := range j.Entries {
		if (e.ExpiresAtMs > 0 && nowMs > 0 && nowMs >= e.ExpiresAtMs) || (e.Secure && !secureOK) {
			continue
		}
		if (e.Domain != "" && !domainMatches(targetHost, e.Domain, e.HostOnly)) ||
			!cookiePathMatches(targetPath, cmp.Or(e.Path, "/")) {
			continue
		}
		if idx, dup := byNameIdx[e.Name]; dup {
			if cookieEntryBeats(e, matched[idx]) {
				matched[idx] = e
			}
			continue
		}
		byNameIdx[e.Name] = len(matched)
		matched = append(matched, e)
	}
	return matched
}

func (j CookieJar) sortEntriesSipHash(matched []CookieEntry) {
	k0 := j.OrderSeed
	if k0 == 0 {
		k0 = uint64(j.UpdatedAtMs) ^ 0x9e3779b97f4a7c15
	}
	k1 := k0 ^ sipHashDefaultSeedXor
	slices.SortFunc(matched, func(a, b CookieEntry) int {
		if ha, hb := sipHash24(k0, k1, a.Name), sipHash24(k0, k1, b.Name); ha != hb {
			return cmp.Compare(ha, hb)
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

func formatMergedCookieHeader(matched []CookieEntry, existing string) string {
	var sb strings.Builder
	emitted := make(map[string]bool, len(matched))
	for _, e := range matched {
		if sb.Len() > 0 {
			sb.WriteString("; ")
		}
		sb.WriteString(e.Name + "=" + e.Value)
		emitted[e.Name] = true
	}
	if existing == "" {
		return sb.String()
	}
	for part := range strings.SplitSeq(existing, ";") {
		trimmed := strings.TrimSpace(part)
		k, _, hasEq := strings.Cut(trimmed, "=")
		name := strings.TrimSpace(k)
		if !hasEq || name == "" || emitted[name] {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("; ")
		}
		sb.WriteString(trimmed)
		emitted[name] = true
	}
	return sb.String()
}

// LoadCookieJar loads the per-(account, proxyFP) CookieJar from Host.KV (L1 only
// when the read fails): the other node's last response may not have reached
// this node's L1 yet.
func (m *Manager) LoadCookieJar(ctx context.Context, accountID int64, proxyFP string) CookieJar {
	k := KeyCookies(accountID, proxyFP)
	vals := m.store.GetManyWithSoftMaxAge(ctx, []string{k}, map[string]time.Duration{k: TTLCookies}, map[string]time.Duration{k: kvstore.AlwaysRevalidate})
	return m.decodeCookieJar(accountID, proxyFP, vals[k])
}

func (m *Manager) decodeCookieJar(accountID int64, proxyFP string, raw []byte) CookieJar {
	var jar CookieJar
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &jar)
	}
	if jar.OrderSeed == 0 && accountID > 0 {
		jar.EnsureOrderSeed(accountID, proxyFP)
	}
	return jar
}

// ApplyCookieUpdates updates cookies under the default ChatGPT Responses URL context.
func (m *Manager) ApplyCookieUpdates(ctx context.Context, accountID int64, proxyFP string, setCookies []string, now time.Time) {
	m.ApplyCookieUpdatesForURL(ctx, accountID, proxyFP, defaultCookieJarURL, setCookies, now)
}

// ApplyCookieUpdatesForURL atomically merges Set-Cookie headers via KV CAS and broadcasts updates.
// HTTP >= 400 / 529 status codes NEVER trigger cookie eviction unless Set-Cookie explicitly expires them.
func (m *Manager) ApplyCookieUpdatesForURL(ctx context.Context, accountID int64, proxyFP, sourceURL string, setCookies []string, now time.Time) {
	if accountID <= 0 || len(setCookies) == 0 {
		return
	}
	srcURL := cmp.Or(strings.TrimSpace(sourceURL), defaultCookieJarURL)
	k := KeyCookies(accountID, proxyFP)
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, k, TTLCookies, kvstore.CASOptions[CookieJar]{
		BroadcastEvent:  BroadcastEventCookiesUpdated,
		BroadcastAcctID: accountID,
	}, func(jar *CookieJar, _ bool) (bool, error) {
		jar.EnsureOrderSeed(accountID, proxyFP)
		return jar.ApplySetCookiesFromURL(srcURL, setCookies, now), nil
	})
}

// ApplyCookieUpdatesL1Fast updates an already-cached L1 CookieJar synchronously on stdout ingestion
// without inventing a partial L1 entry on cache miss (preserving CAS integrity).
func (m *Manager) ApplyCookieUpdatesL1Fast(accountID int64, proxyFP, sourceURL string, setCookies []string, now time.Time) {
	if accountID <= 0 || len(setCookies) == 0 {
		return
	}
	k := KeyCookies(accountID, proxyFP)
	raw, ok := m.store.PeekL1(k)
	if !ok || len(raw) == 0 {
		return
	}
	var jar CookieJar
	if json.Unmarshal(raw, &jar) != nil {
		return
	}
	jar.EnsureOrderSeed(accountID, proxyFP)
	if jar.ApplySetCookiesFromURL(cmp.Or(strings.TrimSpace(sourceURL), defaultCookieJarURL), setCookies, now) {
		if b, err := json.Marshal(jar); err == nil {
			m.store.PutL1(k, b, TTLCookies)
		}
	}
}

// CookieHeaderForAccount returns the outbound Cookie header for an account, proxyURL, and targetURL.
func (m *Manager) CookieHeaderForAccount(ctx context.Context, accountID int64, proxyURL, targetURL string) (string, error) {
	if accountID <= 0 {
		return "", nil
	}
	effURL := cmp.Or(strings.TrimSpace(targetURL), m.defaultTargetURL())
	if !IsChatGPTCookieTarget(effURL, m.chatgptHost) {
		return "", nil
	}
	proxyFP := codexprim.ProxyFingerprint(proxyURL)
	return m.LoadCookieJar(ctx, accountID, proxyFP).HeaderValueForURL(effURL, m.store.Now()), nil
}
