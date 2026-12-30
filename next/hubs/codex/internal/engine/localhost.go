package engine

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

// LocalHostConfig configures a single-instance in-memory LocalHost.
type LocalHostConfig struct {
	NodeID       string
	BootID       string
	Bridge       *bridge.Client
	Accounts     AccountBackend
	Persistence  PersistenceKV
	Locker       DistributedLocker
	Clock        func() time.Time
	Logger       *slog.Logger
	RefreshOn401 func(ctx context.Context, accountID int64, failedAccessToken string) (*AccountCredentials, error)
	RefreshQuota func(ctx context.Context, accountID int64) error
	EnqueueQuota func(accountID int64, snap QuotaSnapshotUpdate)
	// DirectForbidden reports whether background work must leave an account with this proxy URL alone.
	DirectForbidden func(proxyURL string) bool
}

// LocalHost implements pluginsdk.Host natively in memory at 0ms for single-instance codex-hub,
// with optional Valkey DB 1 write-through/preload for durable runtime namespaces.
type LocalHost struct {
	info            pluginsdk.HostInfo
	log             *slog.Logger
	clock           func() time.Time
	kv              *localKV
	lockTable       *LocalLockTable
	sdkLocks        pluginsdk.Locks
	lockCloseFn     func()
	accounts        AccountBackend
	bridge          *bridge.Client
	client          *localHostClient
	refreshOn401    func(ctx context.Context, accountID int64, failedAccessToken string) (*AccountCredentials, error)
	refreshQuota    func(ctx context.Context, accountID int64) error
	enqueueQuota    func(accountID int64, snap QuotaSnapshotUpdate)
	directForbidden func(proxyURL string) bool
}

// NewLocalHost constructs a LocalHost ready for Preload and Simulator initialization.
func NewLocalHost(cfg LocalHostConfig) (*LocalHost, error) {
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	nodeID := cmp.Or(strings.TrimSpace(cfg.NodeID), "codex-hub-local")
	bootID := cmp.Or(strings.TrimSpace(cfg.BootID), "boot-local")

	lockTable := NewLocalLockTable(clock)
	sdkLocks, closeLocks, err := buildDirectSDKLocks(nodeID, bootID, lockTable, cfg.Locker)
	if err != nil {
		return nil, err
	}

	h := &LocalHost{
		info: pluginsdk.HostInfo{
			NodeID:         nodeID,
			BootID:         bootID,
			HostVersion:    "0.3.21",
			HostAPIVersion: protocol.HostAPIVersion,
		},
		log:             log,
		clock:           clock,
		kv:              newLocalKV(clock, cfg.Persistence),
		lockTable:       lockTable,
		sdkLocks:        sdkLocks,
		lockCloseFn:     closeLocks,
		accounts:        cfg.Accounts,
		bridge:          cfg.Bridge,
		refreshOn401:    cfg.RefreshOn401,
		refreshQuota:    cfg.RefreshQuota,
		enqueueQuota:    cfg.EnqueueQuota,
		directForbidden: cfg.DirectForbidden,
	}
	if h.directForbidden == nil {
		h.directForbidden = func(string) bool { return false }
	}
	h.client = &localHostClient{host: h}
	return h, nil
}

// Preload populates durable KV keys from PersistenceKV (Valkey DB 1) when configured.
func (h *LocalHost) Preload(ctx context.Context) error {
	if h == nil || h.kv == nil {
		return nil
	}
	return h.kv.Preload(ctx)
}

// SweepExpired evicts expired in-memory KV entries and empty namespace maps as of now.
func (h *LocalHost) SweepExpired(now time.Time) int {
	if h == nil || h.kv == nil {
		return 0
	}
	if h.lockTable != nil {
		h.lockTable.SweepExpired(now)
	}
	return h.kv.SweepExpired(now)
}

// Close releases the in-memory lock adapter resources.
func (h *LocalHost) Close() error {
	if h != nil && h.lockCloseFn != nil {
		h.lockCloseFn()
	}
	return nil
}

// SetBridge updates the bound bridge.Client.
func (h *LocalHost) SetBridge(b *bridge.Client) {
	if h != nil {
		h.bridge = b
	}
}

// LockTable returns the underlying 0ms in-process mutex/lease table.
func (h *LocalHost) LockTable() *LocalLockTable { return h.lockTable }

func (h *LocalHost) Info() pluginsdk.HostInfo             { return h.info }
func (h *LocalHost) Logger() *slog.Logger                 { return h.log }
func (h *LocalHost) KV() pluginsdk.KV                     { return h.kv }
func (h *LocalHost) Locks() pluginsdk.Locks               { return h.sdkLocks }
func (h *LocalHost) Client() pluginv1.HostServiceClient   { return h.client }
func (h *LocalHost) Egress() pluginv1.EgressServiceClient { return nil }
func (h *LocalHost) EgressInstalled() bool                { return false }
func (h *LocalHost) Tasks() pluginsdk.Tasks               { return noopTasks{} }

func (h *LocalHost) Log(_ context.Context, level slog.Level, msg string, attrs map[string]string) error {
	args := make([]any, 0, len(attrs)*2)
	for k, v := range attrs {
		args = append(args, k, v)
	}
	h.log.Log(context.Background(), level, msg, args...)
	return nil
}

// Publish is a validated local no-op (single node = zero cross-node cache invalidation needed).
func (h *LocalHost) Publish(_ context.Context, topic string, payload []byte) error {
	if !pluginsdk.ValidBroadcastTopic(topic) {
		return status.Errorf(codes.InvalidArgument, "invalid broadcast topic %q", topic)
	}
	if len(payload) > pluginsdk.MaxBroadcastPayload {
		return status.Errorf(codes.InvalidArgument, "broadcast payload exceeds %d bytes", pluginsdk.MaxBroadcastPayload)
	}
	return nil
}

func (h *LocalHost) SealSecret(_ context.Context, _ string, _ []byte) ([]byte, error) {
	return nil, status.Error(codes.Unimplemented, "SealSecret not used in codex-hub LocalHost")
}

func (h *LocalHost) OpenSecret(_ context.Context, _ string, _ []byte) ([]byte, error) {
	return nil, status.Error(codes.Unimplemented, "OpenSecret not used in codex-hub LocalHost")
}

func (h *LocalHost) SendPluginRequest(_ context.Context, _ *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	return nil, status.Error(codes.Unimplemented, "SendPluginRequest not used in codex-hub LocalHost")
}

func (h *LocalHost) ResolveProxyTicket(_ context.Context, _ string) (*pluginv1.AccountProxy, error) {
	return nil, status.Error(codes.Unimplemented, "ResolveProxyTicket not used in codex-hub LocalHost")
}

func (h *LocalHost) PriceUsage(_ context.Context, _ pluginsdk.PriceUsage) (*pluginsdk.PriceQuote, error) {
	return &pluginsdk.PriceQuote{Priced: false, Reason: "no_price"}, nil
}

func (h *LocalHost) DSN(_ context.Context) (*pluginsdk.DSNInfo, error) {
	return nil, status.Error(codes.Unimplemented, "DSN not used in codex-hub LocalHost")
}

func (h *LocalHost) DB(_ context.Context) (*gorm.DB, error) {
	return nil, status.Error(codes.Unimplemented, "DB not used in codex-hub LocalHost")
}

func (h *LocalHost) AuthzCheck(_ context.Context, _ int64, _ string) (bool, error) {
	return true, nil
}

func (h *LocalHost) LedgerCredit(_ context.Context, _ pluginsdk.LedgerChange) (*pluginsdk.LedgerResult, error) {
	return nil, status.Error(codes.Unimplemented, "LedgerCredit not used in codex-hub LocalHost")
}

func (h *LocalHost) LedgerDebit(_ context.Context, _ pluginsdk.LedgerChange) (*pluginsdk.LedgerResult, error) {
	return nil, status.Error(codes.Unimplemented, "LedgerDebit not used in codex-hub LocalHost")
}

func (h *LocalHost) ListAccounts(ctx context.Context, q pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	if h.accounts == nil {
		return nil, "", nil
	}
	list, err := h.accounts.ListAccounts(ctx)
	if err != nil {
		return nil, "", err
	}
	slices.SortFunc(list, func(a, b AccountRuntimeInfo) int { return cmp.Compare(a.ID, b.ID) })

	var cursorID int64
	if strings.TrimSpace(q.Cursor) != "" {
		cursorID, _ = strconv.ParseInt(strings.TrimSpace(q.Cursor), 10, 64)
	}
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	filterType := strings.TrimSpace(q.Type)

	out := make([]pluginsdk.AccountSummary, 0, min(len(list), limit))
	nextCursor := ""
	for _, item := range list {
		if item.ID <= cursorID {
			continue
		}
		typ := NormalizeAccountType(item.AuthType)
		if filterType != "" && typ != filterType {
			continue
		}
		en := item.IsEnabled() && !h.directForbidden(item.ProxyURL)
		st := resolveHostAccountStatus(item.Status)
		if !q.IncludeInactive && (!en || st != "active") {
			continue
		}
		if len(out) >= limit {
			nextCursor = strconv.FormatInt(out[len(out)-1].ID, 10)
			break
		}
		out = append(out, pluginsdk.AccountSummary{
			ID:           item.ID,
			Name:         item.Name,
			Type:         typ,
			Status:       st,
			Enabled:      en,
			SettingsJSON: item.SettingsJSON(),
		})
	}
	return out, nextCursor, nil
}

func (h *LocalHost) Account(ctx context.Context, accountID int64) (*pluginv1.Account, error) {
	if accountID <= 0 {
		return nil, status.Error(codes.InvalidArgument, "account_id must be positive")
	}
	if h.accounts == nil {
		return nil, status.Error(codes.NotFound, "account not found")
	}
	info, err := h.accounts.GetAccount(ctx, accountID)
	if err != nil || info == nil {
		if errors.Is(err, ErrAccountNotFound) || info == nil {
			return nil, status.Error(codes.NotFound, "account not found")
		}
		return nil, err
	}
	return info.ToProtoAccount(), nil
}

type noopTasks struct{}

func (noopTasks) Sync(context.Context, []pluginsdk.Task) error                           { return nil }
func (noopTasks) Upsert(context.Context, pluginsdk.Task) error                           { return nil }
func (noopTasks) Delete(context.Context, string) error                                   { return nil }
func (noopTasks) List(context.Context) ([]pluginsdk.Task, error)                         { return nil, nil }
func (noopTasks) Enqueue(context.Context, string, any, ...pluginsdk.EnqueueOption) error { return nil }

var _ pluginsdk.Host = (*LocalHost)(nil)
