package acp

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

const discoverTimeout = 90 * time.Second

// DiscoverInput carries the credentials of an account the Hub does not know yet. AccountID is the account they are
// for, or 0.
type DiscoverInput struct {
	AccountID    int64
	AgyBin       string
	ProxyURL     string
	RequireProxy bool
	RefreshToken string
	AccessToken  string
}

// DiscoveredAccount is what agy found out about the owner of some credentials, and the credentials as agy left them.
type DiscoveredAccount struct {
	RefreshToken string
	AccessToken  string
	ExpiresAt    time.Time
	Email        string // from Google; empty when agy learned none, as with an access token alone
	ProjectID    string
	PlanType     string
}

// DiscoverAccount lets agy sign in with in's credentials in a home of its own, which is deleted again. A refresh token
// is always used, so a revoked one fails here. With a failure that is about the account and not about its credentials,
// such as VALIDATION_REQUIRED, the account comes along.
func (p *Pool) DiscoverAccount(ctx context.Context, in DiscoverInput) (*DiscoveredAccount, error) {
	if err := checkRequiredProxy(in.RequireProxy, in.ProxyURL); err != nil {
		return nil, err
	}
	home, remove, err := p.stagingHome("discover-" + uuid.NewString())
	if err != nil {
		return nil, asTurnError(ctx, err)
	}
	defer remove()
	refresh, access, expiry := strings.TrimSpace(in.RefreshToken), strings.TrimSpace(in.AccessToken), time.Now().Add(time.Hour)
	if refresh != "" {
		access, expiry = "", time.Time{} // expired, so that agy fetches a new one
	}
	// No email goes in, so an email that comes out is one agy got from Google.
	if err := writeOAuthTokenDoc(oauthTokenPath(home.HomeDir), access, refresh, "", expiry); err != nil {
		return nil, asTurnError(ctx, err)
	}
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	runCtx, finish, err := p.beginRun(ctx, p.slot(in.AccountID), in.ProxyURL)
	if err != nil {
		return nil, err
	}
	defer finish()
	account, err := discoverInHome(runCtx, home, cleanSpec(TurnInput{AgyBin: in.AgyBin, ProxyURL: in.ProxyURL}))
	if err == nil {
		return account, nil
	}
	if ended := endedByPool(runCtx); ended != nil {
		return nil, ended
	}
	return account, asTurnError(ctx, err)
}

// discoverInHome opens one ACP session with the credentials in home and reads back what agy learned from it.
func discoverInHome(ctx context.Context, home *AccountHome, spec workerSpec) (*DiscoveredAccount, error) {
	w, err := startWorker(ctx, home, spec, &accountSlot{}, TurnInput{})
	tier := ""
	if err == nil {
		err = w.trySession(ctx)
		tier = w.tier()
		w.stop() // before the token file is read
	}
	// agy answers "Authentication required" to everything; only its log knows why.
	if found := (logScope{dir: home.HomeDir}).failure(); found != nil && ctx.Err() == nil && (err != nil || found.Status == 403) {
		err = found
	}
	disk := readDiskToken(home.HomeDir)
	return &DiscoveredAccount{
		RefreshToken: disk.refresh,
		AccessToken:  disk.access,
		ExpiresAt:    disk.expiry,
		Email:        disk.email,
		ProjectID:    readCloudProject(home.HomeDir),
		PlanType:     tier,
	}, err
}

// trySession opens a session and closes it again. That is the first thing agy needs a working account for.
func (w *worker) trySession(ctx context.Context) error {
	raw, err := w.call(ctx, "", "session/new", map[string]any{"cwd": w.home.WorkspaceDir, "mcpServers": []any{}})
	if err != nil {
		return err
	}
	w.noteTier(raw)
	var reply struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(raw, &reply) == nil && reply.SessionID != "" {
		w.closeSession(reply.SessionID)
	}
	return nil
}
