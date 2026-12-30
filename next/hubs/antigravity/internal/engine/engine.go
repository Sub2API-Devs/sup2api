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
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

// Config wires all dependencies of Engine.
type Config struct {
	ACP             *acp.Pool // the only way to Google
	Accounts        AccountBackend
	OAuthFlows      *valkey.SealedFlowStore
	CLIBin          string
	StateDir        string
	InitialSettings []byte
	LazyQuotaDelay  time.Duration // before the quota query that follows a call; 0 picks 3 to 8 seconds
	Logger          *slog.Logger
}

// Engine coordinates Gemini execution, OAuth onboarding, quota/family-group protection and egress checks, all of them
// through the official agy CLI.
type Engine struct {
	acpPool    *acp.Pool
	accounts   AccountBackend
	oauthFlows *valkey.SealedFlowStore
	redactor   *hubcore.Redactor
	stateDir   string
	log        *slog.Logger

	settingsMu sync.RWMutex
	settings   HubSettings
	updateMu   sync.Mutex // held for a whole UpdateSettings

	generations hubcore.Generations
	peers       peerCache
	lazyQuota   lazyQuota
}

// New constructs and initializes an Engine with validated settings.
func New(cfg Config) (*Engine, error) {
	if cfg.ACP == nil {
		return nil, errors.New("engine: ACP pool is required")
	}
	if cfg.Accounts == nil {
		return nil, errors.New("engine: Accounts backend is required")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	red := hubcore.NewRedactor([]string{
		identity.Identity.AdminKeyPrefix,
		identity.Identity.AccountKeyPrefix,
		identity.Identity.SessionTokenPrefix(),
	}).With(
		hubcore.RedactPattern{Match: googleRefreshTokenRE, Mask: "[redacted-google-rt]"},
		hubcore.RedactPattern{Match: googleAccessTokenRE, Mask: "[redacted-google-at]"},
	)

	eng := &Engine{
		acpPool:    cfg.ACP,
		accounts:   cfg.Accounts,
		oauthFlows: cfg.OAuthFlows,
		redactor:   red,
		stateDir:   cfg.StateDir,
		log:        log,
		settings:   DefaultSettings(cfg.CLIBin),
	}

	eng.lazyQuota.init(cfg.LazyQuotaDelay)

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
	_, canonical, err := ParseAndValidateSettings(base, raw)
	return canonical, err
}

// UpdateSettings atomically applies raw JSON settings and reconfigures the ACP worker pool. Once it returns with
// require_proxy on, no agy process without a proxy is left.
func (e *Engine) UpdateSettings(raw []byte) error {
	// Two at once could leave the pool with the require_proxy of the one and the settings with that of the other.
	e.updateMu.Lock()
	defer e.updateMu.Unlock()
	base := e.Settings()
	parsed, _, err := ParseAndValidateSettings(base, raw)
	if err != nil {
		return err
	}
	e.settingsMu.Lock()
	e.settings = parsed
	e.settingsMu.Unlock()
	e.acpPool.Configure(time.Duration(parsed.SessionIdleTimeoutSec)*time.Second, parsed.MaxActiveSessions, parsed.SessionRecycleTurns)
	e.acpPool.SetRequireProxy(parsed.RequireProxy)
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

// ActiveSessionsCount returns the number of live ACP sessions across all accounts.
func (e *Engine) ActiveSessionsCount() int { return e.acpPool.ActiveSessionsCount() }

// HasActiveSession reports whether accountID currently holds an active ACP subprocess.
func (e *Engine) HasActiveSession(accountID int64) bool {
	return e.acpPool.HasActiveWorker(accountID)
}

// Shutdown waits for running quota queries to be written, then ends every agy process. What is still running when ctx
// ends is given up.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.lazyQuota.stop()
	return errors.Join(e.lazyQuota.running.Close(ctx), e.acpPool.Close(ctx))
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
	return &hubcore.HubError{
		HTTPStatus: http.StatusBadGateway,
		Type:       hubcore.TypeUpstream,
		Code:       hubcore.CodeUpstreamBadGateway,
		Message:    e.Redact(err.Error(), proxyURL, secrets...),
	}
}
