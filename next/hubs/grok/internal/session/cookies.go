package session

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/kvstore"
)

const (
	// sessionCookieTTL is how long a cookie without an expiry is kept.
	sessionCookieTTL  = 24 * time.Hour
	maxCookieTTL      = 30 * 24 * time.Hour
	maxCookiesPerHost = 32
	maxCookieValue    = 4096
)

// CookieScope selects the cookies of one client: the account, seen through one proxy, logged in as one user, at one
// host. Only hashes of the proxy and user are stored.
type CookieScope struct {
	AccountID int64
	ProxyURL  string
	UserID    string
	Host      string
}

func (c CookieScope) key() string {
	return cookiePrefix(c.AccountID) + hubcore.ShortSHA256Hex(c.ProxyURL, 8) + ":" + hubcore.ShortSHA256Hex(c.UserID, 8) + ":" +
		kvstore.SafeKeySegment(strings.ToLower(c.Host), 128)
}

type cookie struct {
	Value     string `json:"v"`
	ExpiresMs int64  `json:"exp"`
}

// CookieHeader returns the Cookie header for a call, or "".
func (s *Store) CookieHeader(ctx context.Context, scope CookieScope) string {
	raw, ok, _ := s.kv.Get(ctx, namespace, scope.key())
	var jar map[string]cookie
	if !ok || json.Unmarshal(raw, &jar) != nil {
		return ""
	}
	now := s.clock().UnixMilli()
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(jar)) {
		if c := jar[name]; c.ExpiresMs > now {
			parts = append(parts, name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// RecordCookies applies the Set-Cookie headers of an answer.
func (s *Store) RecordCookies(ctx context.Context, scope CookieScope, header http.Header) error {
	updates := (&http.Response{Header: header}).Cookies()
	if len(updates) == 0 {
		return nil
	}
	_, _, err := kvstore.CASUpdateJSON(ctx, s.store, scope.key(), maxCookieTTL, kvstore.CASOptions[map[string]cookie]{BackendOnly: true},
		func(jar *map[string]cookie, _ bool) (bool, error) {
			now := s.clock()
			if *jar == nil {
				*jar = map[string]cookie{}
			}
			before := maps.Clone(*jar)
			maps.DeleteFunc(*jar, func(_ string, c cookie) bool { return c.ExpiresMs <= now.UnixMilli() })
			for _, c := range updates {
				apply(*jar, c, now)
			}
			return !maps.Equal(before, *jar), nil
		})
	return err
}

func apply(jar map[string]cookie, c *http.Cookie, now time.Time) {
	ttl := sessionCookieTTL
	switch {
	case c.MaxAge != 0: // net/http reads "Max-Age<=0" as -1
		ttl = time.Duration(min(c.MaxAge, int(maxCookieTTL/time.Second))) * time.Second
	case !c.Expires.IsZero():
		ttl = c.Expires.Sub(now)
	}
	if ttl <= 0 || c.Value == "" {
		delete(jar, c.Name)
		return
	}
	_, known := jar[c.Name]
	if len(c.Value) > maxCookieValue || (!known && len(jar) >= maxCookiesPerHost) {
		return
	}
	jar[c.Name] = cookie{Value: c.Value, ExpiresMs: now.Add(min(ttl, maxCookieTTL)).UnixMilli()}
}
