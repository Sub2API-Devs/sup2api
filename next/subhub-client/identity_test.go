package subhubclient

import (
	"bytes"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

func TestIdentityNames(t *testing.T) {
	if got := legacyID.ServiceName(); got != "codex-hub" {
		t.Errorf("service name %q", got)
	}
	for want, got := range map[string]string{
		"X-Codex-Hub-Gateway-Sig":         legacyID.HeaderGatewaySig(),
		"X-Codex-Hub-Gateway-Sig-V2":      legacyID.HeaderGatewaySigV2(),
		"X-Codex-Hub-Verify-Key-Hash":     legacyID.HeaderVerifyKeyHash(),
		"X-Codex-Hub-Request-Id":          legacyID.HeaderRequestID(),
		"X-Codex-Hub-Client-Protocol":     legacyID.HeaderClientProtocol(),
		"X-Codex-Hub-Session-Fingerprint": legacyID.HeaderSessionFingerprint(),
		"X-Codex-Hub-Upstream-Model":      legacyID.HeaderUpstreamModel(),
		"X-Codex-Hub-Endpoint":            legacyID.HeaderEndpoint(),
		"X-Codex-Hub-Api-Key-Id":          legacyID.HeaderAPIKeyID(),
		"X-Codex-Hub-User-Id":             legacyID.HeaderUserID(),
		"X-Codex-Hub-Is-Probe":            legacyID.HeaderIsProbe(),
		"X-Codex-Hub-Account-Id":          legacyID.HeaderAccountID(),
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// Values that together exceed one batch read are read in smaller ones, in
// order.
func TestGetManySplitsLargeValues(t *testing.T) {
	kv := newFakeKV()
	keys := []string{"a", "b", "c"}
	for i := range 100 {
		keys = append(keys, "k"+accountKVKey(int64(i)))
	}
	for _, k := range keys {
		if err := kv.Set(t.Context(), "ns", k, append([]byte(k+":"), bytes.Repeat([]byte("x"), 60<<10)...), 0); err != nil {
			t.Fatal(err)
		}
	}
	values, err := getMany(t.Context(), kv, "ns", keys)
	if err != nil || len(values) != len(keys) || 60<<10*len(keys) <= protocol.KVBatchMaxBytes {
		t.Fatalf("%d values, %v", len(values), err)
	}
	for i, k := range keys {
		if !bytes.HasPrefix(values[i].Value, []byte(k+":")) {
			t.Errorf("value %d is not %s's", i, k)
		}
	}
}
