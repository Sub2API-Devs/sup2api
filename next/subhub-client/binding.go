package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// KVHubBindingNamespace holds which hub account each account is bound to.
const KVHubBindingNamespace = "hub_binding"

// ErrAccountKeyMismatch: the account key does not belong to the remote account
// it was given with.
var ErrAccountKeyMismatch = errors.New("the account key does not belong to this remote account / 账号密钥不属于该远端账号")

// HubBinding is the hub account an account is bound to, with the hash of its
// key, which outlives the account's credentials: a deleted account is removed
// from the hub by it.
type HubBinding struct {
	RemoteAccountID int64  `json:"remote_account_id,omitempty"`
	KeyHash         string `json:"key_hash,omitempty"`
}

func (b HubBinding) known() bool { return b.RemoteAccountID > 0 || b.KeyHash != "" }

// merge is b with what it leaves open taken from prev, unless prev is about
// another key or hub account.
func (b HubBinding) merge(prev HubBinding) HubBinding {
	sameKey := b.KeyHash == "" || prev.KeyHash == "" || b.KeyHash == prev.KeyHash
	sameRemote := b.RemoteAccountID <= 0 || b.RemoteAccountID == prev.RemoteAccountID
	if !sameKey || !sameRemote {
		return b
	}
	return HubBinding{
		RemoteAccountID: max(b.RemoteAccountID, prev.RemoteAccountID, 0),
		KeyHash:         cmp.Or(b.KeyHash, prev.KeyHash),
	}
}

// BindingStore keeps the bindings in Host.KV. Write one only for an account
// that was saved: testing or authorizing in an open dialog must not rebind.
type BindingStore struct {
	host HostFunc
}

// NewBindingStore returns the store of the plugin's bindings.
func NewBindingStore(host HostFunc) *BindingStore { return &BindingStore{host: host} }

// Store updates the account's binding. An unknown remoteID (0) or key ("" or
// the mask) keeps what is known, unless the other one shows that the account
// was bound anew.
func (s *BindingStore) Store(ctx context.Context, accountID, remoteID int64, accountKey string) (HubBinding, error) {
	b := HubBinding{RemoteAccountID: max(remoteID, 0), KeyHash: NormalizeKeyHash(CleanSecret(accountKey))}
	if accountID <= 0 || !b.known() {
		return HubBinding{}, nil
	}
	prev, _, err := s.Load(ctx, accountID)
	if err != nil {
		return HubBinding{}, err
	}
	b = b.merge(prev)
	if b == prev {
		return b, nil
	}
	kv, err := s.host.kv()
	if err != nil {
		return HubBinding{}, err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return HubBinding{}, err
	}
	return b, kv.Set(ctx, KVHubBindingNamespace, accountKVKey(accountID), raw, 0)
}

// Load returns the account's binding, false when it has none.
func (s *BindingStore) Load(ctx context.Context, accountID int64) (HubBinding, bool, error) {
	all, err := s.LoadMany(ctx, []int64{accountID})
	b, ok := all[accountID]
	return b, ok, err
}

// LoadMany returns the bindings of those of accountIDs that have one.
func (s *BindingStore) LoadMany(ctx context.Context, accountIDs []int64) (map[int64]HubBinding, error) {
	out := make(map[int64]HubBinding, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	kv, err := s.host.kv()
	if err != nil {
		return out, err
	}
	keys := make([]string, len(accountIDs))
	for i, id := range accountIDs {
		keys[i] = accountKVKey(id)
	}
	values, err := getMany(ctx, kv, KVHubBindingNamespace, keys)
	if err != nil {
		return out, err
	}
	for i, v := range values {
		var b HubBinding
		if v.Found && json.Unmarshal(v.Value, &b) == nil && b.known() {
			out[accountIDs[i]] = b
		}
	}
	return out, nil
}

// Delete forgets the account's binding.
func (s *BindingStore) Delete(ctx context.Context, accountID int64) error {
	kv, err := s.host.kv()
	if err != nil {
		return err
	}
	return kv.Delete(ctx, KVHubBindingNamespace, accountKVKey(accountID))
}

// VerifyKeyHashHeaders is the header that makes the hub refuse a call on
// /accounts/:id unless the account has this key; nil when neither the key nor
// its hash is known.
func VerifyKeyHashHeaders(id Identity, rawKey, fallbackHash string) map[string]string {
	hash := NormalizeKeyHash(CleanSecret(rawKey))
	if hash == "" && isKeyHash(fallbackHash) {
		hash = NormalizeKeyHash(fallbackHash)
	}
	if hash == "" {
		return nil
	}
	return map[string]string{id.HeaderVerifyKeyHash(): hash}
}

// isKeyHash: anything else would be hashed again and never match.
func isKeyHash(s string) bool {
	return s != "" && NormalizeKeyHash(s) == strings.ToLower(strings.TrimSpace(s))
}

// AccountSelf is the hub's account an account key belongs to.
type AccountSelf struct {
	RemoteAccountID int64
	Email           string
	// Data is the whole account object, for the fields of one platform.
	Data json.RawMessage
}

// Owns returns ErrAccountKeyMismatch unless the key's account is remoteID.
func (a AccountSelf) Owns(remoteID int64) error {
	if remoteID <= 0 || a.RemoteAccountID != remoteID {
		return ErrAccountKeyMismatch
	}
	return nil
}

// HubError is a call the hub answered with a failure, or did not answer
// (Status 0).
type HubError struct {
	Status  int
	Code    string
	Message string
}

func (e *HubError) Error() string {
	return fmt.Sprintf("hub answered HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

func hubError(r *pluginv1.ExecutionHTTPResponse, secrets ...string) *HubError {
	if r.GetStatus() == 0 {
		return &HubError{Message: snippet(r.GetTransportError(), secrets...)}
	}
	code, _ := ExtractError(r.GetBody())
	return &HubError{Status: int(r.GetStatus()), Code: code, Message: failureText(r.GetBody(), secrets...)}
}

// VerifyAccountSelf asks the hub which account accountKey belongs to. Check a
// remote account id that came with the key with AccountSelf.Owns before
// binding or changing it.
func VerifyAccountSelf(ctx context.Context, h pluginsdk.Host, hubBase, accountKey string) (AccountSelf, error) {
	key := CleanSecret(accountKey)
	if key == "" || !validSecret(key) {
		return AccountSelf{}, errors.New("the account key is empty or malformed / 账号密钥为空或格式不正确")
	}
	r, err := SendJSON(ctx, h, Request{Method: http.MethodGet, URL: hubBase + HubAccountSelfPath, Bearer: key})
	if err != nil {
		return AccountSelf{}, err
	}
	if !succeeded(r) {
		return AccountSelf{}, hubError(r, key)
	}
	self := accountOf(r.GetBody())
	if self.RemoteAccountID <= 0 {
		return AccountSelf{}, errors.New("the answer has no account; check the service URL / 响应中没有账号信息，请检查服务地址")
	}
	return self, nil
}

// accountOf reads the account of an answer, at the top of its data or in
// "account".
func accountOf(body []byte) AccountSelf {
	data := UnwrapData(body)
	o := parseObject(data)
	if nested := parseObject(o["account"]); nested != nil {
		data, o = o["account"], nested
	}
	return AccountSelf{
		RemoteAccountID: max(cmp.Or(o.int("account_id"), o.int("id")), 0),
		Email:           o.text("email"),
		Data:            data,
	}
}
