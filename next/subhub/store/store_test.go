package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

func TestOpenRejectsBadOptionsWithoutLeakingTheDSN(t *testing.T) {
	const pass = "top-secret-db-pass-7788"
	open := func(edit func(*store.Options)) error {
		opts := store.Options{DatabaseURL: "postgres://localhost:5432/unused", Cipher: testCipher(t), Identity: codexIdentity()}
		edit(&opts)
		st, err := store.Open(opts)
		if err == nil {
			_ = st.Close()
		}
		return err
	}
	for _, schema := range []string{"INVALID-SCHEMA!", "public", "pg_catalog", "information_schema", "pg_toast_1"} {
		if err := open(func(o *store.Options) { o.Schema = schema }); err == nil {
			t.Errorf("schema %q was accepted", schema)
		}
	}
	for _, tc := range []struct {
		edit func(*store.Options)
		want string
	}{
		{func(o *store.Options) { o.DatabaseURL = "postgres://postgres:" + pass + "@[malformed-host/db" }, "invalid DATABASE_URL"},
		{func(o *store.Options) { o.DatabaseURL = "postgres://postgres:" + pass + "@h:5432/db?pool_max_conns=10" }, "database DSN:"},
		{func(o *store.Options) { o.Identity.AccountTable = `x"; DROP TABLE users` }, "account table"},
		{func(o *store.Options) { o.Identity.MigrateLock = "" }, "MigrateLock"},
		{func(o *store.Options) { o.Cipher = nil }, "Cipher"},
	} {
		err := open(tc.edit)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), pass) {
			t.Errorf("err = %v, want %q and no password", err, tc.want)
		}
	}
}

func TestOpenReplacesAnUppercaseSearchPath(t *testing.T) {
	dsn := testpg.URL(t)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	st := openSchema(t, func(o *store.Options) { o.DatabaseURL = dsn + sep + "SEARCH_PATH=public" })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ListCasbinRules(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMigrationsOrdersAndRequiresFiles(t *testing.T) {
	files, err := store.LoadMigrations(fstest.MapFS{
		"0002_b.sql": {Data: []byte("b")}, "0001_a.sql": {Data: []byte("a")}, "embed.go": {}, "sub/0000.sql": {},
	})
	if err != nil || len(files) != 2 || files[0] != (store.Migration{Version: "0001_a.sql", SQL: "a"}) || files[1].Version != "0002_b.sql" {
		t.Fatalf("LoadMigrations = %+v, %v", files, err)
	}
	if _, err := store.LoadMigrations(nil); err == nil {
		t.Error("nil migrations were accepted")
	}
	if _, err := store.LoadMigrations(fstest.MapFS{}); err == nil {
		t.Error("an empty migrations directory was accepted")
	}
}

func TestBootstrapAdminAndLogin(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()

	if err := st.EnsureBootstrapAdmin(ctx, "admin", ""); err == nil || !strings.Contains(err.Error(), "admin password is required") {
		t.Fatalf("empty database without a password: err = %v", err)
	}
	if err := st.EnsureBootstrapAdmin(ctx, "", "synthetic-admin-pass-1"); err != nil {
		t.Fatal(err)
	}
	// A restart with another password never changes the existing user, and none is needed any more.
	for _, pass := range []string{"", "other-pass"} {
		if err := st.EnsureBootstrapAdmin(ctx, "admin", pass); err != nil {
			t.Fatal(err)
		}
	}
	u, err := st.AuthenticateUser(ctx, " admin ", "synthetic-admin-pass-1")
	if err != nil || u.Username != "admin" || u.Role != store.RoleAdmin || u.Status != store.StatusActive {
		t.Fatalf("AuthenticateUser = %+v, %v", u, err)
	}
	if got, err := st.GetUserByID(ctx, u.ID); err != nil || got.Username != "admin" {
		t.Fatalf("GetUserByID = %+v, %v", got, err)
	}
	for _, cred := range [][2]string{{"admin", "wrong"}, {"nobody", "synthetic-admin-pass-1"}, {"", ""}} {
		if _, err := st.AuthenticateUser(ctx, cred[0], cred[1]); !errors.Is(err, store.ErrInvalidCredentials) {
			t.Errorf("login %q: err = %v", cred[0], err)
		}
	}
	// An unknown user costs a real bcrypt comparison, so response times do not reveal which names exist.
	start := time.Now()
	_ = bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("wrong"))
	reference := time.Since(start)
	start = time.Now()
	_, _ = st.AuthenticateUser(ctx, "nobody", "wrong")
	if took := time.Since(start); took < reference/4 {
		t.Errorf("unknown user answered in %s, a comparison takes %s", took, reference)
	}
	if err := st.DB().Model(&store.User{}).Where("id = ?", u.ID).Update("status", "disabled").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateUser(ctx, "admin", "synthetic-admin-pass-1"); !errors.Is(err, store.ErrInvalidCredentials) {
		t.Errorf("disabled user: err = %v", err)
	}
}

func TestDefaultCasbinRulesMatchTheDeployedOnes(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	for range 2 {
		if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rules, err := st.ListCasbinRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rules {
		got = append(got, strings.Join([]string{r.Ptype, r.V0, r.V1, r.V2}, " "))
	}
	want := strings.Split(`p role:admin * *
p role:viewer overview read
p role:viewer accounts read
p role:viewer api_keys read
p role:viewer settings read
p role:viewer admin read
p key_type:admin overview read
p key_type:admin oauth read
p key_type:admin oauth write
p key_type:admin accounts read
p key_type:admin accounts write
p key_type:admin api_keys read
p key_type:admin api_keys write
p key_type:admin settings read
p key_type:admin settings write
p key_type:account dataplane invoke
p key_type:account dataplane read
p key_type:account dataplane write
p key_type:account responses *
p key_type:account images *
p key_type:account account read
p key_type:account account write`, "\n")
	if !slices.Equal(got, want) {
		t.Fatalf("rules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestSettingsDocument(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	if doc, err := st.GetHubSettings(ctx); err != nil || string(doc) != "{}" {
		t.Fatalf("default settings = %s, %v", doc, err)
	}
	for _, bad := range []string{"[]", "nope", `"x"`} {
		if err := st.SaveHubSettings(ctx, []byte(bad)); !errors.Is(err, store.ErrInvalidInput) {
			t.Errorf("SaveHubSettings(%s) = %v", bad, err)
		}
	}
	for _, doc := range []string{`{"a": 1}`, `{"a": 2}`} {
		if err := st.SaveHubSettings(ctx, []byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
	if doc, err := st.GetHubSettings(ctx); err != nil || string(doc) != `{"a": 2}` {
		t.Fatalf("settings = %s, %v", doc, err)
	}
}

func TestAccountKeysLifecycle(t *testing.T) {
	var mu sync.Mutex
	var invalidated []string
	st := openTestStore(t, func(_ context.Context, hashes ...string) {
		mu.Lock()
		defer mu.Unlock()
		invalidated = append(invalidated, hashes...)
	})
	ctx := context.Background()
	id, first := createAccount(t, st, "alpha")
	otherID, other := createAccount(t, st, "beta")
	if !strings.HasPrefix(first, "cxh_ak_") || first == other {
		t.Fatalf("account keys = %q, %q", first, other)
	}
	if raw, err := st.RevealAccountAPIKey(ctx, id); err != nil || raw != first {
		t.Fatalf("RevealAccountAPIKey = %q, %v", raw, err)
	}
	resolved, err := st.ResolveAPIKey(ctx, first)
	if err != nil || resolved.AccountID != id || resolved.Kind != crypto.KeyKindAccount {
		t.Fatalf("ResolveAPIKey = %+v, %v", resolved, err)
	}
	if ok, err := st.IsActiveAccountKey(ctx, id, resolved.ID); err != nil || !ok {
		t.Fatalf("IsActiveAccountKey = %v, %v", ok, err)
	}
	if ok, _ := st.IsActiveAccountKey(ctx, otherID, resolved.ID); ok {
		t.Fatal("the key counts as another account's")
	}
	at := time.Now().UTC().Truncate(time.Second)
	if err := st.TouchAPIKey(ctx, resolved.ID, at); err != nil {
		t.Fatal(err)
	}
	// The admin key endpoint must never delete an account's key.
	if err := st.DeleteAPIKey(ctx, resolved.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteAPIKey(account key) = %v", err)
	}

	second, err := st.RotateAccountAPIKey(ctx, id)
	if err != nil || second == first || !strings.HasPrefix(second, "cxh_ak_") {
		t.Fatalf("RotateAccountAPIKey = %q, %v", second, err)
	}
	if _, err := st.ResolveAPIKey(ctx, first); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rotated key still resolves: %v", err)
	}
	if _, err := st.RotateAccountAPIKey(ctx, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rotate a missing account: %v", err)
	}
	if err := st.DeleteAccount(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAccount(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := st.ResolveAPIKey(ctx, second); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("key of a deleted account still resolves: %v", err)
	}
	if _, err := st.ResolveAPIKey(ctx, other); err != nil {
		t.Fatalf("the other account lost its key: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, raw := range []string{first, second} {
		if !slices.Contains(invalidated, crypto.HashToken(raw)) {
			t.Errorf("no invalidation for %s", crypto.FormatKeyPrefix(raw))
		}
	}
}

func TestAdminKeys(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	const boot1, boot2 = "cxh_adm_11223344556677889900aabbccddeeff", "cxh_adm_ffeeddccbbaa00998877665544332211"
	view, raw, err := st.CreateAdminAPIKey(ctx, store.BootstrapAdminKeyName, boot1)
	if err != nil || raw != boot1 {
		t.Fatalf("bootstrap key = %+v, %v", view, err)
	}
	if again, _, err := st.CreateAdminAPIKey(ctx, store.BootstrapAdminKeyName, boot1); err != nil || again.ID != view.ID {
		t.Fatalf("restart created another key: %+v, %v", again, err)
	}
	// Changing the variable replaces the old bootstrap key only.
	ops, opsRaw, err := st.CreateAdminAPIKey(ctx, "ops", "")
	if err != nil || !strings.HasPrefix(opsRaw, "cxh_adm_") {
		t.Fatalf("random key = %q, %v", opsRaw, err)
	}
	if _, _, err := st.CreateAdminAPIKey(ctx, store.BootstrapAdminKeyName, boot2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveAPIKey(ctx, boot1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("replaced bootstrap key still works: %v", err)
	}
	hashes, err := st.ListActiveAdminKeyHashes(ctx)
	if err != nil || !slices.Equal(hashes, []string{crypto.HashToken(opsRaw), crypto.HashToken(boot2)}) {
		t.Fatalf("ListActiveAdminKeyHashes = %v, %v", hashes, err)
	}
	for _, bad := range []string{"cxh_ak_11223344556677889900", "cxh_adm_short"} {
		if _, _, err := st.CreateAdminAPIKey(ctx, "x", bad); !errors.Is(err, store.ErrInvalidInput) {
			t.Errorf("override %q: err = %v", bad, err)
		}
	}
	if err := st.DeleteAPIKey(ctx, ops.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := st.ListAdminAPIKeys(ctx); err != nil || len(list) != 1 {
		t.Fatalf("ListAdminAPIKeys = %+v, %v", list, err)
	}
	if n, err := st.CountActiveAdminKeys(ctx); err != nil || n != 1 {
		t.Fatalf("CountActiveAdminKeys = %d, %v", n, err)
	}
}

func TestAccountStatusOutcomeAndStats(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	id, _ := createAccount(t, st, "outcome")
	bystander, _ := createAccount(t, st, "bystander")
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	for i, tc := range []struct {
		name      string
		status    int
		msg       string
		completed bool
		wantErr   string
	}{
		{"upstream failure", 502, "bad gateway", false, "bad gateway"},
		{"client fault keeps the last error", 400, "invalid parameter", false, "bad gateway"},
		{"too large", 413, "payload too large", true, "bad gateway"},
		{"broken off 2xx", 200, "", false, "bad gateway"},
		{"completed 2xx clears it", 200, "", true, ""},
		{"client fault on a clean account", 422, "unprocessable", false, ""},
		{"rate limit", 429, "limited", false, "limited"},
	} {
		at := base.Add(time.Duration(i) * time.Minute)
		if err := st.RecordCallOutcome(ctx, id, tc.status, tc.msg, tc.completed, at); err != nil {
			t.Fatal(err)
		}
		acc := getAccount(t, st, id)
		if acc.LastError != tc.wantErr || (acc.LastErrorAt == nil) != (tc.wantErr == "") ||
			acc.TotalRequests != int64(i+1) || acc.LastUsedAt == nil || !acc.LastUsedAt.Equal(at) {
			t.Errorf("%s: account = %+v, want last_error %q", tc.name, acc, tc.wantErr)
		}
	}
	for range 2 {
		if err := st.ClearAccountLastError(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if acc := getAccount(t, st, id); acc.LastError != "" || acc.LastErrorAt != nil || acc.TotalRequests != 7 {
		t.Errorf("after ClearAccountLastError: %+v", acc)
	}
	if err := st.RecordAccountCall(ctx, 9999, "", base); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing account: %v", err)
	}

	if ok, err := st.TransitionAccountStatus(ctx, id, store.StatusRateLimited, "5h"); err != nil || !ok {
		t.Fatalf("transition = %v, %v", ok, err)
	}
	if ok, err := st.TransitionAccountStatus(ctx, id, store.StatusActive, "", store.StatusError); err != nil || ok {
		t.Fatalf("transition from another status = %v, %v", ok, err)
	}
	if acc := getAccount(t, st, bystander); acc.Status != store.StatusActive || acc.TotalRequests != 0 {
		t.Errorf("another account changed: %+v", acc)
	}
	stats, err := st.GetAccountStats(ctx)
	if err != nil || stats.TotalAccounts != 2 || stats.TotalRequests != 7 ||
		stats.ByStatus[store.StatusActive] != 1 || stats.ByStatus[store.StatusRateLimited] != 1 {
		t.Fatalf("GetAccountStats = %+v, %v", stats, err)
	}
	// The platform's own column survives everything the shared code writes.
	var own codexAccount
	if err := st.DB().Where("id = ?", id).First(&own).Error; err != nil || own.PlanType != "plus" || own.Name != "outcome" {
		t.Fatalf("platform row = %+v, %v", own, err)
	}
}
