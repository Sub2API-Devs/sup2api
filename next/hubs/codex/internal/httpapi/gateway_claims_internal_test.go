package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type fixedAdminKeys []string

func (k fixedAdminKeys) ListActiveAdminKeyHashes(context.Context) ([]string, error) { return k, nil }

// Every data-plane call takes its caller claims from extractDataplaneHeaders.
func TestDataplaneAcceptsBothGatewaySignatureVersions(t *testing.T) {
	t.Parallel()
	const adminKey, accountKey = "cxh_adm_synthetic", "cxh_ak_synthetic"
	id := identity.CodexIdentity
	s := &Server{gwSig: hubhttp.NewGatewaySigVerifier(id, fixedAdminKeys{crypto.HashToken(adminKey)})}
	p := &authz.Principal{Kind: authz.PrincipalAccountKey, AccountID: 7, APIKeyID: 42, RawToken: accountKey}
	v1 := hubhttp.ComputeGatewaySigV1(id.GatewaySigV1Tag, adminKey, accountKey, true)
	v2 := hubhttp.ComputeGatewaySigV2(id.GatewaySigV2Tag, adminKey, accountKey, true, 7001, 8002)

	for _, tc := range []struct {
		name, user, key string
		sig             map[string]string
		trusted         bool
	}{
		{"v1 of codex 0.9.7", "7001", "8002", map[string]string{"X-Codex-Hub-Gateway-Sig": v1}, true},
		{"v2", "7001", "8002", map[string]string{"X-Codex-Hub-Gateway-Sig-V2": v2}, true},
		{"both", "7001", "8002", map[string]string{"X-Codex-Hub-Gateway-Sig": v1, "X-Codex-Hub-Gateway-Sig-V2": v2}, true},
		{"v2 with a forged user", "7009", "8002", map[string]string{"X-Codex-Hub-Gateway-Sig-V2": v2}, false},
		{"v2 with a forged API key", "7001", "8009", map[string]string{"X-Codex-Hub-Gateway-Sig-V2": v2}, false},
		{"valid v1 beside a forged v2", "7009", "8002", map[string]string{"X-Codex-Hub-Gateway-Sig": v1, "X-Codex-Hub-Gateway-Sig-V2": v2}, false},
	} {
		h := http.Header{}
		h.Set("X-Codex-Hub-User-Id", tc.user)
		h.Set("X-Codex-Hub-Api-Key-Id", tc.key)
		h.Set("X-Codex-Hub-Is-Probe", "1")
		h.Set("X-Codex-Hub-Session-FP", "probe-1")
		for name, sig := range tc.sig {
			h.Set(name, sig)
		}
		clean, meta, _, isProbe := s.extractDataplaneHeaders(t.Context(), h, p)
		if len(clean) != 0 {
			t.Errorf("%s: protocol headers left for the upstream: %v", tc.name, clean)
		}
		if tc.trusted && (!isProbe || meta.UserID != 7001 || meta.APIKeyID != 8002) {
			t.Errorf("%s: probe %v, meta %+v; want the signed claims", tc.name, isProbe, meta)
		}
		if !tc.trusted && (isProbe || meta.UserID != 0 || meta.APIKeyID != 42 || meta.SessionFingerprint != "sfp-1") {
			t.Errorf("%s: probe %v, meta %+v; want them downgraded", tc.name, isProbe, meta)
		}
	}
}
