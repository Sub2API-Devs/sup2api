package account

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// unmetPlugin builds no request: err is what has to be settled first.
type unmetPlugin struct {
	*fakePlatform
	err error
}

func (p unmetPlugin) BuildTestRequest(context.Context, *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	return nil, p.err
}

func (p unmetPlugin) BuildModelsRequest(context.Context, *pluginv1.BuildModelsRequestRequest) (*pluginv1.BuildModelsRequestResponse, error) {
	return nil, p.err
}

func (p unmetPlugin) BuildQuotaRequest(context.Context, *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	return nil, p.err
}

func (p unmetPlugin) BuildRefreshRequest(context.Context, *pluginv1.BuildRefreshRequestRequest) (*pluginv1.BuildRefreshRequestResponse, error) {
	return nil, p.err
}

// What a plugin wants settled first reaches the administrator in their
// language, whichever request it was asked for.
func TestPluginPreconditionIsShown(t *testing.T) {
	const en, zh = "Hub refused proxy", "Hub 拒绝了代理"
	rpc := status.Error(codes.FailedPrecondition, en+" / "+zh)
	for name, err := range map[string]error{
		"plugin runtime": core.ErrConflict.WithMessage(en + " / " + zh).WithCause(rpc), // grpcruntime's mapErr
		"bare status":    rpc,
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.withQuota(&manifest.AccountQuota{Query: true})
			e.gen.types[0].Type.Refresh = &manifest.AccountRefresh{}
			e.gen.types[0].Client = unmetPlugin{fakePlatform: e.plat, err: err}
			id := e.mkRawAccount("anthropic", "apikey", "unmet", "sk-good-key-123", true)
			for locale, want := range map[string]string{"en": en, "zh": zh} {
				call := func(method, path string, body any) (int, map[string]any) {
					code, raw := e.callCtx(core.WithLocale(t.Context(), locale), fmt.Sprintf("u%d", e.uid), method, fmt.Sprintf("/accounts/%d%s", id, path), body)
					out := map[string]any{}
					require.NoError(t, json.Unmarshal(raw, &out))
					return code, out
				}
				refused := func(code int, out map[string]any) {
					t.Helper()
					require.Equal(t, http.StatusConflict, code, out)
					require.Equal(t, map[string]any{"code": "conflict", "message": want}, out["error"])
				}

				refused(call("POST", "/test", map[string]any{}))
				var message, source string
				require.NoError(t, e.db.SQL.QueryRowContext(t.Context(),
					`SELECT last_test_message, last_test_error_source FROM accounts WHERE id = $1`, id).Scan(&message, &source))
				require.Equal(t, []string{want, "plugin"}, []string{message, source})

				refused(call("POST", "/models/fetch", nil))

				code, out := call("GET", "/quota?force=true", nil)
				require.Equal(t, http.StatusOK, code, out)
				require.Equal(t, "transient: "+want, data(out)["error"])
			}

			// A refresh is not for one reader: the plugin's words as they are.
			_, errType, msg := buildRefresh(t.Context(), e.gen.types[0], &pluginv1.BuildRefreshRequestRequest{})
			require.Equal(t, []string{store.RefreshAuthRejected, en + " / " + zh}, []string{errType, msg})
		})
	}
}
