// Package grokbuild implements the grok-build plugin: Grok Build account types
// for the built-in openai platform and the grok_media platform. Every request
// goes to a grok-hub, which signs the accounts in, keeps their tokens and
// talks to xAI. The plugin stores only an account's key and its grok-hub id.
package grokbuild

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	Version = "0.4.0"

	TypeOAuth  = "grok_oauth"
	TypeDevice = "grok_device"
	TypeSSO    = "grok_sso"

	DefaultTestModel  = "grok-4.6"
	defaultVideoModel = "grok-imagine-video"
	defaultVoiceModel = "grok-voice"

	ProtocolResponses         = "openai.responses"
	ProtocolChat              = "openai.chat"
	ProtocolImages            = "openai.images"
	ProtocolVideosGenerations = "grok_media.videos_generations"
	ProtocolVideosEdits       = "grok_media.videos_edits"
	ProtocolVideosExtensions  = "grok_media.videos_extensions"
	ProtocolVideosStatus      = "grok_media.videos_status"
	ProtocolAudioTTS          = "grok_media.audio_tts"
	ProtocolAudioSTT          = "grok_media.audio_stt"
)

func knownType(typ string) bool {
	return typ == TypeOAuth || typ == TypeDevice || typ == TypeSSO
}

// Plugin is the grok-build plugin instance.
type Plugin struct {
	*pluginsdk.Router
	hostRef          atomic.Pointer[pluginsdk.Host]
	connection       atomic.Pointer[Connection]
	now              func() time.Time
	fixedNowUnixNano atomic.Int64

	sessions   *subhubclient.AuthSessionStore
	bindings   *subhubclient.BindingStore
	gate       *subhubclient.ModelGate
	issues     *subhubclient.AccountIssueStore
	syncer     *subhubclient.Syncer
	classifier *subhubclient.Classifier
	remote     *subhubclient.RemoteSettingsCache[RemoteSettings]
}

// The optional interfaces the core finds by type assertion.
var (
	_ pluginsdk.Platform                 = (*Plugin)(nil)
	_ pluginsdk.UpstreamBuilder          = (*Plugin)(nil)
	_ pluginsdk.ModelLister              = (*Plugin)(nil)
	_ pluginsdk.ModelResolver            = (*Plugin)(nil)
	_ pluginsdk.ModelAvailabilityChecker = (*Plugin)(nil)
	_ pluginsdk.QuotaReader              = (*Plugin)(nil)
	_ pluginsdk.SettingsValidator        = (*Plugin)(nil)
	_ pluginsdk.EventHandler             = (*Plugin)(nil)
)

// New constructs the grok-build plugin.
func New(_ []byte) (*Plugin, error) {
	p := &Plugin{Router: pluginsdk.NewRouter(), now: time.Now}
	p.fixedNowUnixNano.Store(math.MinInt64)
	p.connection.Store(&Connection{})
	p.sessions = subhubclient.NewAuthSessionStore(p.host)
	p.bindings = subhubclient.NewBindingStore(p.host)
	p.gate = subhubclient.NewModelGate(p.host, "")
	p.issues = subhubclient.NewAccountIssueStore(p.host, "")
	p.syncer = &subhubclient.Syncer{
		Identity: HubIdentity, Host: p.host, Bindings: p.bindings,
		Connection: p.savedConnection, AfterEvent: p.afterAccountEvent,
	}
	p.classifier = &subhubclient.Classifier{Identity: HubIdentity, ModelGate: p.gate, Issues: p.issues}
	p.remote = subhubclient.NewRemoteSettingsCache(p.fetchRemoteSettings)
	p.registerRoutes()
	return p, nil
}

func (p *Plugin) registerRoutes() {
	for path, handler := range map[string]pluginsdk.HandlerFunc{
		subhubclient.HubTestRoutePath: p.handleHubTest,
		"/account/remote":             p.handleAccountRemote,
		"/account/import-legacy":      p.handleImportLegacy,
		"/auth/oauth/start":           p.handleOAuthStart,
		"/auth/oauth/exchange":        p.handleOAuthExchange,
		"/auth/device/start":          p.handleDeviceStart,
		"/auth/device/poll":           p.handleDevicePoll,
		"/auth/sso/convert":           p.handleSSOConvert,
		"/auth/key/verify":            p.handleKeyVerify,
		"/billing/probe":              p.handleBillingProbe,
	} {
		p.Handle(http.MethodPost, path, p.signedIn(handler))
	}
	p.Handle(http.MethodGet, hubSettingsRoute, p.signedIn(p.handleGetHubSettings))
	p.Handle(http.MethodPut, hubSettingsRoute, p.signedIn(p.handlePutHubSettings))
}

// signedIn answers for a call without a user or before Init.
func (p *Plugin) signedIn(next pluginsdk.HandlerFunc) pluginsdk.HandlerFunc {
	return func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		if req.GetCaller().GetUserId() <= 0 {
			return pluginsdk.Unauthenticated(), nil
		}
		if p.host() == nil {
			return pluginsdk.Unavailable("the plugin is not ready / 插件尚未就绪"), nil
		}
		return next(ctx, req)
	}
}

// Init implements pluginsdk.Initializer.
func (p *Plugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.hostRef.Store(&h)
	return nil
}

// host is nil before Init.
func (p *Plugin) host() pluginsdk.Host {
	if h := p.hostRef.Load(); h != nil {
		return *h
	}
	return nil
}

func (p *Plugin) log() *slog.Logger {
	if h := p.host(); h != nil && h.Logger() != nil {
		return h.Logger()
	}
	return slog.New(slog.DiscardHandler)
}

func (p *Plugin) currentTime() time.Time {
	if ns := p.fixedNowUnixNano.Load(); ns != math.MinInt64 {
		return time.Unix(0, ns).UTC()
	}
	return p.now()
}

// CheckModelAvailability implements pluginsdk.ModelAvailabilityChecker: a
// model whose quota is used up on an account is skipped there until it resets.
func (p *Plugin) CheckModelAvailability(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return p.gate.EvaluateCandidates(ctx, in, p.currentTime()), nil
}

// ClassifyError implements pluginsdk.Platform. grok-hub has already told apart
// whose fault a failure is.
func (p *Plugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return p.classifier.Classify(ctx, in, p.currentTime()), nil
}
