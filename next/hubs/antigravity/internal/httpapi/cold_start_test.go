package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

// fakeAgySlowStartScript reads its token file when it starts and stores it again, with a fresh access token, before it
// answers initialize. Its /usage takes longer than that.
const fakeAgySlowStartScript = `#!/usr/bin/env python3
import json, os, sys, time
tok = os.path.join(os.environ["HOME"], ".gemini", "antigravity-cli", "antigravity-oauth-token")
if sys.argv[1] == "-p":
    time.sleep(1.5)
    print(json.dumps({"command": {"data": {"groups": [{"displayName": "Gemini", "buckets": [{"window": "5h", "remainingFraction": 0.5, "resetTime": "2030-01-01T00:00:00Z"}]}]}}}))
    sys.exit(0)
with open(tok) as f: doc = json.load(f)
open(os.path.join(os.environ["HOME"], "started"), "w").close()
for line in sys.stdin:
    m = json.loads(line)
    time.sleep(1)
    doc["token"]["access_token"] = "at_refreshed"
    with open(tok, "w") as f: json.dump(doc, f)
    time.sleep(1.5)
    print(json.dumps({"jsonrpc": "2.0", "id": m.get("id"), "result": {}}), flush=True)
`

// The account is authorized again while a worker of its former credentials still starts, and its usage is queried at
// once. The former process must not get its token into the database through that query.
func TestDBOverwriteByColdStartAndUsage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bin := filepath.Join(t.TempDir(), "agy")
	agytest.WriteExecutable(t, bin, fakeAgySlowStartScript)
	env := setupTestHubWithOptions(t, hubOptions{agyBin: bin})
	acc := env.addAccount(t, "x", func(in *store.UpsertAccountInput) { in.Tokens.RefreshToken = "rt-OLD" })
	id := acc.Account.ID
	oldDone := make(chan int, 1)
	go func() {
		st, _, _ := env.generate(t, acc.AccountAPIKey)
		oldDone <- st
	}()
	eventually(t, "the cold start", func() bool {
		_, err := os.Stat(filepath.Join(acp.AccountDir(env.stateDir, id), "started"))
		return err == nil
	})
	err := env.eng.ChangeAccount(id, engine.CredentialsUpdated, func() (bool, error) {
		_, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
			AccountID: id, Name: "x", Email: "x@example.com",
			Tokens: store.TokenPayload{AccessToken: "at_NEW", RefreshToken: "rt-NEW", ExpiresAt: time.Now().Add(time.Hour).Unix()},
		})
		return true, err
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, raw := doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/refresh-usage", env.srv.URL, id), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Errorf("refresh-usage = %d %s", st, raw)
	}
	if st := <-oldDone; st != http.StatusServiceUnavailable {
		t.Errorf("request from before the change = %d, want 503", st)
	}
	after, err := env.eng.LoadAccount(ctx, id)
	if err != nil || after.Tokens.RefreshToken != "rt-NEW" {
		t.Fatalf("stored refresh token %q, %v", after.Tokens.RefreshToken, err)
	}
}
