package usage

import (
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

const livePath = "/api/v1/usage/live"

// newAuthz is the real permission service on db, its catalog and built-in
// roles synced.
func newAuthz(t *testing.T, db *store.DB) *authz.Service {
	t.Helper()
	az := authz.New(authz.Deps{DB: db})
	require.NoError(t, az.Start(t.Context()))
	return az
}

// addRoleUser adds a user holding roles, assigned through az.
func addRoleUser(t *testing.T, db *store.DB, az *authz.Service, email string, roles ...string) int64 {
	t.Helper()
	id := testutil.InsertUser(t, db, email)
	var version int64
	require.NoError(t, db.Tx(t.Context(), func(tx *gorm.DB) error {
		var err error
		version, err = az.SetUserRoles(t.Context(), tx, 0, id, roles)
		return err
	}))
	az.Committed(t.Context(), version)
	return id
}

func addRole(t *testing.T, az *authz.Service, key string, permissions ...string) {
	t.Helper()
	_, err := az.CreateRole(t.Context(), 0, authz.CreateRoleInput{
		Key: key, Name: core.LocalizedText{"en": key, "zh": key}, PermissionKeys: permissions,
	})
	require.NoError(t, err)
}

// liveConsole mounts the usage routes of svc behind the real permission
// checks of az, and holds them to the start-up route check.
func liveConsole(t *testing.T, svc *Service, az *authz.Service) *gin.Engine {
	t.Helper()
	engine := gin.New()
	router := httpapi.NewRouter(engine, testutil.Tokens{}, az)
	svc.RegisterRoutes(router)
	require.NoError(t, httpapi.CheckRoutes(router.Routes(), httpapi.RouteRules{
		KnownKey: authz.KnownKey, StepUpKey: authz.StepUpKey,
		KnownStepUp: func(string) bool { return false }, // no usage route asks for a proof
	}))
	return engine
}

// getLive requests livePath as user (0: signed out).
func getLive(t *testing.T, h *gin.Engine, user int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), "GET", livePath, nil)
	if user != 0 {
		req.Header.Set("Authorization", "Bearer "+strconv.FormatInt(user, 10))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func requireLive(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.JSONEq(t, want, w.Body.String())
}

// Only usage:all:read opens the whole site's use, as on the operator's
// dashboard; the neighbouring permissions do not.
func TestLivePermissions(t *testing.T) {
	f := newLiveFixture(t)
	az := newAuthz(t, f.db)
	h := liveConsole(t, f.svc, az)
	addRole(t, az, "traffic_reader", "usage:all:read")
	addRole(t, az, "helpdesk", "user:read", "account:read", "usage:account:read", "balance:all:read")
	f.use(f.user, 40)
	f.use(f.other, 300)

	const site = `{"data":{"live":{"rpm":2,"tpm":340,"concurrency":2}}}`
	for _, tc := range []struct {
		name, role string
		status     int
	}{
		{"super admin", authz.RoleSuperAdmin, 200},
		{"custom role with usage:all:read alone", "traffic_reader", 200},
		{"custom role without usage:all:read", "helpdesk", 403},
		{"plain user", authz.RoleUser, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := addRoleUser(t, f.db, az, tc.role+"@example.com", tc.role)
			w := getLive(t, h, user)
			if tc.status == 200 {
				requireLive(t, w, site)
				return
			}
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), `"permission_denied"`)
			require.NotContains(t, w.Body.String(), `"live"`)
		})
	}
	t.Run("signed out", func(t *testing.T) {
		w := getLive(t, h, 0)
		require.Equal(t, 401, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), `"live"`)
	})
}

// The route runs no statement once the caller's permissions are cached: the
// handler needs no database at all, and every answer is the current use.
func TestLiveReadsNoDatabase(t *testing.T) {
	f := newLiveFixture(t)
	db, statements := testutil.Traced(f.db)
	az := newAuthz(t, db)
	h := liveConsole(t, &Service{Slots: f.svc.Slots, GlobalWindows: f.svc.GlobalWindows}, az)
	admin := addRoleUser(t, f.db, az, "root@example.com", authz.RoleSuperAdmin)

	statements.Take()
	requireLive(t, getLive(t, h, admin), `{"data":{"live":{"rpm":0,"tpm":0,"concurrency":0}}}`)
	require.NotEmpty(t, statements.Take(), "the first request loads the caller's permissions through the traced database")

	f.use(f.user, 40)
	requireLive(t, getLive(t, h, admin), `{"data":{"live":{"rpm":1,"tpm":40,"concurrency":1}}}`)
	f.use(f.other, 300)
	requireLive(t, getLive(t, h, admin), `{"data":{"live":{"rpm":2,"tpm":340,"concurrency":2}}}`)
	require.Empty(t, statements.Take())
}

// Without the counters the route answers 200 without live.
func TestLiveWithoutCounters(t *testing.T) {
	f := newLiveFixture(t)
	requireLive(t, getLive(t, f.h, f.user), `{"data":{"live":{"rpm":0,"tpm":0,"concurrency":0}}}`)

	slots, windows := f.svc.Slots, f.svc.GlobalWindows
	f.svc.Slots = nil
	requireLive(t, getLive(t, f.h, f.user), `{"data":{}}`)
	f.svc.Slots, f.svc.GlobalWindows = slots, nil
	requireLive(t, getLive(t, f.h, f.user), `{"data":{}}`)

	f.svc.GlobalWindows = windows
	f.redis.Close()
	requireLive(t, getLive(t, f.h, f.user), `{"data":{}}`)
}
