package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestPersistedSettingsOnStart(t *testing.T) {
	newEngine := func() *Engine {
		pool := acp.NewPool(acp.PoolConfig{StateDir: t.TempDir()})
		t.Cleanup(func() { _ = pool.Close(context.Background()) })
		return &Engine{settings: DefaultSettings("/opt/agy"), acpPool: pool}
	}

	e := newEngine()
	if err := e.LoadPersistedSettings([]byte(`{"agy_bin":"/old/agy","require_proxy":true,"upstream_base_url":"https://cloudcode-pa.googleapis.com","upstream_engine":"utls","gzip_request_min_bytes":-5}`)); err != nil {
		t.Fatal(err)
	}
	if s := e.Settings(); s.AgyBin != "/opt/agy" || !s.RequireProxy {
		t.Fatalf("settings = %+v", s)
	}
	e = newEngine()
	if err := e.LoadPersistedSettings(nil); err != nil || e.Settings().RequireProxy || e.Settings().AgyBin != "/opt/agy" {
		t.Fatalf("without a document: %v, %+v", err, e.Settings())
	}
	for _, bad := range []string{`{"require_proxy":`, `[]`, `{"session_recycle_turns":1}`} {
		if err := newEngine().LoadPersistedSettings([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for raw, ok := range map[string]bool{`{"agy_bin":""}`: true, `{"agy_bin":"/opt/agy"}`: true, `{"agy_bin":"/bin/sh"}`: false} {
		if err := newEngine().UpdateSettings([]byte(raw)); (err == nil) != ok {
			t.Errorf("UpdateSettings(%s) = %v", raw, err)
		}
	}
}

func TestAbandonedCall(t *testing.T) {
	live := context.Background()
	canceled, cancel := context.WithCancel(live)
	cancel()
	expired, cancelExpired := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer cancelExpired()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want int
	}{
		"client gone":          {canceled, context.Canceled, 499},
		"write failed":         {live, fmt.Errorf("stream: %w", &clientWriteError{err: errors.New("broken pipe")}), 499},
		"out of time":          {expired, context.DeadlineExceeded, http.StatusGatewayTimeout},
		"upstream's own fault": {live, context.DeadlineExceeded, 0},
	} {
		got := 0
		if he := abandonedCall(tc.ctx, tc.err); he != nil {
			got = he.HTTPStatus
		}
		if got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestParseCallbackCodeAndState(t *testing.T) {
	for name, tc := range map[string]struct {
		raw       string
		wantCode  string
		wantState string
		errCode   string
	}{
		"empty":                  {raw: "", errCode: "invalid_request"},
		"only quotes":            {raw: "  \"<>`  ", errCode: "invalid_request"},
		"standard url":           {raw: "http://localhost:51234/?code=4/0Abc&state=xyz", wantCode: "4/0Abc", wantState: "xyz"},
		"double-quoted url":      {raw: ` "http://localhost:51234/?code=4/0Abc&state=xyz" `, wantCode: "4/0Abc", wantState: "xyz"},
		"single-quoted html amp": {raw: "'http://localhost:51234/?code=4/0Abc&amp;state=xyz'", wantCode: "4/0Abc", wantState: "xyz"},
		"angle-bracketed":        {raw: "<http://localhost:51234/?code=4%2F0Abc&amp;state=xyz>", wantCode: "4/0Abc", wantState: "xyz"},
		"backtick fragment":      {raw: "`http://localhost:51234/oauth-callback#code=4/0Abc&state=xyz`", wantCode: "4/0Abc", wantState: "xyz"},
		"bare fragment":          {raw: "#code=4/0Abc&amp;state=xyz", wantCode: "4/0Abc", wantState: "xyz"},
		"bare query":             {raw: "code=4/0Abc&scope=email&state=xyz", wantCode: "4/0Abc", wantState: "xyz"},
		"access denied query":    {raw: "http://localhost:51234/?error=access_denied", errCode: "oauth_access_denied"},
		"access denied fragment": {raw: "http://localhost:51234/callback#error=access_denied", errCode: "oauth_access_denied"},
		"bare code without =":    {raw: "4/0Abc", errCode: "invalid_request"},
		"missing state":          {raw: "http://localhost:51234/?code=4/0Abc", errCode: "invalid_request"},
		"malformed percent":      {raw: "http://localhost:51234/?code=4/0Abc%zz&state=xyz", errCode: "invalid_request"},
		"semicolon separator":    {raw: "code=4/0Abc;state=xyz", errCode: "invalid_request"},
	} {
		code, state, err := parseCallbackCodeAndState(tc.raw)
		if tc.errCode == "" {
			if err != nil || code != tc.wantCode || state != tc.wantState {
				t.Errorf("%s: got (%q, %q, %v), want (%q, %q, nil)", name, code, state, err, tc.wantCode, tc.wantState)
			}
			continue
		}
		var he *hubcore.HubError
		if !errors.As(err, &he) || he.Code != tc.errCode {
			t.Errorf("%s: got err=%v, want HubError code %q", name, err, tc.errCode)
		}
	}
}

func TestSymmetricIPv4LiteralSubnet24WithoutStoredEgress(t *testing.T) {
	p1 := "socks5h://u1:p1@198.51.100.11:1080"
	p2 := "socks5h://u2:p2@198.51.100.25:1080"
	pOther := "socks5h://u3:p3@203.0.113.9:1080"

	// Neither account has run check-egress yet (EgressJSON is "{}").
	idx := BuildEgressPeerIndex([]AccountPeer{
		{ID: 1, EgressJSON: "{}", ProxyFP: StaticProxyFingerprint(p1)},
		{ID: 2, EgressJSON: "{}", ProxyFP: StaticProxyFingerprint(p2)},
		{ID: 3, EgressJSON: "{}", ProxyFP: StaticProxyFingerprint("socks5h://u:p@proxy.example.com:1080")},
	})

	settings := DefaultSettings("")
	settings.BlockSameSubnet24 = true

	// Binding-time static check for account 2 against unchecked IPv4 peer 1 must block.
	rep := BuildStaticEgressReport(p2, 2, idx, settings)
	if rep.Verdict != "blocked" || len(rep.SubnetPeers) != 1 || rep.SubnetPeers[0] != 1 {
		t.Fatalf("static report verdict=%q subnet_peers=%v, want blocked with [1]", rep.Verdict, rep.SubnetPeers)
	}

	// Dataplane checkEgressPolicy must symmetrically refuse both unchecked accounts in 198.51.100.0/24.
	for _, tc := range []struct {
		id       int64
		proxyURL string
		wantPeer string
	}{
		{1, p1, "#2"},
		{2, p2, "#1"},
	} {
		he := checkEgressPolicy(AccountRecord{ID: tc.id, ProxyURL: tc.proxyURL, EgressJSON: "{}"}, settings, idx)
		if he == nil || he.HTTPStatus != http.StatusBadGateway || !strings.Contains(he.Message, "198.51.100.0/24") || !strings.Contains(he.Message, tc.wantPeer) {
			t.Fatalf("account %d checkEgressPolicy = %+v, want 502 mentioning 198.51.100.0/24 and %s", tc.id, he, tc.wantPeer)
		}
	}

	// Different /24 IPv4 literal proxy is allowed.
	if he := checkEgressPolicy(AccountRecord{ID: 4, ProxyURL: pOther, EgressJSON: "{}"}, settings, idx); he != nil {
		t.Fatalf("different /24 unexpectedly blocked: %+v", he)
	}
}
