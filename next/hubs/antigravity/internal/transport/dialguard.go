package transport

import (
	"net"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

const keepAliveTimeout = 30 * time.Second

// dialPolicy carries the pool options every outbound dial must honor.
type dialPolicy struct {
	allowPrivateTarget bool
	allowPrivateProxy  bool
	insecureSkipVerify bool
	rewriteProxyAddr   func(string) string
}

func newDialPolicy(opts PoolOptions) dialPolicy {
	policy := dialPolicy{
		allowPrivateTarget: opts.AllowPrivate,
		allowPrivateProxy:  opts.AllowPrivate || opts.AllowPrivateProxy,
	}
	if opts.AllowPrivate {
		policy.insecureSkipVerify = opts.InsecureSkipVerifyForTest
		policy.rewriteProxyAddr = opts.ProxyDialAddrForTest
	}
	return policy
}

func guardedDialer(allowPrivate bool) *net.Dialer {
	return crypto.NewGuardedDialer(dialTimeout, keepAliveTimeout, allowPrivate)
}
