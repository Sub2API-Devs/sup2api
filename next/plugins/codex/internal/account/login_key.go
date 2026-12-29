package account

import (
	"context"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// KeyVerifyPath is the admin route verifying a per-account Codex Hub API key (cxh_ak_...).
const KeyVerifyPath = "/auth/key/verify"

// KeyVerifyResponse answers POST /auth/key/verify.
type KeyVerifyResponse struct {
	Credentials Credentials `json:"credentials"`
}

// HandleKeyVerify verifies a Codex Hub account API key (cxh_ak_...) against
// GET <hub>/api/v1/account/info and returns the account's credentials. It only reads: nothing is
// stored for account_id until the account itself is saved.
func (s *Service) HandleKeyVerify(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.hub.HandleKeyVerify(ctx, req, subhubclient.HubAccountInfoPath, func(self subhubclient.AccountSelf, key string) any {
		return KeyVerifyResponse{Credentials: parseAccountViewCredentials(gjson.ParseBytes(self.Data), key, s.now())}
	})
}
