package engine

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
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
	OAuthSessions   OAuthSessionStore
	SessionSealer   OAuthSessionSealer
	Endpoints       Endpoints
	CLIBin          string
	StateDir        string
	AllowPrivate    bool
	InitialSettings []byte
	Logger          *slog.Logger
}

// Engine coordinates dual-channel (uTLS / ACP) Gemini execution, OAuth onboarding, quota/family-group protection, and egress checks.
type Engine struct {
	transport     *transport.Pool
	acpPool       *acp.Pool
	accounts      AccountBackend
	oauthSessions OAuthSessionStore
	sealer        OAuthSessionSealer
	refresher     *hubcore.TokenRefresher
	redactor      *hubcore.Redactor
	endpoints     Endpoints
	defaultCLIBin string
	stateDir      string
	allowPrivate  bool
	log           *slog.Logger

	settingsMu        sync.RWMutex
	settings          HubSettings
	gzipDisabledHosts sync.Map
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
	})

	eng := &Engine{
		transport:     cfg.Transport,
		acpPool:       cfg.ACP,
		accounts:      cfg.Accounts,
		oauthSessions: cfg.OAuthSessions,
		sealer:        cfg.SessionSealer,
		redactor:      red,
		endpoints:     cfg.Endpoints,
		defaultCLIBin: cfg.CLIBin,
		stateDir:      cfg.StateDir,
		allowPrivate:  cfg.AllowPrivate,
		log:           log,
		settings:      baseSettings,
	}

	ref, err := hubcore.NewTokenRefresher(hubcore.TokenRefresherConfig{
		Backend: cfg.Accounts,
		Refresh: eng.refreshCallback,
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

	if len(cfg.InitialSettings) > 0 {
		if err := eng.UpdateSettings(cfg.InitialSettings); err != nil {
			log.Warn("engine: falling back to default settings after invalid persisted settings", "error", err.Error())
		}
	} else {
		eng.syncACPPoolConfig(baseSettings)
	}
	return eng, nil
}

func (e *Engine) refreshCallback(ctx context.Context, in hubcore.RefreshInput) (hubcore.RefreshOutput, error) {
	toks, err := e.refreshGoogleToken(ctx, in.Account.ID, in.Account.ProxyURL, in.RefreshToken)
	if err != nil {
		return hubcore.RefreshOutput{}, err
	}
	newRT := ""
	if toks.RefreshToken != "" && toks.RefreshToken != in.RefreshToken {
		newRT = toks.RefreshToken
	}
	return hubcore.RefreshOutput{
		AccessToken:     toks.AccessToken,
		NewRefreshToken: newRT,
		ExpiresAt:       toks.ExpiresAt,
	}, nil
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
	base := DefaultSettings(e.defaultCLIBin, e.endpoints.UpstreamBaseURL)
	_, canonical, err := ParseAndValidateSettings(base, raw, e.allowPrivate)
	return canonical, err
}

// UpdateSettings atomically applies raw JSON settings and reconfigures the ACP worker pool.
func (e *Engine) UpdateSettings(raw []byte) error {
	base := DefaultSettings(e.defaultCLIBin, e.endpoints.UpstreamBaseURL)
	parsed, _, err := ParseAndValidateSettings(base, raw, e.allowPrivate)
	if err != nil {
		return err
	}
	e.settingsMu.Lock()
	e.settings = parsed
	e.settingsMu.Unlock()
	e.syncACPPoolConfig(parsed)
	return nil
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

// ResolveTransport determines whether to dispatch via "acp" or "utls" based on settings.UpstreamEngine.
func (e *Engine) ResolveTransport(settings HubSettings) (string, *hubcore.HubError) {
	switch settings.UpstreamEngine {
	case "utls":
		return "utls", nil
	case "acp":
		if e.acpPool == nil || !acp.BinaryAvailable(settings.AgyBin) {
			return "", &hubcore.HubError{
				HTTPStatus: http.StatusServiceUnavailable,
				Type:       hubcore.TypeServer,
				Code:       hubcore.CodeLocalBridgeUnavailable,
				Message:    "Configured upstream_engine=acp, but agy CLI binary is unavailable / 已配置强制使用 acp 引擎，但未找到可执行的 agy 二进制",
			}
		}
		return "acp", nil
	default:
		effBase := settings.UpstreamBaseURL
		if e.endpoints.UpstreamBaseURL != "" {
			effBase = e.endpoints.UpstreamBaseURL
		}
		if e.acpPool != nil && acp.BinaryAvailable(settings.AgyBin) && !IsLoopbackMockURL(effBase) {
			return "acp", nil
		}
		return "utls", nil
	}
}

// BridgeHealthy reports true unless upstream_engine is explicitly pinned to "acp" without an executable agy binary.
func (e *Engine) BridgeHealthy() bool {
	s := e.Settings()
	if s.UpstreamEngine == "acp" {
		return e.acpPool != nil && acp.BinaryAvailable(s.AgyBin)
	}
	return true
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

// OnAccountProxyChanged invalidates cached uTLS connections and restarts any live ACP worker for accountID.
func (e *Engine) OnAccountProxyChanged(accountID int64) {
	e.transport.InvalidateAccount(accountID)
	if e.acpPool != nil {
		e.acpPool.RemoveAccount(accountID, false)
	}
}

// OnAccountCredentialsUpdated clears token rejection memory and restarts any live ACP worker so fresh tokens sync.
func (e *Engine) OnAccountCredentialsUpdated(accountID int64) {
	if e.refresher != nil {
		e.refresher.Forget(accountID)
	}
	if e.acpPool != nil {
		e.acpPool.RemoveAccount(accountID, false)
	}
}

// OnAccountDeleted stops ACP subprocesses, deletes the 0700 isolated account directory, and evicts transport/token state.
func (e *Engine) OnAccountDeleted(accountID int64) {
	if e.acpPool != nil {
		e.acpPool.RemoveAccount(accountID, true)
	}
	e.transport.InvalidateAccount(accountID)
	if e.refresher != nil {
		e.refresher.Forget(accountID)
	}
}

// Shutdown gracefully closes managed ACP workers and uTLS idle connections.
func (e *Engine) Shutdown(ctx context.Context) error {
	var firstErr error
	if e.acpPool != nil {
		if err := e.acpPool.Close(ctx); err != nil {
			firstErr = err
		}
	}
	if err := e.transport.Close(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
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
