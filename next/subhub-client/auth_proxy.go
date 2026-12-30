package subhubclient

import (
	"cmp"
	"context"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// KVAuthProxiedNamespace holds the keys of the hub accounts authorized
// through a proxy a short while ago, by their hash.
const KVAuthProxiedNamespace = "subhub_auth_proxied"

// authProxiedTTL is how long an open account form may take to be saved.
const authProxiedTTL = 2 * time.Hour

// noteProxy remembers whether the hub account of an answer has got the proxy
// of the open form. When the account is saved without one after that, the hub
// has to forget it (Syncer.dropAuthProxy); a key that was only pasted leaves
// the hub's account as it is.
func (c *AuthCall) noteProxy(ctx context.Context, r *pluginv1.ExecutionHTTPResponse) {
	key := c.authorizedKey(r.GetBody())
	if key == "" || c.proxyURL == "" && !c.withoutProxy {
		return
	}
	client := c.flow.Client
	kv, err := HostFunc(client.Host).kv()
	switch {
	case err != nil:
	case c.proxyURL != "":
		err = kv.Set(ctx, KVAuthProxiedNamespace, NormalizeKeyHash(key), []byte("1"), authProxiedTTL)
	default:
		err = kv.Delete(ctx, KVAuthProxiedNamespace, NormalizeKeyHash(key))
	}
	client.warn(ctx, "remember the proxy of an authorization", c.Account.GetId(), err)
}

// authorizedKey is the key of the account an answer is about, "" for the
// answer to a step before there is one.
func (c *AuthCall) authorizedKey(body []byte) string {
	data := parseObject(UnwrapData(body))
	key := cmp.Or(data.text("account_api_key"), parseObject(data["account"]).text("account_api_key"))
	if key = CleanSecret(key); key == "" && accountOf(body).RemoteAccountID > 0 {
		key = c.key
	}
	return key
}

// dropAuthProxy adds clear_proxy to the patch of an account, new or edited,
// that was saved without a proxy after it had been authorized through one. An
// authorization that ends with the same key changes no field of the account, so
// any update passed on counts. Without the marker of noteProxy the hub keeps
// its proxy: an account may have one there that the core never knew of.
func (s *Syncer) dropAuthProxy(ctx context.Context, acc *pluginv1.Account, e AccountEvent, accountKey string, patch map[string]any) (dropped bool, err error) {
	saved := e.Type == EventAccountCreated || e.Type == EventAccountUpdated
	if !saved || acc.GetProxy() != nil || accountKey == "" {
		return false, nil
	}
	kv, err := s.Host.kv()
	if err != nil {
		return false, err
	}
	_, proxied, err := kv.Get(ctx, KVAuthProxiedNamespace, NormalizeKeyHash(accountKey))
	if err != nil || !proxied {
		return false, err
	}
	patch["clear_proxy"] = true
	return true, nil
}

// forgetAuthProxy ends what dropAuthProxy found, once the hub took it.
func (s *Syncer) forgetAuthProxy(ctx context.Context, accountID int64, accountKey string) {
	kv, err := s.Host.kv()
	if err == nil {
		err = kv.Delete(ctx, KVAuthProxiedNamespace, NormalizeKeyHash(accountKey))
	}
	if err != nil {
		s.Host.warn(ctx, "forget the proxy of an authorization", "account_id", accountID, "error", err.Error())
	}
}
