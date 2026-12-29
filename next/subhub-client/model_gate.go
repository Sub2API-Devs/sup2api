package subhubclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// KVModelCooldownNamespace is the default namespace of ModelGate.
const KVModelCooldownNamespace = "model_cooldown"

const (
	// gateNegativeTTL is how long a model read as free is not read again:
	// the longest a cooldown recorded on another node goes unseen here.
	gateNegativeTTL = 2 * time.Second
	// gateReadTimeout keeps an availability check far below the core's 1
	// second budget: a check that misses it stops the core from asking the
	// whole plugin for 10 seconds.
	gateReadTimeout = 300 * time.Millisecond

	maxGateModelBytes  = 256
	maxGateReasonBytes = 200
)

// ModelGate blocks single models of an account while their quota is used up;
// the account's other models stay in use. Cooldowns are kept in the process
// and in Host.KV, where the other nodes find them. It never calls the hub.
//
// A block is trusted until it ends: one cleared on another node ends here only
// at its own time. A model is free when nothing is known, also when the KV
// cannot be read.
type ModelGate struct {
	host HostFunc
	ns   string
	now  func() time.Time
	memo *memo[gateKey, gateEntry]
}

type gateKey struct {
	account int64
	model   string
}

// gateEntry is a cooldown; the zero one means the model is free.
type gateEntry struct {
	Until  int64  `json:"until"` // unix seconds
	Reason string `json:"reason,omitempty"`
}

// NewModelGate returns a gate keeping its cooldowns in namespace
// (KVModelCooldownNamespace when empty).
func NewModelGate(host HostFunc, namespace string) *ModelGate {
	if namespace == "" {
		namespace = KVModelCooldownNamespace
	}
	return &ModelGate{host: host, ns: namespace, now: time.Now, memo: newMemo[gateKey, gateEntry](memoMaxEntries)}
}

func newGateKey(accountID int64, model string) (gateKey, bool) {
	k := gateKey{account: accountID, model: strings.TrimSpace(model)}
	return k, accountID > 0 && k.model != ""
}

func gatePrefix(accountID int64) string { return strconv.FormatInt(accountID, 10) + "/" }

func (k gateKey) kvKey() string {
	model := k.model
	if len(model) > maxGateModelBytes {
		sum := sha256.Sum256([]byte(model))
		model = "sha256:" + hex.EncodeToString(sum[:])
	}
	return gatePrefix(k.account) + model
}

// RecordCooldown blocks model on the account until then. This process knows at
// once, the other nodes within two seconds; a failed KV write is logged and
// leaves the block to this process.
func (g *ModelGate) RecordCooldown(ctx context.Context, accountID int64, model string, until time.Time, reason string) {
	now := g.now()
	k, ok := newGateKey(accountID, model)
	if !ok || !until.After(now) {
		return
	}
	if limit := now.Add(maxRecovery); until.After(limit) {
		until = limit
	}
	e := gateEntry{Until: ceilUnix(until), Reason: textutil.Clip(reason, maxGateReasonBytes)}
	g.memo.set(k, e, time.Unix(e.Until, 0), now)
	kv, err := g.host.kv()
	if err == nil {
		raw, _ := json.Marshal(e)
		// The KV counts whole seconds and drops the rest.
		err = kv.Set(ctx, g.ns, k.kvKey(), raw, until.Sub(now)+time.Second)
	}
	if err != nil {
		g.host.warn(ctx, "write the model cooldown", "account_id", accountID, "model", k.model, "error", err.Error())
	}
}

// ClearCooldown unblocks model on the account.
func (g *ModelGate) ClearCooldown(ctx context.Context, accountID int64, model string) error {
	k, ok := newGateKey(accountID, model)
	if !ok {
		return nil
	}
	kv, err := g.host.kv()
	if err == nil {
		err = kv.Delete(ctx, g.ns, k.kvKey())
	}
	// After the KV: see memo.
	g.memo.delete(k)
	return err
}

// ClearAccount unblocks every model of the account.
func (g *ModelGate) ClearAccount(ctx context.Context, accountID int64) error {
	if accountID <= 0 {
		return nil
	}
	kv, err := g.host.kv()
	if err == nil {
		err = deletePrefix(ctx, kv, g.ns, gatePrefix(accountID))
	}
	g.memo.deleteFunc(func(k gateKey) bool { return k.account == accountID })
	return err
}

// Check reports whether model is blocked on the account at nowUnix (now when
// 0), until when and why.
func (g *ModelGate) Check(ctx context.Context, accountID int64, model string, nowUnix int64) (blocked bool, retryAtUnix int64, reason string) {
	k, ok := newGateKey(accountID, model)
	if !ok {
		return false, 0, ""
	}
	if nowUnix <= 0 {
		nowUnix = g.now().Unix()
	}
	e := g.lookup(ctx, []gateKey{k})[k]
	if e.Until <= nowUnix {
		return false, 0, ""
	}
	return true, e.Until, e.Reason
}

// EvaluateCandidates answers PlatformService.CheckModelAvailability: every
// candidate once, in order. The models not known here are read in one batch.
func (g *ModelGate) EvaluateCandidates(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest, now time.Time) *pluginv1.CheckModelAvailabilityResponse {
	nowUnix := in.GetNowUnix()
	if nowUnix <= 0 {
		nowUnix = now.Unix()
	}
	keys := make([]gateKey, 0, len(in.GetCandidates()))
	for _, c := range in.GetCandidates() {
		if k, ok := newGateKey(c.GetAccountId(), c.GetModel()); ok {
			keys = append(keys, k)
		}
	}
	entries := g.lookup(ctx, keys)
	out := &pluginv1.CheckModelAvailabilityResponse{Results: make([]*pluginv1.ModelAvailability, 0, len(in.GetCandidates()))}
	for _, c := range in.GetCandidates() {
		r := &pluginv1.ModelAvailability{AccountId: c.GetAccountId(), Model: c.GetModel(), State: pluginv1.ModelAvailability_AVAILABLE}
		k, _ := newGateKey(c.GetAccountId(), c.GetModel())
		if e := entries[k]; e.Until > nowUnix {
			r.State, r.Reason, r.RetryAtUnix = pluginv1.ModelAvailability_UNAVAILABLE, CodeModelQuotaExhausted, e.Until
		}
		out.Results = append(out.Results, r)
	}
	return out
}

// lookup returns the entries of keys, reading those the process does not
// know in one batch.
func (g *ModelGate) lookup(ctx context.Context, keys []gateKey) map[gateKey]gateEntry {
	now := g.now()
	out := make(map[gateKey]gateEntry, len(keys))
	var missing []gateKey
	var epochs []uint64
	for _, k := range keys {
		if _, done := out[k]; done {
			continue
		}
		e, epoch, ok := g.memo.get(k, now)
		if !ok {
			missing, epochs = append(missing, k), append(epochs, epoch)
		}
		out[k] = e
	}
	if len(missing) == 0 {
		return out
	}
	values, err := g.read(ctx, missing)
	if err != nil {
		if ctx.Err() != nil {
			return out // says nothing about the KV
		}
		g.host.warn(ctx, "read the model cooldowns", "models", len(missing), "error", err.Error())
		values = make([]pluginsdk.KVValue, len(missing))
	}
	for i, k := range missing {
		e, until := decodeGateEntry(values[i], now)
		g.memo.observe(k, e, epochs[i], until, now)
		out[k] = e
	}
	return out
}

func (g *ModelGate) read(ctx context.Context, keys []gateKey) ([]pluginsdk.KVValue, error) {
	kv, err := g.host.kv()
	if errors.Is(err, pluginsdk.ErrHostNotReady) {
		return make([]pluginsdk.KVValue, len(keys)), nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.kvKey()
	}
	ctx, cancel := context.WithTimeout(ctx, gateReadTimeout)
	defer cancel()
	return getMany(ctx, kv, g.ns, names)
}

// decodeGateEntry is the cooldown in v and how long the process keeps it.
func decodeGateEntry(v pluginsdk.KVValue, now time.Time) (gateEntry, time.Time) {
	var e gateEntry
	if v.Found && json.Unmarshal(v.Value, &e) == nil && e.Until > now.Unix() {
		return e, time.Unix(e.Until, 0)
	}
	return gateEntry{}, now.Add(gateNegativeTTL)
}
