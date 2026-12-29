package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

// Endpoints allows overriding upstream Google OAuth and Cloud Code URLs for tests and custom environments.
type Endpoints struct {
	OAuthAuthorizeURL string
	OAuthTokenURL     string
	OAuthUserInfoURL  string
	UpstreamBaseURL   string
}

// Config wires all dependencies of Engine.
type Config struct {
	Transport       *transport.Pool
	ACP             *acp.Pool
	Accounts        AccountBackend
	OAuthFlows      *valkey.SealedFlowStore
	Endpoints       Endpoints
	CLIBin          string
	StateDir        string
	AllowPrivate    bool
	InitialSettings []byte
	LazyQuotaDelay  time.Duration // before the quota query that follows a call; 0 picks 3 to 8 seconds
	Logger          *slog.Logger
}

// Engine coordinates dual-channel (uTLS / ACP) Gemini execution, OAuth onboarding, quota/family-group protection, and egress checks.
type Engine struct {
	transport    *transport.Pool
	acpPool      *acp.Pool
	accounts     AccountBackend
	oauthFlows   *valkey.SealedFlowStore
	refresher    *hubcore.TokenRefresher
	redactor     *hubcore.Redactor
	endpoints    Endpoints
	stateDir     string
	allowPrivate bool
	log          *slog.Logger

	settingsMu        sync.RWMutex
	settings          HubSettings
	gzipDisabledHosts sync.Map

	generations  hubcore.Generations
	peers        peerCache
	lazyQuota    lazyQuota
	autoDegraded atomic.Bool // upstream_engine=auto last had to do without agy
}

// New constructs and initializes an Engine with single-flight OAuth token refresh and validated settings.
func New(cfg Config) (*Engine, error) {
	if cfg.Transport == nil {
		return nil, errors.New("engine: Transport pool is required")
	}
	if cfg.Accounts == nil {
		return nil, errors.New("engine: Accounts backend is required")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	baseSettings := DefaultSettings(cfg.CLIBin, cfg.Endpoints.UpstreamBaseURL)
	red := hubcore.NewRedactor([]string{
		identity.Identity.AdminKeyPrefix,
		identity.Identity.AccountKeyPrefix,
		identity.Identity.SessionTokenPrefix(),
	}).With(
		hubcore.RedactPattern{Match: googleRefreshTokenRE, Mask: "[redacted-google-rt]"},
		hubcore.RedactPattern{Match: googleAccessTokenRE, Mask: "[redacted-google-at]"},
	)

	eng := &Engine{
		transport:    cfg.Transport,
		acpPool:      cfg.ACP,
		accounts:     cfg.Accounts,
		oauthFlows:   cfg.OAuthFlows,
		redactor:     red,
		endpoints:    cfg.Endpoints,
		stateDir:     cfg.StateDir,
		allowPrivate: cfg.AllowPrivate,
		log:          log,
		settings:     baseSettings,
	}

	eng.lazyQuota.init(cfg.LazyQuotaDelay)

	ref, err := hubcore.NewTokenRefresher(hubcore.TokenRefresherConfig{
		Backend: refreshBackend{eng},
		Refresh: refreshBackend{eng}.refresh,
		OnAccessLost: func(_ context.Context, accountID int64) {
			if eng.acpPool != nil {
				eng.acpPool.RemoveAccount(accountID, false)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	eng.refresher = ref

	// Falling back to the defaults would silently switch off require_proxy, so bad settings stop the start.
	if err := eng.LoadPersistedSettings(cfg.InitialSettings); err != nil {
		return nil, fmt.Errorf("engine: persisted settings are invalid: %w", err)
	}
	return eng, nil
}

// Settings returns a thread-safe snapshot of the active HubSettings.
func (e *Engine) Settings() HubSettings {
	e.settingsMu.RLock()
	cur := e.settings
	e.settingsMu.RUnlock()
	if cur.HighRiskProxyHosts != nil {
		cp := make([]string, len(cur.HighRiskProxyHosts))
		copy(cp, cur.HighRiskProxyHosts)
		cur.HighRiskProxyHosts = cp
	}
	return cur
}

// ValidateSettings validates and normalizes raw JSON onto current settings while ignoring unknown JSON fields.
func (e *Engine) ValidateSettings(raw []byte) ([]byte, error) {
	base := e.Settings()
	_, canonical, err := ParseAndValidateSettings(base, raw, e.allowPrivate)
	return canonical, err
}

// UpdateSettings atomically applies raw JSON settings and reconfigures the ACP worker pool.
func (e *Engine) UpdateSettings(raw []byte) error {
	base := e.Settings()
	parsed, _, err := ParseAndValidateSettings(base, raw, e.allowPrivate)
	if err != nil {
		return err
	}
	e.settingsMu.Lock()
	e.settings = parsed
	e.settingsMu.Unlock()
	e.syncACPPoolConfig(parsed)
	e.InvalidatePeerCache()
	return nil
}

// LoadPersistedSettings applies the settings document of the database. Its agy_bin is what an earlier start was
// given and gives way to this start's.
func (e *Engine) LoadPersistedSettings(raw []byte) error {
	var doc map[string]json.RawMessage
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return err
		}
	}
	delete(doc, "agy_bin")
	aligned, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if doc == nil {
		aligned = nil
	}
	return e.UpdateSettings(aligned)
}

func (e *Engine) syncACPPoolConfig(s HubSettings) {
	if e.acpPool == nil {
		return
	}
	e.acpPool.Configure(
		time.Duration(s.SessionIdleTimeoutSec)*time.Second,
		s.MaxActiveSessions,
		s.SessionRecycleTurns,
	)
}

// ActiveSessionsCount returns the number of live ACP sessions across all accounts.
func (e *Engine) ActiveSessionsCount() int {
	if e.acpPool == nil {
		return 0
	}
	return e.acpPool.ActiveSessionsCount()
}

// HasActiveSession reports whether accountID currently holds an active ACP subprocess.
func (e *Engine) HasActiveSession(accountID int64) bool {
	return e.acpPool != nil && e.acpPool.HasActiveWorker(accountID)
}

// Shutdown waits for running token refreshes and quota queries to be written, then closes the ACP workers and
// connections. What is still running when ctx ends is given up.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.lazyQuota.stop()
	errs := []error{e.refresher.Close(ctx), e.lazyQuota.running.Close(ctx)}
	if e.acpPool != nil {
		errs = append(errs, e.acpPool.Close(ctx))
	}
	return errors.Join(append(errs, e.transport.Close(ctx))...)
}

// Redact scrubs proxy credentials, Google 1//... & ya29.... tokens, explicit secrets, and Hub keys.
func (e *Engine) Redact(msg, proxyURL string, secrets ...string) string {
	return RedactSecrets(e.redactor, msg, proxyURL, secrets...)
}

func (e *Engine) toHubError(err error, proxyURL string, secrets ...string) *hubcore.HubError {
	if err == nil {
		return nil
	}
	var he *hubcore.HubError
	if errors.As(err, &he) {
		cp := *he
		cp.Message = e.Redact(cp.Message, proxyURL, secrets...)
		return &cp
	}
	var re *hubcore.RefreshError
	if errors.As(err, &re) {
		cp := *re.HubError()
		cp.Message = e.Redact(cp.Message, proxyURL, secrets...)
		return &cp
	}
	if transport.IsProxyError(err) {
		cf := ClassifyFailure(FailureInput{
			ProxyUnreachable: true,
			Body:             []byte(e.Redact(err.Error(), proxyURL, secrets...)),
		})
		return cf.HubErr
	}
	return &hubcore.HubError{
		HTTPStatus: http.StatusBadGateway,
		Type:       hubcore.TypeUpstream,
		Code:       hubcore.CodeUpstreamBadGateway,
		Message:    e.Redact(err.Error(), proxyURL, secrets...),
	}
}
