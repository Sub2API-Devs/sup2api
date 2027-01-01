package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

const (
	proxyTimezoneURL         = "https://ipwho.is/?fields=success,ip,timezone.id"
	proxyTimezoneInterval    = 10 * time.Minute
	proxyTimezoneTimeout     = 15 * time.Second
	proxyTimezoneConcurrency = 8
	maxProxyTimezoneBody     = 64 << 10
)

// IsAccountTimezone reports whether v may be the time zone setting of an account.
func IsAccountTimezone(v string) bool { return codexprim.ValidAccountTimezone(v) }

// ServerTimezone is the IANA name of the time zone of this server.
func (e *Engine) ServerTimezone() string { return e.serverTimezone.String() }

// EffectiveTimezone returns the zone an account shows to the upstream. String of it is the IANA name to send, and dates
// must be computed in it. It reads stored values only.
func (e *Engine) EffectiveTimezone(acc codexprim.AccountTimezone) *time.Location {
	return acc.Resolve(e.Settings().Timezone, e.serverTimezone)
}

// TimezoneChoice returns what EffectiveTimezone needs of a.
func (a AccountRuntimeInfo) TimezoneChoice() codexprim.AccountTimezone {
	return codexprim.AccountTimezone{Setting: a.Timezone, HasProxy: strings.TrimSpace(a.ProxyURL) != "", ProxyZone: a.ProxyTimezone}
}

// needsProxyTimezone reports whether the zone of a's present proxy has to be looked up.
func (a AccountRuntimeInfo) needsProxyTimezone() bool {
	c := a.TimezoneChoice()
	return c.Setting == codexprim.TimezoneProxy && c.HasProxy &&
		(a.ProxyTimezone == "" || a.ProxyTimezoneFP != codexprim.ProxyFingerprint(a.ProxyURL))
}

// wakeProxyTimezoneLoop asks for a pass now. A request while one is pending is the same request.
func (e *Engine) wakeProxyTimezoneLoop() {
	select {
	case e.proxyTimezoneWake <- struct{}{}:
	default:
	}
}

func (e *Engine) runProxyTimezoneLoop() {
	ticker := time.NewTicker(proxyTimezoneInterval)
	defer ticker.Stop()
	for {
		e.RunProxyTimezonePass(e.bgCtx)
		select {
		case <-e.bgCtx.Done():
			return
		case <-ticker.C:
		case <-e.proxyTimezoneWake:
		}
	}
}

// RunProxyTimezonePass looks up the time zone of every account that follows its proxy and has none for it yet.
func (e *Engine) RunProxyTimezonePass(ctx context.Context) {
	list, err := e.accounts.ListAccounts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("codex-hub: list accounts for the proxy time zone lookup failed", "error", err.Error())
		}
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, proxyTimezoneConcurrency)
	for _, acc := range list {
		if ctx.Err() != nil {
			break
		}
		if !acc.needsProxyTimezone() {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			e.updateProxyTimezone(ctx, acc)
		})
	}
	wg.Wait()
}

// updateProxyTimezone stores the zone of acc's proxy. A failed lookup makes the zone unknown when the proxy is another
// one than before, and is otherwise left for the next pass.
func (e *Engine) updateProxyTimezone(ctx context.Context, acc AccountRuntimeInfo) {
	name, err := e.lookupProxyTimezone(ctx, acc.ProxyURL)
	if ctx.Err() != nil {
		return
	}
	fp := codexprim.ProxyFingerprint(acc.ProxyURL)
	if err != nil {
		e.log.Warn("codex-hub: proxy time zone lookup failed", "account_id", acc.ID, "error", redactProxyText(err.Error(), acc.ProxyURL))
		if fp == acc.ProxyTimezoneFP {
			return
		}
	}
	if err := e.accounts.SaveProxyTimezone(ctx, acc.ID, name, fp); err != nil && !errors.Is(err, ErrAccountNotFound) {
		e.log.Warn("codex-hub: save proxy time zone failed", "account_id", acc.ID, "error", err.Error())
	}
}

// lookupProxyTimezone asks a public service, through the proxy, where its exit address is. The request carries nothing
// of the account or the client identity.
func (e *Engine) lookupProxyTimezone(ctx context.Context, proxyURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, proxyTimezoneTimeout)
	defer cancel()
	resp, err := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		Ephemeral: true,
		ProxyURL:  proxyURL,
		Method:    http.MethodGet,
		URL:       proxyTimezoneURL,
		Headers:   map[string]string{"Accept": "application/json"},
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxProxyTimezoneBody)
	if err != nil {
		return "", err
	}
	var answer struct {
		Success  bool `json:"success"`
		Timezone struct {
			ID string `json:"id"`
		} `json:"timezone"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || resp.StatusCode != http.StatusOK || !answer.Success {
		return "", fmt.Errorf("unusable answer (HTTP %d)", resp.StatusCode)
	}
	if _, ok := codexprim.LoadTimezone(answer.Timezone.ID); !ok {
		return "", errors.New("the answer names no valid time zone")
	}
	return answer.Timezone.ID, nil
}
