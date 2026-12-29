package hubcore

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// The interfaces below are optional and independent of each other; a Provider implements the ones its platform has.

// AuthRequest carries the account options common to every authorization flow.
type AuthRequest struct {
	AccountID int64 // re-authorizes this account when positive
	ProxyURL  string
	Options   json.RawMessage // platform-specific fields
}

// AuthResult is a completed authorization.
type AuthResult struct {
	AuthType    string
	Credentials json.RawMessage
	Meta        CredentialMeta
}

// PKCEStart is a started browser authorization. State is stored encrypted until the exchange.
type PKCEStart struct {
	AuthorizeURL string
	State        []byte
	ExpiresIn    time.Duration
}

// PKCEAuthProvider authorizes accounts with a browser redirect.
type PKCEAuthProvider interface {
	StartPKCE(ctx context.Context, req AuthRequest) (PKCEStart, error)
	ExchangePKCE(ctx context.Context, req AuthRequest, state []byte, callbackURL string) (AuthResult, error)
}

// DeviceStart is a started device-code authorization.
type DeviceStart struct {
	VerificationURL string
	UserCode        string
	State           []byte
	Interval        time.Duration
	ExpiresIn       time.Duration
}

// DevicePoll is one poll of a device-code authorization. Result is nil while it is pending.
type DevicePoll struct {
	Result   *AuthResult
	Interval time.Duration
}

// DeviceAuthProvider authorizes accounts with a device code.
type DeviceAuthProvider interface {
	StartDevice(ctx context.Context, req AuthRequest) (DeviceStart, error)
	PollDevice(ctx context.Context, req AuthRequest, state []byte) (DevicePoll, error)
}

// CredentialImporter turns pasted credentials (tokens, cookies, exported files) into an authorization.
type CredentialImporter interface {
	ImportCredentials(ctx context.Context, req AuthRequest, raw []byte) (AuthResult, error)
}

// AccountLifecycleHooks lets a platform follow account changes. PurgeAccountState must drop every runtime trace
// of the account: it runs when the account is deleted or bound to another upstream identity.
type AccountLifecycleHooks interface {
	AfterAuthorize(ctx context.Context, acc AccountView) error
	AfterRefresh(ctx context.Context, acc AccountView) error
	PurgeAccountState(ctx context.Context, accountID int64) error
}

// QuotaSnapshot is an account's current quota.
type QuotaSnapshot struct {
	Windows   []QuotaWindow `json:"windows"`
	Balances  []Balance     `json:"balances,omitempty"`
	FetchedAt time.Time     `json:"fetched_at"`
}

// QuotaProvider reads quota on demand or on a schedule.
type QuotaProvider interface {
	FetchQuota(ctx context.Context, acc AccountView) (QuotaSnapshot, error)
}

// WebSocketExchange is a prepared upstream WebSocket handshake. InitialFrame, when set, replaces the client's
// first frame.
type WebSocketExchange struct {
	AccountID    int64
	ProxyURL     string
	URL          string
	Headers      []HeaderPair
	InitialFrame []byte
	OnComplete   func(ExchangeResult)
}

// WebSocketProvider serves native WebSocket calls.
type WebSocketProvider interface {
	PrepareWebSocket(ctx context.Context, in *InboundRequest) (*WebSocketExchange, error)
}

// BridgeLineObserver receives every line the supervised helper prints after its ready banner. It must not block.
type BridgeLineObserver interface {
	ObserveBridgeLine(line []byte)
}

// BackgroundWorker runs while the process holds the single-instance lease and returns when ctx ends.
type BackgroundWorker interface {
	RunBackground(ctx context.Context) error
}

// RouteScope selects the authentication of an extra route.
type RouteScope string

const (
	// RouteAdmin requires a console session or an admin key.
	RouteAdmin RouteScope = "admin"
	// RouteAccount requires an account key; the call is bound to its account.
	RouteAccount RouteScope = "account"
)

// ExtraRoute is one platform-specific endpoint. Resource and Action are checked against the RBAC policy.
type ExtraRoute struct {
	Method   string
	Path     string
	Scope    RouteScope
	Resource string
	Action   string
	Handler  http.Handler
}

// ExtraRoutesRegistrar adds platform-specific endpoints.
type ExtraRoutesRegistrar interface {
	ExtraRoutes() []ExtraRoute
}
