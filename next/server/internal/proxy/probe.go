package proxy

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

var _ core.ProxyProber = (*Service)(nil)

// probeProtocols is the order a proxy given without a scheme is tried in:
// the first protocol that works is the proxy's.
var probeProtocols = []string{"socks5", "http", "https"}

// ProbeAttempt is one protocol tried by POST /proxies/probe.
type ProbeAttempt struct {
	Protocol  string `json:"protocol"`
	OK        bool   `json:"ok"`
	Status    int    `json:"status,omitempty"`
	LatencyMs int64  `json:"latency_ms"`
	Message   string `json:"message,omitempty"`
}

// ProbeResult answers POST /proxies/probe. proxy_url is the address with the
// protocol that worked (what the caller should save); location is the exit
// IP's country and timezone when that lookup succeeded too.
type ProbeResult struct {
	OK           bool           `json:"ok"`
	Protocol     string         `json:"protocol,omitempty"`
	ProxyURL     string         `json:"proxy_url,omitempty"`
	IP           string         `json:"ip,omitempty"`
	LatencyMs    int64          `json:"latency_ms,omitempty"`
	Location     *Location      `json:"location,omitempty"`
	Attempts     []ProbeAttempt `json:"attempts"`
	ProxyID      *int64         `json:"proxy_id,omitempty"`
	ProxyCreated bool           `json:"proxy_created"`
}

// probeCandidates parses a pasted proxy: "scheme://user:pass@host:port" is
// that protocol only; "host:port:user:pass", "user:pass@host:port" and
// "host:port" have no scheme and are tried as socks5, http, then https.
func probeCandidates(raw string) ([]Spec, error) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		spec, err := core.ParseProxyURL(raw)
		if err != nil {
			return nil, err
		}
		return []Spec{spec}, nil
	}
	invalid := core.InvalidFields(core.FieldError{Field: "proxy_url", Code: "invalid",
		Message: "invalid proxy URL: use scheme://user:pass@host:port or host:port:user:pass"})
	var hostport, user, pass string
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		hostport = raw[at+1:]
		user, pass, _ = strings.Cut(raw[:at], ":")
	} else {
		parts := strings.SplitN(raw, ":", 4)
		switch len(parts) {
		case 2:
			hostport = raw
		case 4:
			hostport, user, pass = parts[0]+":"+parts[1], parts[2], parts[3]
		default:
			return nil, invalid
		}
	}
	if hostport == "" || strings.Count(hostport, ":") != 1 {
		return nil, invalid
	}
	out := make([]Spec, 0, len(probeProtocols))
	for _, protocol := range probeProtocols {
		u := url.URL{Scheme: protocol, Host: hostport}
		if user != "" || pass != "" {
			u.User = url.UserPassword(user, pass)
		}
		spec, err := core.ParseProxyURL(u.String())
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

// SavedProxy implements core.ProxyProber.
func (s *Service) SavedProxy(ctx context.Context, id int64) (core.ProxyRef, error) {
	var r row
	err := scoped(store.G(ctx, s.db.Gorm), id, core.AllScope).Select(connectionColumns + ", p.allow_private").Take(&r).Error
	if store.IsNoRows(err) {
		return core.ProxyRef{}, notFound(ctx)
	}
	if err != nil {
		return core.ProxyRef{}, err
	}
	e, err := s.buildEntry(id, &r)
	if err != nil {
		return core.ProxyRef{}, err
	}
	e.closeIdle()
	return e.ref, nil
}

// PastedProxies implements core.ProxyProber. Probing is how a new proxy is
// found: it takes the scopes that may create one, and a private address
// proxy:manage, as when saving one (CONTRACTS §43.3).
func (s *Service) PastedProxies(ctx context.Context, raw string, manage core.DataScope) ([]core.ProxyRef, error) {
	specs, err := probeCandidates(raw)
	if err != nil {
		return nil, err
	}
	allowPrivate, err := s.checkPrivate(ctx, manage, specs[0].Host)
	if err == nil {
		err = canCreate(ctx, manage)
	}
	if err != nil {
		return nil, err
	}
	refs := make([]core.ProxyRef, len(specs))
	for i, spec := range specs {
		refs[i] = core.ProxyRef{AllowPrivate: allowPrivate || s.opts.AllowPrivate, ProxySpec: spec}
	}
	return refs, nil
}

// ProbeProxies implements core.ProxyProber.
func (s *Service) ProbeProxies(ctx context.Context, refs []core.ProxyRef) []core.ProxyProbe {
	clients := make([]*http.Client, len(refs))
	out := make([]core.ProxyProbe, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		clients[i] = &http.Client{Transport: newTransport(ref.URL(), ref.AllowPrivate)}
		defer clients[i].CloseIdleConnections()
		wg.Go(func() {
			r := s.probe(ctx, clients[i])
			out[i] = core.ProxyProbe{OK: r.OK, Status: r.Status, LatencyMs: r.LatencyMs, IP: r.IP, Message: r.Message}
		})
	}
	wg.Wait()
	if i := slices.IndexFunc(out, func(p core.ProxyProbe) bool { return p.OK }); i >= 0 {
		if location, err := s.lookupLocation(ctx, clients[i]); err == nil {
			out[i].Location = &location
		}
	}
	return out
}

// probeURL serves POST /proxies/probe {proxy_url, save?}: tests a pasted
// proxy without saving it, detecting the protocol when none is given, and
// looks up the exit IP's location. With save the working proxy is found or
// created (the account proxy_url rule, CONTRACTS §21.4) and its id returned,
// for callers that need a proxy_id (the account editor). A proxy that
// works with no protocol is 200 {ok:false, attempts}.
func (s *Service) probeURL(c *gin.Context) {
	ctx := audit.Context(c)
	var in struct {
		ProxyURL string `json:"proxy_url"`
		Save     bool   `json:"save"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if !httpapi.BindJSON(c, &in) {
		return
	}
	scope := s.scopeOf(ctx, perm.ProxyManage)
	candidates, err := s.PastedProxies(ctx, in.ProxyURL, scope)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	tests := s.ProbeProxies(ctx, candidates)
	out := ProbeResult{Attempts: make([]ProbeAttempt, 0, len(candidates))}
	winner := -1
	for i, spec := range candidates {
		r := tests[i]
		out.Attempts = append(out.Attempts, ProbeAttempt{Protocol: spec.Protocol, OK: r.OK, Status: r.Status, LatencyMs: r.LatencyMs, Message: r.Message})
		if r.OK && winner < 0 {
			winner = i
		}
	}
	if winner < 0 {
		httpapi.OK(c, out)
		return
	}
	spec, won := candidates[winner].ProxySpec, tests[winner]
	out.OK, out.Protocol, out.ProxyURL = true, spec.Protocol, spec.URL().String()
	out.IP, out.LatencyMs, out.Location = won.IP, won.LatencyMs, won.Location
	if in.Save {
		uid, _ := core.UserID(ctx)
		var id int64
		var created bool
		err := s.db.Tx(ctx, func(tx *gorm.DB) error {
			var err error
			if id, created, err = s.FindOrCreate(ctx, tx, spec, uid, scope); err != nil || !created {
				return err
			}
			return audit.Audit(ctx, tx, uid, "proxy.create", "proxy", strconv.FormatInt(id, 10), map[string]any{"auto": true, "probe": true})
		})
		if err != nil {
			httpapi.Fail(c, err)
			return
		}
		if created {
			s.changed(ctx, id)
		}
		out.ProxyID, out.ProxyCreated = &id, created
	}
	httpapi.OK(c, out)
}
