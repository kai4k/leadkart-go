//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
// arch-test:parallel-safe — every Test* uses the shared pgtest container
//   + a fresh tenant_id per test; RLS isolates rows by tenant so parallel
//   runs cannot see each others state. Brandur "Postgres at scale" +
//   TDL Wild Workouts canon.
//
// arch-test:raw-sql-justified — TestFlow_RegisterDuplicateActiveEmail_
//   Blocked intentionally bypasses the adapter with a direct SELECT
//   to assert the pg.UnitOfWork ROLLED BACK after the second register
//   failed (no tenant B row in identity.tenants). Per ADR 0062 §6 the
//   rollback is the SQL-specific contract — the observable error is
//   already mirror-able by the fake.

package command_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

const refreshTTL = 14 * 24 * time.Hour

// wiredApp groups the Identity composition outputs the integration tests need
// (a struct, not a tuple — the surface outgrew readable arity).
type wiredApp struct {
	pool     *pgxpool.Pool
	register command.RegisterTenantHandler
	login    command.LoginHandler
	refresh  command.RefreshHandler
	logout   command.LogoutHandler
	issuer   *jwt.Issuer
	stamps   *adapters.SecurityStampValidator
	logins   *adapters.LoginRepository
	// now is the clock every handler above runs on: a handler a test adds uses it too, so an
	// initial password's lifetime is measured on one clock.
	now func() time.Time
}

func newWiredApp(t *testing.T) wiredApp {
	t.Helper()
	pool := startWiredPostgres(t)
	tx := pg.NewTransactor(pool)

	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	roles := adapters.NewRoleRepository(pool, tx)
	logins := adapters.NewLoginRepository(pool, tx)

	now := func() time.Time { return time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC) }
	signingKey := jwt.SigningKey{
		KeyID:  "test-k1",
		Secret: []byte("0123456789abcdef0123456789abcdef"), // 32 bytes — HS256 floor
	}
	issuer, err := jwt.NewIssuer(signingKey, nil, now)
	if err != nil {
		t.Fatalf("NewIssuer: %v", err)
	}

	dummyHash, err := argon2.Hash("dummy")
	if err != nil {
		t.Fatalf("dummy hash: %v", err)
	}

	// Real HybridCache + SecurityStampCache + Validator over miniredis —
	// [authn.RequirePermission] composes RequireFreshStamp internally.
	store := miniredis.RunT(t)
	redisCli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = redisCli.Close() })
	hc, err := cache.New(cache.Config{
		L1MaxItems: 1000,
		L2:         redisCli,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(hc.Close)
	stampCache := adapters.NewSecurityStampCache(hc, logins)
	stamps := adapters.NewSecurityStampValidator(stampCache)

	permResolver := permissions.NewResolver(memberships, roles, now)
	register := command.NewRegisterTenantHandler(
		tx, tenants, persons, memberships, roles, families, logins, now,
		func() tenant.ID { return tenant.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() membership.ID { return membership.ID(ids.NewV7().String()) },
	).WithBreachChecker(passwordpolicy.Noop{})
	authRouter := adapters.NewAuthRouterPG(pool, tx)
	login := command.NewLoginHandler(
		authRouter, logins, families, tenants, persons, permResolver, issuer, now, refreshTTL, refreshTTL, dummyHash,
		func() refreshtoken.FamilyID { return refreshtoken.FamilyID(ids.NewV7().String()) },
		adapters.NewPhantomLockoutRepository(pool, tx, []byte("flow-test-server-secret-0123456789")),
		tx,
	)
	refresh := command.NewRefreshHandler(families, persons, logins, memberships, tenants, permResolver, issuer, unlimitedAttempts{}, now, refreshTTL, refreshTTL, 0, []byte("0123456789abcdef0123456789abcdef"))
	logout := command.NewLogoutHandler(families, persons, tx, now)

	return wiredApp{
		pool:     pool,
		register: register,
		login:    login,
		refresh:  refresh,
		logout:   logout,
		issuer:   issuer,
		stamps:   stamps,
		logins:   logins,
		now:      now,
	}
}

func TestFlow_RegisterLoginRefreshLogout(t *testing.T) {
	t.Parallel()
	app := newWiredApp(t)
	register, login, refresh, logout := app.register, app.login, app.refresh, app.logout
	ctx := t.Context()

	// 1. Register a new tenant + admin person + membership.
	full := ids.NewV7().String()
	registerSlug, err := slug.New("acme-flow-" + full[len(full)-8:])
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	// unique per run: the persons outlive a test, so a fixed address joins a second company on the next run
	// (-count=3) and login then asks to choose one
	adminEmail, _ := email.New("alice-" + ids.NewV7().String() + "@flow.test")
	regOut, err := register.Handle(ctx, command.RegisterTenantCommand{
		Slug:           registerSlug,
		LegalName:      "Acme Flow Pharma Pvt Ltd",
		DisplayName:    "Acme Flow",
		AdminEmail:     adminEmail,
		AdminPassword:  "Correct-Horse-Battery-9!",
		AdminFirstName: "Alice",
		AdminLastName:  "Admin",
	})
	if err != nil {
		t.Fatalf("RegisterTenant: %v", err)
	}
	if regOut.TenantID.IsZero() || regOut.PersonID.IsZero() || regOut.MembershipID.IsZero() {
		t.Fatal("RegisterTenant returned zero IDs")
	}

	// 2. Login with the registered admin.
	loginOut, err := login.Handle(ctx, command.LoginCommand{
		Email:       adminEmail,
		Password:    "Correct-Horse-Battery-9!",
		DeviceLabel: "iPhone 15 / Safari",
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if loginOut.AccessToken == "" || loginOut.RefreshTokenPlain == "" {
		t.Fatal("Login returned empty tokens")
	}
	if loginOut.PersonID != regOut.PersonID {
		t.Fatalf("Login PersonID: got %q want %q", loginOut.PersonID, regOut.PersonID)
	}
	if loginOut.TenantID != regOut.TenantID {
		t.Fatalf("Login TenantID: got %q want %q", loginOut.TenantID, regOut.TenantID)
	}

	// 3. Refresh — old plaintext gets a fresh ⟨access, refresh⟩ pair.
	refreshOut, err := refresh.Handle(ctx, command.RefreshCommand{
		RefreshTokenPlain: loginOut.RefreshTokenPlain,
	})
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshOut.AccessToken == loginOut.AccessToken {
		t.Fatal("Refresh returned the same access token (no rotation)")
	}
	if refreshOut.RefreshTokenPlain == loginOut.RefreshTokenPlain {
		t.Fatal("Refresh returned the same refresh plaintext (no rotation)")
	}

	// 4. Replay the consumed plaintext — reuse detection revokes + rejects.
	_, err = refresh.Handle(ctx, command.RefreshCommand{
		RefreshTokenPlain: loginOut.RefreshTokenPlain,
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("expected ErrRefreshRejected on consumed token replay, got %v", err)
	}

	// 5. The new refresh token is now ALSO rejected (family revoked).
	_, err = refresh.Handle(ctx, command.RefreshCommand{
		RefreshTokenPlain: refreshOut.RefreshTokenPlain,
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("expected ErrRefreshRejected on revoked-family token, got %v", err)
	}

	// 6. Logout is idempotent — accepts the now-revoked plaintext.
	if err := logout.Handle(ctx, command.LogoutCommand{
		RefreshTokenPlain: refreshOut.RefreshTokenPlain,
		Reason:            "user-logout",
	}); err != nil {
		t.Fatalf("Logout: %v", err)
	}
}

// LoginUnknownEmail/WrongPassword integration tests were pruned (ADR 0062
// redundancy audit) — equivalent handler-unit coverage lives in login_test.go.

// staleOwnerLookup answers the registration's first look-up of the owner's address as if no
// person had it yet (a concurrent join created them in between), so the registration inserts a
// new person and loses the address to the unique index.
type staleOwnerLookup struct {
	person.Repository
	missed bool
}

func (s *staleOwnerLookup) GetByEmail(ctx context.Context, e email.Address) (*person.Person, error) {
	if !s.missed {
		s.missed = true
		return nil, person.ErrNotFound
	}
	return s.Repository.GetByEmail(ctx, e)
}

// TestFlow_RegisterLosingTheOwnerAddress_RollsBackAndJoins proves the cross-aggregate UnitOfWork
// rollback and the join that follows. A registration whose owner's person insert loses the
// address (person.ErrEmailTaken, the SQL unique index: only the SQL adapter raises it) rolls back
// its WHOLE transaction, the new tenant row included, and starts over: the look-up finds the
// person, who is Active in company A, so they own company B (ADR 0079) with B's own login (its
// 2026-12-09 amendment: a login is (company, email)): B's typed password is B's, A's login keeps
// its password and stamp. Only the SQL adapter can prove the rollback
// (the fake has no transaction): the retry inserts tenant B again under the same slug, which a
// surviving row from the first attempt would refuse.
func TestFlow_RegisterLosingTheOwnerAddress_RollsBackAndJoins(t *testing.T) {
	t.Parallel()
	wired := newWiredApp(t)
	ctx := t.Context()

	addr, _ := email.New("dup-active@flow.test")
	full := ids.NewV7().String()
	slugA, _ := slug.New("a-" + full[len(full)-8:])
	regA, err := wired.register.Handle(ctx, command.RegisterTenantCommand{
		Slug:           slugA,
		LegalName:      "Tenant A Pharma",
		DisplayName:    "A",
		AdminEmail:     addr,
		AdminPassword:  "Pw-Strong-Pass-2026!x",
		AdminFirstName: "Alice",
		AdminLastName:  "A",
	})
	if err != nil {
		t.Fatalf("Register A: %v", err)
	}

	tx := pg.NewTransactor(wired.pool)
	persons := adapters.NewPersonRepository(wired.pool, tx)
	before, err := wired.logins.GetByID(ctx, regA.MembershipID)
	if err != nil {
		t.Fatal(err)
	}
	register := command.NewRegisterTenantHandler(
		tx, adapters.NewTenantRepository(wired.pool, tx), &staleOwnerLookup{Repository: persons}, adapters.NewMembershipRepository(wired.pool, tx),
		adapters.NewRoleRepository(wired.pool, tx), adapters.NewRefreshTokenFamilyRepository(wired.pool, tx), wired.logins, wired.now,
		func() tenant.ID { return tenant.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() membership.ID { return membership.ID(ids.NewV7().String()) },
	).WithBreachChecker(passwordpolicy.Noop{})

	full2 := ids.NewV7().String()
	slugB, _ := slug.New("b-" + full2[len(full2)-8:])
	regB, err := register.Handle(ctx, command.RegisterTenantCommand{
		Slug:           slugB,
		LegalName:      "Tenant B Pharma",
		DisplayName:    "B",
		AdminEmail:     addr, // the same person, Active in A
		AdminPassword:  "Pw2-Strong-Pass-2026!x",
		AdminFirstName: "Alice",
		AdminLastName:  "B",
	})
	if err != nil {
		t.Fatalf("Register B after losing the address: %v", err)
	}
	if regB.PersonID != regA.PersonID {
		t.Fatalf("Register B: %+v, want A's owner", regB)
	}

	var count int
	if err := wired.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM identity.tenants WHERE slug = $1`,
		slugB.String(),
	).Scan(&count); err != nil {
		t.Fatalf("direct SELECT for tenant B: %v", err)
	}
	if count != 1 {
		t.Fatalf("tenant B rows %d, want 1 (the first attempt's insert rolled back)", count)
	}
	after, err := wired.logins.GetByID(ctx, regA.MembershipID)
	if err != nil {
		t.Fatal(err)
	}
	if after.PasswordHash() != before.PasswordHash() || !after.SecurityStamp().Equal(before.SecurityStamp()) {
		t.Fatal("A's login changed: B's typed password must not replace the login they use in A")
	}
	inB, err := wired.logins.GetByID(ctx, regB.MembershipID)
	if err != nil || argon2.Verify("Pw2-Strong-Pass-2026!x", inB.PasswordHash().String()) != nil || !inB.MustChangePassword() {
		t.Fatalf("B's login: %v, want B's typed onboarding password, must change", err)
	}
}

// The in-transaction re-read the login makes after the person's SHARE lock
// (fix round 13, item 8) reports the CURRENT membership and tenant state, inside
// the ambient transaction and outside one, and ErrNotFound for a missing membership.
func TestFlow_CheckSessionTarget_ReadsTheCurrentState(t *testing.T) {
	t.Parallel()
	wired := newWiredApp(t)
	ctx := t.Context()
	full := ids.NewV7().String()
	sl, _ := slug.New("sess-" + full[len(full)-8:])
	addr, _ := email.New("sess-" + full[len(full)-8:] + "@flow.test")
	reg, err := wired.register.Handle(ctx, command.RegisterTenantCommand{
		Slug: sl, LegalName: "Session Target Pharma", DisplayName: "S", AdminEmail: addr,
		AdminPassword: "Pw-Strong-Pass-2026!x", AdminFirstName: "S", AdminLastName: "T",
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	tx := pg.NewTransactor(wired.pool)
	router := adapters.NewAuthRouterPG(wired.pool, tx)

	got, err := router.CheckSessionTarget(ctx, reg.MembershipID)
	if err != nil {
		t.Fatalf("CheckSessionTarget: %v", err)
	}
	if got.PersonID != reg.PersonID || got.TenantID != reg.TenantID || !got.MembershipActive || got.TenantStatus == tenant.StatusUnknown {
		t.Fatalf("fresh registration: %+v", got)
	}

	// Inside an ambient transaction (the session transaction's shape) it sees that
	// transaction's own uncommitted change: it joined it rather than opening another.
	if err := tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		mtx, ok := pg.TxFromContext(ctx)
		if !ok {
			t.Fatal("no ambient transaction in WithinTx")
		}
		if _, err := mtx.Exec(ctx, `UPDATE identity.tenant_memberships SET status = 'left', left_at = now() WHERE id = $1`, reg.MembershipID.String()); err != nil {
			return err
		}
		in, err := router.CheckSessionTarget(ctx, reg.MembershipID)
		if err != nil {
			return err
		}
		if in.MembershipActive {
			t.Error("inside the transaction the deactivation must be visible (the read joined it)")
		}
		return errors.New("roll back")
	}); err == nil || err.Error() != "roll back" {
		t.Fatalf("transaction: %v", err)
	}
	if after, err := router.CheckSessionTarget(ctx, reg.MembershipID); err != nil || !after.MembershipActive {
		t.Fatalf("after the rollback the membership is active again: %+v %v", after, err)
	}

	if _, err := router.CheckSessionTarget(ctx, membership.ID(ids.NewV7().String())); !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("unknown membership: %v, want ErrNotFound", err)
	}
}

// TestE2E_LoginThenRequirePermissionGate exercises the full chain: onboard
// (CompanyOwner auto-seeded with Meta.TenantAdmin) → login → call a handler
// guarded by [authn.RequirePermission] → assert it grants the seeded permission
// and rejects an unrelated one + a tampered token.
func TestE2E_LoginThenRequirePermissionGate(t *testing.T) {
	t.Parallel()
	app := newWiredApp(t)
	register, login, issuer, stamps := app.register, app.login, app.issuer, app.stamps
	ctx := t.Context()

	// 1. Onboard. CompanyOwner auto-assigned, carrying Meta.TenantAdmin.
	full := ids.NewV7().String()
	registerSlug, _ := slug.New("e2e-gate-" + full[len(full)-8:])
	adminEmail, _ := email.New("e2e-gate-" + ids.NewV7().String() + "@flow.test") // unique per run, as above
	if _, err := register.Handle(ctx, command.RegisterTenantCommand{
		Slug:           registerSlug,
		LegalName:      "E2E Gate Pharma Pvt Ltd",
		DisplayName:    "E2E",
		AdminEmail:     adminEmail,
		AdminPassword:  "Correct-Horse-Battery-9!",
		AdminFirstName: "Eve",
		AdminLastName:  "Admin",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// 2. Login → real JWT signed by the wired Issuer. The registered admin holds a
	//    temporary credential (must_change_password, enforced on every route since
	//    733c6a2: the gate would answer 403 password_change_required); this test is
	//    about the permission gate, so clear the flag first, as the cmd/api fixtures do.
	identitytest.ClearMustChangePassword(t, app.pool, adminEmail.String())
	loginOut, err := login.Handle(ctx, command.LoginCommand{
		Email:       adminEmail,
		Password:    "Correct-Horse-Battery-9!",
		DeviceLabel: "E2E Test Browser",
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if loginOut.AccessToken == "" {
		t.Fatal("Login returned empty access token")
	}

	// 3. Build a sentinel handler — proves middleware passed through.
	called := false
	sentinel := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// 4. Guarded by Meta.TenantAdmin — the permission CompanyOwner carries.
	gateGranted := authn.RequirePermission(issuer, stamps,
		permission.IdentityPermissions.Meta.TenantAdmin)(sentinel)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin", nil)
	req.Header.Set("Authorization", "Bearer "+loginOut.AccessToken)
	rec := httptest.NewRecorder()
	gateGranted.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("granted gate: got %d want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if !called {
		t.Fatal("granted gate: sentinel did not run")
	}

	// 5. Guarded by a permission CompanyOwner does NOT carry (Tenants.Suspend
	//    is a platform-tier permission). 403, sentinel never runs.
	called = false
	gateForbidden := authn.RequirePermission(issuer, stamps,
		permission.IdentityPermissions.Tenants.Suspend)(sentinel)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin", nil)
	req.Header.Set("Authorization", "Bearer "+loginOut.AccessToken)
	rec = httptest.NewRecorder()
	gateForbidden.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden gate: got %d want 403 (body=%s)", rec.Code, rec.Body.String())
	}
	if called {
		t.Fatal("forbidden gate: sentinel ran despite missing permission")
	}

	// 6. Tampered token → 401 (not 403): flipping one signature byte breaks the
	//    HMAC, so the verifier rejects before claim inspection. Split on "." +
	//    flip one char (deterministic, unlike a fixed-suffix swap).
	parts := strings.Split(loginOut.AccessToken, ".")
	if len(parts) != 3 || len(parts[2]) == 0 {
		t.Fatalf("token shape: want header.payload.signature, got %d parts", len(parts))
	}
	sig := []byte(parts[2])
	if sig[0] == 'A' {
		sig[0] = 'B'
	} else {
		sig[0] = 'A'
	}
	tampered := parts[0] + "." + parts[1] + "." + string(sig)
	called = false
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin", nil)
	req.Header.Set("Authorization", "Bearer "+tampered)
	rec = httptest.NewRecorder()
	gateGranted.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered token: got %d want 401", rec.Code)
	}
	if called {
		t.Fatal("tampered token: sentinel ran")
	}
}

// Shared bootstrap (startWiredPostgres / TestMain / migrations) lives in
// fixture_integration_test.go: one container per package, shared pool, per-test
// isolation via fresh tenant_id + RLS.
