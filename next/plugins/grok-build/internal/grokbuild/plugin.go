// Package grokbuild implements the grok-build plugin: official xAI Grok Build
// (OAuth PKCE, Device Code, and ephemeral Web SSO conversion) account types
// for the built-in openai platform and the grok_media platform.
package grokbuild

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/clibridge"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	Version = "0.1.2"

	OfficialCLIVersion     = "1.0.45"
	OfficialClientID       = "b1a00492-073a-47ea-816f-4c329264a828"
	OfficialClientIdent    = "grok-shell"
	OfficialTokenAuth      = "xai-grok-cli"
	OfficialAuthResp       = "authenticate-response"
	OfficialClientMode     = "interactive"
	OfficialClientSurface  = "cli"
	OfficialOAuthReferrer  = "grok-build"
	OfficialRedirectURI    = "http://127.0.0.1:56121/callback"
	OfficialOAuthScope     = "openid profile email offline_access grok-cli:access api:access conversations:read conversations:write workspaces:read workspaces:write"
	OfficialTeamOAuthScope = "profile offline_access grok-cli:access api:access team:read conversations:read conversations:write workspaces:read workspaces:write"
	DefaultAuthBase        = "https://auth.x.ai"
	DefaultAccountsBase    = "https://accounts.x.ai"
	DefaultCLIBaseURL      = "https://cli-chat-proxy.grok.com/v1"
	DefaultTestModel       = "grok-4.6"

	TypeOAuth  = "grok_oauth"
	TypeDevice = "grok_device"
	TypeSSO    = "grok_sso"

	ProtocolResponses         = "openai.responses"
	ProtocolChat              = "openai.chat"
	ProtocolImages            = "openai.images"
	ProtocolImagesEdit        = "openai.images_edit"
	ProtocolVideosGenerations = "grok_media.videos_generations"
	ProtocolVideosEdits       = "grok_media.videos_edits"
	ProtocolVideosExtensions  = "grok_media.videos_extensions"
	ProtocolVideosStatus      = "grok_media.videos_status"
	ProtocolAudioTTS          = "grok_media.audio_tts"
	ProtocolAudioSTT          = "grok_media.audio_stt"

	secretMask             = "******"
	defaultSSOTokenPollGap = 2 * time.Second

	defaultSessionPoolSize   = 4
	maxSessionPoolSize       = 64
	defaultSessionTTLMinutes = 240
	minSessionTTLMinutes     = 5
	maxSessionTTLMinutes     = 1440
)

// Endpoints holds upstream roots; tests override them with httptest servers.
type Endpoints struct {
	Auth     string
	Accounts string
	CLIBase  string
}

var DefaultEndpoints = Endpoints{
	Auth:     DefaultAuthBase,
	Accounts: DefaultAccountsBase,
	CLIBase:  DefaultCLIBaseURL,
}

// Settings holds operator plugin-level identity overrides (CONTRACTS §75.1)
// and per-account session pool convergence parameters passed to sub2api-grok-cli.
// Upstream base_url is configured per account via settingsFields + guardedSettings.
type Settings struct {
	ClientVersion     string `json:"client_version,omitempty"`
	ClientIdentifier  string `json:"client_identifier,omitempty"`
	UserAgent         string `json:"user_agent,omitempty"`
	SessionPoolSize   int    `json:"session_pool_size"`
	SessionTTLMinutes int    `json:"session_ttl_minutes"`
}

func defaultSettings() *Settings {
	return &Settings{
		SessionPoolSize:   defaultSessionPoolSize,
		SessionTTLMinutes: defaultSessionTTLMinutes,
	}
}

func (s *Settings) sessionPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return defaultSessionPoolSize, defaultSessionTTLMinutes
	}
	ttlMin := s.SessionTTLMinutes
	if ttlMin < minSessionTTLMinutes {
		ttlMin = defaultSessionTTLMinutes
	}
	return s.SessionPoolSize, ttlMin
}

// Plugin is the grok-build plugin instance.
type Plugin struct {
	*pluginsdk.Router
	host             pluginsdk.Host
	ep               Endpoints
	bridge           *clibridge.Bridge
	reqSeq           atomic.Uint64
	ssoPollDelay     time.Duration
	now              func() time.Time
	fixedNowUnixNano atomic.Int64
	log              *slog.Logger
	settings         atomic.Pointer[Settings]
}

func (p *Plugin) currentTime() time.Time {
	if ns := p.fixedNowUnixNano.Load(); ns != math.MinInt64 {
		return time.Unix(0, ns).UTC()
	}
	return p.now()
}

func (p *Plugin) nextReqSeq() uint64 {
	if p.fixedNowUnixNano.Load() != math.MinInt64 {
		return 0
	}
	return p.reqSeq.Add(1)
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func isUUIDv4(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	var hexBuf [32]byte
	copy(hexBuf[0:8], s[0:8])
	copy(hexBuf[8:12], s[9:13])
	copy(hexBuf[12:16], s[14:18])
	copy(hexBuf[16:20], s[19:23])
	copy(hexBuf[20:32], s[24:36])
	var raw [16]byte
	if _, err := hex.Decode(raw[:], hexBuf[:]); err != nil {
		return false
	}
	return (raw[6]>>4) == 4 && (raw[8]&0xc0) == 0x80
}

// accountAgentID derives a deterministic per-account UUIDv4 agent_id from
// accountID ONLY (never mixing apiKeyID), used when an account does not yet
// have a stored agent_id and solidified on first token refresh.
func accountAgentID(accountID int64) string {
	sum := sha256.Sum256([]byte("sub2api-grok-agent:v1:" + strconv.FormatInt(accountID, 10)))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// New constructs the production grok-build plugin.
func New(manifestJSON []byte) (*Plugin, error) {
	return NewWithEndpoints(DefaultEndpoints, manifestJSON)
}

// NewWithEndpoints constructs a grok-build plugin targeting ep.
func NewWithEndpoints(ep Endpoints, _ []byte) (*Plugin, error) {
	p := &Plugin{
		Router: pluginsdk.NewRouter(),
		ep: Endpoints{
			Auth:     strings.TrimRight(ep.Auth, "/"),
			Accounts: strings.TrimRight(ep.Accounts, "/"),
			CLIBase:  strings.TrimRight(ep.CLIBase, "/"),
		},
		ssoPollDelay: defaultSSOTokenPollGap,
		now:          time.Now,
		log:          slog.New(slog.DiscardHandler),
	}
	p.fixedNowUnixNano.Store(math.MinInt64)
	p.settings.Store(defaultSettings())
	p.Handle(http.MethodPost, "/auth/device/start", p.handleDeviceStart)
	p.Handle(http.MethodPost, "/auth/device/poll", p.handleDevicePoll)
	p.Handle(http.MethodPost, "/auth/oauth/start", p.handleOAuthStart)
	p.Handle(http.MethodPost, "/auth/oauth/exchange", p.handleOAuthExchange)
	p.Handle(http.MethodPost, "/auth/sso/convert", p.handleSSOConvert)
	p.Handle(http.MethodPost, "/billing/probe", p.handleBillingProbe)
	return p, nil
}

// Init implements pluginsdk.Initializer.
func (p *Plugin) Init(ctx context.Context, h pluginsdk.Host) error {
	p.host = h
	if l := h.Logger(); l != nil {
		p.log = l
	}
	b, err := clibridge.MaybeStart(ctx, clibridge.Config{
		Label:             "grok",
		BinaryName:        "sub2api-grok-cli",
		EnvOverride:       "SUB2API_GROK_CLI",
		BridgeTokenEnv:    "SUB2API_GROK_BRIDGE_TOKEN",
		ExtraInheritedEnv: []string{"GROK_EXTRA_CA_BUNDLE"},
		Zstd: &pluginv1.ZstdCompressionRule{
			Hosts:      []string{"cli-chat-proxy.grok.com"},
			JsonOnly:   true,
			MinBytes:   64 * 1024,
			WindowSize: 2 << 20,
		},
		Logger: p.log,
	})
	if err != nil {
		return err
	}
	p.bridge = b
	return nil
}

var _ pluginsdk.HealthChecker = (*Plugin)(nil)

// Health implements pluginsdk.HealthChecker.
func (p *Plugin) Health(ctx context.Context) (*pluginv1.HealthResponse, error) {
	return p.bridge.Health(ctx)
}

// UpstreamTransport implements pluginsdk.UpstreamTransportProvider.
func (p *Plugin) UpstreamTransport() *pluginv1.UpstreamTransport {
	return p.bridge.UpstreamTransport()
}

// Shutdown implements pluginsdk.Shutdowner.
func (p *Plugin) Shutdown(_ context.Context) error {
	return p.bridge.Close()
}

// Configure implements pluginsdk.Configurer.
func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	s, err := parseSettingsConfig(cfg)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	return nil
}

// ValidateSettings implements pluginsdk.SettingsValidator.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	s, err := parseSettingsConfig(cfg)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(s)
	return b, nil
}

var settingsRules = fieldcheck.Fields{
	"client_version":      fieldcheck.String(),
	"client_identifier":   fieldcheck.String(),
	"user_agent":          fieldcheck.String(),
	"session_pool_size":   fieldcheck.Integer().Range(0, maxSessionPoolSize),
	"session_ttl_minutes": fieldcheck.Integer().Range(minSessionTTLMinutes, maxSessionTTLMinutes),
}

func badHeaderField(pairs ...[2]string) (field, msg string) {
	for _, pair := range pairs {
		if pair[1] != "" && !paramoverride.ValidHeaderValue(pair[1]) {
			return pair[0], pair[0] + " must not contain control characters / 不能包含控制字符"
		}
	}
	return "", ""
}

func parseSettingsConfig(cfg pluginsdk.Config) (*Settings, error) {
	s := defaultSettings()
	if err := fieldcheck.DecodeSettings(cfg, settingsRules, s); err != nil {
		return nil, err
	}
	if field, msg := badHeaderField(
		[2]string{"client_version", s.ClientVersion},
		[2]string{"client_identifier", s.ClientIdentifier},
		[2]string{"user_agent", s.UserAgent},
	); field != "" {
		return nil, pluginsdk.FieldErrors{}.Add(field, "pattern", msg).Err()
	}
	s.ClientVersion = strings.TrimSpace(s.ClientVersion)
	s.ClientIdentifier = strings.TrimSpace(s.ClientIdentifier)
	s.UserAgent = strings.TrimSpace(s.UserAgent)
	return s, nil
}

type credentials struct {
	AccessToken      string `json:"access_token,omitempty"`
	RefreshToken     string `json:"refresh_token,omitempty"`
	IDToken          string `json:"id_token,omitempty"`
	Email            string `json:"email,omitempty"`
	UserID           string `json:"user_id,omitempty"`
	PrincipalType    string `json:"principal_type,omitempty"`
	PrincipalID      string `json:"principal_id,omitempty"`
	TeamID           string `json:"team_id,omitempty"`
	AgentID          string `json:"agent_id,omitempty"`
	ExpiresAt        int64  `json:"expires_at,omitempty"`
	BaseURL          string `json:"base_url,omitempty"`
	ClientVersion    string `json:"client_version,omitempty"`
	ClientIdentifier string `json:"client_identifier,omitempty"`
	UserAgent        string `json:"user_agent,omitempty"`
}

func knownType(typ string) bool {
	return typ == TypeOAuth || typ == TypeDevice || typ == TypeSSO
}

func lookupString(first, second accountform.Object, key string) string {
	if v, ok := accountform.Lookup(key, first, second); ok {
		if s, isStr := v.(string); isStr {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// decodeAccountConfig merges Account.SettingsJson and Account.CredentialsJson,
// reading settingsFields from SettingsJson first and credential keys from
// CredentialsJson first.
func decodeAccountConfig(acc *pluginv1.Account) (credentials, error) {
	if acc == nil {
		return credentials{}, status.Error(codes.FailedPrecondition, "account required")
	}
	credsObj, settingsObj, err := accountform.DecodeAccount(acc)
	if err != nil {
		return credentials{}, err
	}
	c := credentials{
		AccessToken:      lookupString(credsObj, settingsObj, "access_token"),
		RefreshToken:     lookupString(credsObj, settingsObj, "refresh_token"),
		IDToken:          lookupString(credsObj, settingsObj, "id_token"),
		Email:            lookupString(credsObj, settingsObj, "email"),
		UserID:           lookupString(credsObj, settingsObj, "user_id"),
		PrincipalType:    lookupString(credsObj, settingsObj, "principal_type"),
		PrincipalID:      lookupString(credsObj, settingsObj, "principal_id"),
		TeamID:           lookupString(credsObj, settingsObj, "team_id"),
		AgentID:          lookupString(credsObj, settingsObj, "agent_id"),
		BaseURL:          lookupString(settingsObj, credsObj, "base_url"),
		ClientVersion:    lookupString(settingsObj, credsObj, "client_version"),
		ClientIdentifier: lookupString(settingsObj, credsObj, "client_identifier"),
		UserAgent:        lookupString(settingsObj, credsObj, "user_agent"),
	}
	if v, ok := accountform.Lookup("expires_at", credsObj, settingsObj); ok {
		if exp, valid := oauthutil.ParseExpiresAt(v); valid {
			c.ExpiresAt = exp
		}
	}
	if c.BaseURL != "" {
		norm, nErr := apikey.NormalizeBaseURL(c.BaseURL)
		if nErr != nil {
			return credentials{}, status.Errorf(codes.InvalidArgument, "account %d: invalid base_url: %v", acc.GetId(), nErr)
		}
		c.BaseURL = norm
	}
	return c, nil
}

// defaultUserAgent matches `build_host_user_agent` in `grok-cli/src/env_info.rs`.
func defaultUserAgent(clientIdent, clientVer string) string {
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	}
	if clientIdent == "" {
		clientIdent = OfficialClientIdent
	}
	if clientVer == "" {
		clientVer = OfficialCLIVersion
	}
	if clientIdent == OfficialClientIdent {
		return OfficialClientIdent + "/" + clientVer + " (" + osName + "; " + arch + ")"
	}
	return clientIdent + "/" + clientVer + " " + OfficialClientIdent + "/" + clientVer + " (" + osName + "; " + arch + ")"
}

var allowedFields = []string{
	"access_token", "refresh_token", "id_token", "expires_at",
	"email", "user_id", "principal_type", "principal_id", "team_id", "agent_id",
	"base_url", "client_version", "client_identifier", "user_agent",
}

func trimStringFields(objs ...accountform.Object) *pluginv1.ValidateCredentialsResponse {
	for _, obj := range objs {
		for k, v := range obj {
			if k == "expires_at" || v == nil {
				continue
			}
			s, isStr := v.(string)
			if !isStr {
				return accountform.Invalid(accountform.FieldError(k, "pattern", k+" must be a string / "+k+" 必须是字符串"))
			}
			obj[k] = strings.TrimSpace(s)
		}
	}
	return nil
}

func normalizeObjectExpiresAt(creds accountform.Object) *pluginv1.ValidateCredentialsResponse {
	const msg = "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"
	raw, exists := creds["expires_at"]
	if !exists || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case string:
		if v == "" {
			delete(creds, "expires_at")
			return nil
		}
		if v == "0" {
			creds["expires_at"] = int64(0)
			return nil
		}
	case json.Number:
		if f, err := v.Float64(); err != nil || f < 0 || f >= math.MaxInt64 || math.Trunc(f) != f {
			return accountform.Invalid(accountform.FieldError("expires_at", "pattern", msg))
		}
		if cur, err := v.Int64(); err == nil && cur == 0 {
			return nil
		}
	case float64:
		if v == 0 {
			return nil
		}
		if v < 0 || v >= math.MaxInt64 || math.Trunc(v) != v {
			return accountform.Invalid(accountform.FieldError("expires_at", "pattern", msg))
		}
	}
	sec, ok := oauthutil.ParseExpiresAt(raw)
	if !ok {
		return accountform.Invalid(accountform.FieldError("expires_at", "pattern", msg))
	}
	if num, isNum := raw.(json.Number); isNum {
		if cur, err := num.Int64(); err == nil && cur == sec {
			return nil
		}
	}
	creds["expires_at"] = sec
	return nil
}

func fillObjectIdentity(creds accountform.Object) {
	idt := creds.Str("id_token")
	if idt == secretMask {
		idt = ""
	}
	at := creds.Str("access_token")
	if at == secretMask {
		at = ""
	}
	claims := mergeJWTIdentity(idt, at)
	for _, pair := range [][2]string{
		{"email", claims.email},
		{"user_id", claims.sub},
		{"principal_type", claims.principalType},
		{"principal_id", claims.principalID},
		{"team_id", claims.teamID},
	} {
		if creds.Str(pair[0]) == "" && pair[1] != "" {
			creds[pair[0]] = pair[1]
		}
	}
}

// ValidateCredentials implements pluginsdk.Platform.
func (p *Plugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	typ := in.GetAccountType()
	if !knownType(typ) {
		return accountform.Invalid(accountform.FieldError("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型")), nil
	}
	form, refused := accountform.DecodeForm(in)
	if refused != nil {
		return refused, nil
	}
	// Never persist raw SSO cookies in credentials or settings.
	delete(form.Creds, "sso_token")
	delete(form.Settings, "sso_token")

	if refused := form.Only(allowedFields...); refused != nil {
		return refused, nil
	}

	for _, k := range []string{"client_version", "client_identifier", "user_agent", "user_id"} {
		if v, ok := accountform.Lookup(k, form.Settings, form.Creds); ok {
			if s, isStr := v.(string); isStr {
				if field, msg := badHeaderField([2]string{k, s}); field != "" {
					return accountform.Invalid(accountform.FieldError(field, "pattern", msg)), nil
				}
			}
		}
	}

	if refused := trimStringFields(form.Creds, form.Settings); refused != nil {
		return refused, nil
	}

	if lookupString(form.Creds, form.Settings, "access_token") == "" {
		return accountform.Invalid(accountform.FieldError("access_token", "required", "access_token is required: authorize the account first / 请先完成授权以获取 access_token")), nil
	}

	for _, obj := range []accountform.Object{form.Settings, form.Creds} {
		if raw, exists := obj["base_url"]; exists && raw != nil {
			s := obj.Str("base_url")
			if s == "" {
				obj["base_url"] = ""
				continue
			}
			norm, err := apikey.NormalizeBaseURL(s)
			if err != nil {
				return accountform.Invalid(accountform.FieldError("base_url", "format", "base_url "+err.Error()+" / base_url 格式错误")), nil
			}
			obj["base_url"] = norm
		}
	}

	if refused := normalizeObjectExpiresAt(form.Creds); refused != nil {
		return refused, nil
	}
	fillObjectIdentity(form.Creds)
	if field, msg := badHeaderField([2]string{"user_id", form.Creds.Str("user_id")}); field != "" {
		return accountform.Invalid(accountform.FieldError(field, "pattern", msg)), nil
	}

	// Ensure agent_id lives in credentials as a dedicated per-account UUID v4,
	// preserving any existing or operator-provided agent_id.
	if sAgent := form.Settings.Str("agent_id"); sAgent != "" && form.Creds.Str("agent_id") == "" {
		form.Creds["agent_id"] = sAgent
	}
	delete(form.Settings, "agent_id")
	if curAgent := form.Creds.Str("agent_id"); curAgent != "" {
		if !isUUIDv4(curAgent) {
			return accountform.Invalid(accountform.FieldError("agent_id", "pattern", "agent_id must be a valid UUID v4 / agent_id 必须是合法的 UUID v4")), nil
		}
	} else {
		form.Creds["agent_id"] = newUUIDv4()
	}

	return form.Normalized(), nil
}

type jwtIdentity struct {
	sub           string
	email         string
	principalType string
	principalID   string
	teamID        string
	exp           int64
}

func decodeJWTIdentity(tok string) jwtIdentity {
	obj, ok := oauthutil.DecodeJWTClaims(tok)
	if !ok {
		return jwtIdentity{}
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	exp, _ := oauthutil.ParseExpiresAt(obj["exp"])
	return jwtIdentity{
		sub:           str("sub", "user_id"),
		email:         str("email"),
		principalType: str("principal_type", "principalType"),
		principalID:   str("principal_id", "principalId"),
		teamID:        str("team_id", "teamId"),
		exp:           exp,
	}
}

func mergeJWTIdentity(idToken, accessToken string) jwtIdentity {
	a := decodeJWTIdentity(idToken)
	b := decodeJWTIdentity(accessToken)
	return jwtIdentity{
		sub:           cmp.Or(a.sub, b.sub),
		email:         cmp.Or(a.email, b.email),
		principalType: cmp.Or(b.principalType, a.principalType),
		principalID:   cmp.Or(b.principalID, a.principalID),
		teamID:        cmp.Or(b.teamID, a.teamID),
		exp:           cmp.Or(b.exp, a.exp),
	}
}
