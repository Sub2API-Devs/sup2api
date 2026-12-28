// Command codex-hub runs the standalone Codex 0.180.0 single-client proxy,
// background telemetry engine, and Vue 3 + Element Plus administration console.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
)

const (
	startupTimeout  = 30 * time.Second
	shutdownTimeout = 20 * time.Second
	maxHeaderBytes  = 256 << 10
)

var (
	kvPasswordScrubRegex   = regexp.MustCompile(`(?i)\bpassword=(?:'[^']*'|"[^"]*"|\S+)`)
	kvPasswordExtractRegex = regexp.MustCompile(`(?i)\bpassword=(?:'([^']*)'|"([^"]*)"|([^\s'"]+))`)
)

func main() {
	bootLog := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(bootLog)

	cfg, err := config.FromEnv()
	if err != nil {
		bootLog.Error("codex-hub exited with error", "error", err.Error())
		os.Exit(1)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: config.ParseLogLevel(cfg.LogLevel),
	}))
	slog.SetDefault(log)

	if err := run(cfg, log); err != nil {
		log.Error("codex-hub exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func run(cfg *config.Config, log *slog.Logger) error {
	cipher, err := crypto.NewCipher(cfg.MasterKey)
	if err != nil {
		return err
	}

	startupCtx, startupCancel := context.WithTimeout(context.Background(), startupTimeout)
	defer startupCancel()

	handedToShutdown := false

	vk, err := valkey.OpenFromConfig(cfg)
	if err != nil {
		return err
	}
	defer func() {
		if !handedToShutdown {
			_ = vk.Close()
		}
	}()

	if err := vk.Ping(startupCtx); err != nil {
		return wrapConnError("valkey ping failed", err, cfg.RedisURL)
	}
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	procCtx, fenceCancel := context.WithCancelCause(sigCtx)
	defer fenceCancel(nil)

	leaseGuard, err := acquireSingletonLeaseIfEnabled(startupCtx, vk, cfg, log, func(lostErr error) {
		fenceCancel(lostErr)
	})
	if err != nil {
		return err
	}
	defer func() {
		if !handedToShutdown && leaseGuard != nil {
			_ = leaseGuard.Close()
		}
	}()

	st, err := store.Open(store.Options{
		DatabaseURL:      cfg.DatabaseURL,
		Schema:           cfg.DBSchema,
		MaxConns:         cfg.PGMaxConns,
		Cipher:           cipher,
		OnKeyInvalidated: vk.InvalidateAPIKeys,
	})
	if err != nil {
		return err
	}
	defer func() {
		if !handedToShutdown {
			_ = st.Close()
		}
	}()

	if err := bootstrapStore(startupCtx, st, cfg, log); err != nil {
		return err
	}

	enf, err := authz.NewEnforcer(startupCtx, st)
	if err != nil {
		return err
	}

	br, err := bridge.Start(startupCtx, bridge.Config{
		CLIBin:              cfg.CLIBin,
		AllowDirectFallback: cfg.AllowDirectFallback,
		AllowPrivate:        cfg.AllowPrivateUpstream,
		AllowPrivateProxy:   cfg.AllowPrivateProxy,
		MaxBodyBytes:        int64(cfg.MaxBodyMB) << 20,
		Logger:              log,
	})
	if err != nil {
		return err
	}
	defer func() {
		if !handedToShutdown {
			_ = br.Close()
		}
	}()

	if br.Mode() == bridge.ModeDirect {
		log.Warn("codex-hub transport running in direct Go HTTP fallback mode (sub2api-codex-cli not active)",
			"mode", string(br.Mode()),
		)
	}

	savedSettings, err := st.GetHubSettings(startupCtx)
	if err != nil {
		return err
	}
	accountBackend := httpapi.NewStoreAccountBackend(st)
	vkAdapter := httpapi.NewValkeyEngineAdapter(vk)

	eng, err := engine.New(engine.Config{
		Endpoints: engine.Endpoints{
			Auth:    cfg.AuthBaseURL,
			ChatGPT: cfg.ChatGPTBaseURL,
		},
		Bridge:          br,
		Accounts:        accountBackend,
		Persistence:     vkAdapter,
		OAuthSessions:   vkAdapter,
		SessionSealer:   st.Cipher(),
		Locker:          vkAdapter,
		InitialSettings: httpapi.NormalizeSettingsJSON(savedSettings),
		Logger:          log,
	})
	if err != nil {
		return err
	}

	if err := eng.Start(startupCtx); err != nil {
		return err
	}

	apiSrv, err := httpapi.NewServer(startupCtx, httpapi.Config{
		Store:             st,
		Valkey:            vk,
		Enforcer:          enf,
		Engine:            eng,
		AccountBackend:    accountBackend,
		MaxBodyMB:         cfg.MaxBodyMB,
		TrustedProxies:    cfg.TrustedProxies,
		AllowPrivateProxy: cfg.AllowPrivateProxy,
		SkipSettingsSync:  true,
		Logger:            log,
	})
	if err != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = eng.Shutdown(shutCtx)
		return err
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    maxHeaderBytes,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("codex-hub listening",
			"addr", cfg.ListenAddr,
			"schema", cfg.DBSchema,
			"bridge_mode", string(br.Mode()),
		)
		if serveErr := httpSrv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	serveErr, fenceErr := awaitShutdownSignalOrError(procCtx, errCh, log)

	handedToShutdown = true
	return cmp.Or(shutdownGracefully(log, httpSrv, apiSrv, eng, br, st, leaseGuard, vk, serveErr), fenceErr)
}

func awaitShutdownSignalOrError(procCtx context.Context, errCh <-chan error, log *slog.Logger) (serveErr, fenceErr error) {
	select {
	case <-procCtx.Done():
		if cause := context.Cause(procCtx); cause != nil && !errors.Is(cause, context.Canceled) {
			log.Error("codex-hub shutting down due to singleton lease loss", "error", cause.Error())
			return nil, cause
		}
		log.Info("codex-hub shutting down on signal")
		return nil, nil
	case err := <-errCh:
		if err != nil {
			log.Error("codex-hub HTTP server failed", "error", err.Error())
		}
		return err, nil
	}
}

func bootstrapStore(ctx context.Context, st *store.Store, cfg *config.Config, log *slog.Logger) error {
	if err := st.Ping(ctx); err != nil {
		return wrapConnError("database ping failed", err, cfg.DatabaseURL)
	}
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		return err
	}
	if err := st.EnsureBootstrapAdmin(ctx, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		return err
	}
	if cfg.BootstrapAdminAPIKey != "" {
		view, _, err := st.CreateAdminAPIKey(ctx, "bootstrap-admin", cfg.BootstrapAdminAPIKey)
		if err != nil {
			return err
		}
		log.Info("codex-hub bootstrap admin API key ensured", "id", view.ID, "key_prefix", view.KeyPrefix)
	}
	return nil
}

func wrapConnError(prefix string, err error, rawURLs ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	redacted := msg
	for _, rawURL := range rawURLs {
		redacted = scrubURLCredentials(redacted, rawURL)
	}
	if redacted != msg {
		return fmt.Errorf("%s: %s", prefix, redacted)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

func scrubURLCredentials(msg, rawURL string) string {
	msg = kvPasswordScrubRegex.ReplaceAllString(msg, "password=[redacted]")
	clean := strings.TrimSpace(rawURL)
	if clean == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, clean, "[redacted-url]")
	if m := kvPasswordExtractRegex.FindStringSubmatch(clean); len(m) == 4 {
		if kvPass := cmp.Or(m[1], m[2], m[3]); kvPass != "" {
			msg = strings.ReplaceAll(msg, kvPass, "[redacted]")
		}
	}
	u, err := url.Parse(clean)
	if err != nil || u.User == nil {
		return msg
	}
	if pass, hasPass := u.User.Password(); hasPass && pass != "" {
		msg = strings.ReplaceAll(msg, pass, "[redacted]")
		if esc := url.QueryEscape(pass); esc != "" {
			msg = strings.ReplaceAll(msg, esc, "[redacted]")
		}
	}
	if ui := u.User.String(); ui != "" {
		msg = strings.ReplaceAll(msg, ui+"@", "[redacted]@")
	}
	return msg
}

func shutdownGracefully(
	log *slog.Logger,
	httpSrv *http.Server,
	apiSrv *httpapi.Server,
	eng *engine.Engine,
	br *bridge.Client,
	st *store.Store,
	leaseGuard *valkey.SingletonLeaseGuard,
	vk *valkey.Client,
	serveErr error,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	var httpErr error
	if serveErr == nil {
		httpErr = httpSrv.Shutdown(ctx)
	}
	apiErr := apiSrv.Shutdown(ctx)
	engErr := eng.Shutdown(ctx)
	brErr := br.Close()
	stErr := st.Close()
	var leaseErr error
	if leaseGuard != nil {
		releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 3*time.Second)
		leaseErr = leaseGuard.Release(releaseCtx)
		releaseCancel()
	}
	vkErr := vk.Close()

	joined := errors.Join(serveErr, httpErr, apiErr, engErr, brErr, stErr, leaseErr, vkErr)
	if joined != nil {
		log.Warn("codex-hub shutdown completed with warnings", "error", joined.Error())
	} else {
		log.Info("codex-hub shutdown complete")
	}
	return serveErr
}
