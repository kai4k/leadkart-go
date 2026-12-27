package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// refresh_test.go — handler-unit tests for the RefreshHandler. Covers
// every branch of refresh.go::Handle per ADR 0062 §6 (handler-unit
// MANY). The reuse-detection branch (RFC 9700 §4.13) is security-load-
// bearing: security invariants MUST have unit-layer coverage that
// exercises the orchestration directly.
//
// Wired against the per-aggregate fakes (refreshtokentest,
// persontest, membershiptest, tenanttest, roletest) + a real test-
// signed JWT issuer. No SQL contract is exercised — per TDL canon §6
// + ADR 0062 the orchestration coverage belongs at the fake-backed
// unit layer.

// refreshTestSigningKey is the deterministic HS256 secret used by
// refresh-handler tests. Scoped to refresh_test.go so it doesn't
// collide with login_test.go's loginTestSigningKey.
//
// nolint:gochecknoglobals // test fixture constant
var refreshTestSigningKey = jwt.SigningKey{
	KeyID:  "refresh-test-key",
	Secret: []byte("refresh-test-secret-bytes-32-plus-bytes"),
}

// ----- error-injecting decorators ------------------------------------------
//
// The per-aggregate fakes don't expose error-injection seams — they're
// faithful happy-path mirrors of the SQL adapter. For the wrapping +
// best-effort-revoke branches in refresh.go we need targeted error
// injection at GetByTokenHash / GetByID / UpdateByID / GetActiveForPersonInTenant.
// Defined inline (per coordination warning) so this file owns the
// injection surface without touching the shared fakes.

type rtErrFamilies struct {
	*refreshtokentest.FakeRepository
	getByHashErr  error
	updateByIDErr error
	// revokeErr fails every UpdateByID after the first, which is the rotation.
	revokeErr error
	updates   int
}

func (r *rtErrFamilies) GetByTokenHash(ctx context.Context, hash refreshtoken.TokenHash) (*refreshtoken.Family, error) {
	if r.getByHashErr != nil {
		return nil, r.getByHashErr
	}
	return r.FakeRepository.GetByTokenHash(ctx, hash)
}

func (r *rtErrFamilies) UpdateByID(ctx context.Context, id refreshtoken.FamilyID, fn func(*refreshtoken.Family) (bool, error)) error {
	if r.updateByIDErr != nil {
		return r.updateByIDErr
	}
	if r.updates++; r.updates > 1 && r.revokeErr != nil {
		return r.revokeErr
	}
	return r.FakeRepository.UpdateByID(ctx, id, fn)
}

// shareRecordingLogins records the logins read under a share lock.
type shareRecordingLogins struct {
	*logintest.FakeRepository
	shared *[]memberid.ID
}

func (r shareRecordingLogins) GetByIDForShare(ctx context.Context, id memberid.ID) (*login.Login, error) {
	*r.shared = append(*r.shared, id)
	return r.FakeRepository.GetByIDForShare(ctx, id)
}

type personErrRepo struct {
	*persontest.FakeRepository
	getByIDErr error
	// afterGetByID runs after a successful read: it stands in for a writer that
	// commits right after the handler read the person.
	afterGetByID func()
}

func (r *personErrRepo) GetByID(ctx context.Context, id person.ID) (*person.Person, error) {
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	p, err := r.FakeRepository.GetByID(ctx, id)
	if err == nil && r.afterGetByID != nil {
		r.afterGetByID()
	}
	return p, err
}

type tenantErrRepo struct {
	*tenanttest.FakeRepository
	getByIDErr error
}

func (r *tenantErrRepo) GetByID(ctx context.Context, id tenancy.ID) (*tenant.Tenant, error) {
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	return r.FakeRepository.GetByID(ctx, id)
}

type membershipErrRepo struct {
	*membershiptest.FakeRepository
	getActiveForPersonErr error
}

func (r *membershipErrRepo) GetActiveForPersonInTenant(ctx context.Context, tid tenancy.ID, pid person.ID) (*membership.Membership, error) {
	if r.getActiveForPersonErr != nil {
		return nil, r.getActiveForPersonErr
	}
	return r.FakeRepository.GetActiveForPersonInTenant(ctx, tid, pid)
}

// ----- rig builder ---------------------------------------------------------

type refreshRig struct {
	handler     command.RefreshHandler
	within      func(command.AttemptLimiter) command.RefreshHandler // the handler on a budget under test
	families    *rtErrFamilies
	persons     *personErrRepo
	memberships *membershipErrRepo
	tenants     *tenantErrRepo
	roles       *roletest.FakeRepository
	logins      *logintest.FakeRepository
	issuer      *jwt.Issuer
	shared      *[]memberid.ID // logins read under a share lock
}

func newRefreshRig(t *testing.T) *refreshRig {
	t.Helper()
	clock := testNow
	return newRefreshRigGrace(t, 0, &clock)
}

// refreshTestSuccessorKey is the successor HMAC key the rigs wire (32 bytes).
var refreshTestSuccessorKey = []byte("0123456789abcdef0123456789abcdef")

// newRefreshRigGrace builds the rig with a grace window and a clock the test
// advances through the pointer. Grace 0 is the strict rotation.
func newRefreshRigGrace(t *testing.T, grace time.Duration, clock *time.Time) *refreshRig {
	t.Helper()
	return newRefreshRigIdleGrace(t, 14*24*time.Hour, grace, clock)
}

// newRefreshRigIdleGrace is the rig with an explicit idle lifetime (SlidingTTL); the
// absolute lifetime is 14 days. An idle lifetime equal to the absolute one is the
// pre-idle-timeout behaviour the older tests were written against.
func newRefreshRigIdleGrace(t *testing.T, idle, grace time.Duration, clock *time.Time) *refreshRig {
	t.Helper()
	now := func() time.Time { return *clock }
	issuer, err := jwt.NewIssuer(refreshTestSigningKey, nil, now)
	if err != nil {
		t.Fatalf("jwt.NewIssuer: %v", err)
	}
	families := &rtErrFamilies{FakeRepository: refreshtokentest.NewFakeRepository()}
	persons := &personErrRepo{FakeRepository: persontest.NewFakeRepository()}
	memberships := &membershipErrRepo{FakeRepository: membershiptest.NewFakeRepository()}
	tenants := &tenantErrRepo{FakeRepository: tenanttest.NewFakeRepository()}
	roles := roletest.NewFakeRepository()
	logins := logintest.NewFakeRepository()
	shared := &[]memberid.ID{}
	resolver := permissions.NewResolver(memberships, roles, now)

	build := func(attempts command.AttemptLimiter) command.RefreshHandler {
		return command.NewRefreshHandler(
			families, persons, shareRecordingLogins{logins, shared}, memberships, tenants, resolver, issuer, attempts,
			now, 14*24*time.Hour, idle, grace, refreshTestSuccessorKey, func() refreshtoken.TokenID { return refreshtoken.TokenID(ids.NewV7().String()) }, fakeUoW{},
		)
	}
	return &refreshRig{
		handler: build(unlimitedAttempts{}), within: build, families: families, persons: persons,
		memberships: memberships, tenants: tenants, roles: roles, logins: logins, shared: shared, issuer: issuer,
	}
}

// seedFamilyForPerson mints a fresh refresh family for the supplied
// Person + Tenant + returns the plaintext token (caller presents this
// to the handler). Mirrors what LoginHandler does so the rig matches
// production wiring.
func seedFamilyForPerson(t *testing.T, rig *refreshRig, p *person.Person, tn *tenant.Tenant) string {
	t.Helper()
	return seedFamilyForPersonTTL(t, rig, p, tn, 14*24*time.Hour)
}

// seedFamilyForPersonTTL is seedFamilyForPerson with the first token's lifetime
// (login mints it with the idle lifetime).
func seedFamilyForPersonTTL(t *testing.T, rig *refreshRig, p *person.Person, tn *tenant.Tenant, ttl time.Duration) string {
	t.Helper()
	pair, err := refreshmint.Mint()
	if err != nil {
		t.Fatalf("refreshmint.Mint: %v", err)
	}
	fam, err := refreshtoken.NewFamily(
		refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()),
		p.ID(), tn.ID(),
		"test-device", pair.Hash,
		ttl, testNow,
	)
	if err != nil {
		t.Fatalf("NewFamily: %v", err)
	}
	if err := rig.families.Add(t.Context(), fam); err != nil {
		t.Fatalf("families.Add: %v", err)
	}
	// Like the login: the family is the person's one session (one device per login).
	// A person who may not sign in holds none (refresh refuses them before it looks).
	if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
		if !loaded.MaySignIn() {
			return false, nil
		}
		return true, loaded.StartSession(person.SessionID(fam.ID()), person.SessionCompany{TenantID: fam.TenantID().String(), MembershipID: ids.NewV7().String()}, testNow)
	}); err != nil {
		t.Fatalf("start the session: %v", err)
	}
	return pair.Plaintext
}

// seedFullRefreshFixture seeds the rig with everything needed for a
// happy-path Refresh: Person + Tenant + active Membership + a refresh
// family. Returns the plaintext token + the seeded entities for
// post-Handle assertions.
type refreshFixture struct {
	plaintext string
	person    *person.Person
	tenant    *tenant.Tenant
	mem       *membership.Membership
}

func seedFullRefreshFixture(t *testing.T, rig *refreshRig) refreshFixture {
	t.Helper()
	return seedFullRefreshFixtureTTL(t, rig, 14*24*time.Hour)
}

func seedFullRefreshFixtureTTL(t *testing.T, rig *refreshRig, ttl time.Duration) refreshFixture {
	t.Helper()
	p := newTestPerson(t)
	if err := rig.persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	tn := newTenantWithSlug(t, "refresh-acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	m := activeMembership(t, p, tn)
	if err := rig.memberships.Add(t.Context(), m); err != nil {
		t.Fatalf("memberships.Add: %v", err)
	}
	seedPassword(t, rig.logins, m, "refresh-own-password")
	pt := seedFamilyForPersonTTL(t, rig, p, tn, ttl)
	return refreshFixture{plaintext: pt, person: p, tenant: tn, mem: m}
}

// ----- happy path ----------------------------------------------------------

// The stamp and the permissions of the new token are one state only while the login is
// share-locked: an authority change rotates the stamp on that row.
func TestRefresh_ReadsTheLoginUnderAShareLock(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)

	if _, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !slices.Contains(*rig.shared, fx.mem.ID()) {
		t.Fatalf("share-locked logins = %v, want %s", *rig.shared, fx.mem.ID())
	}
}

// TestRefresh_HappyPath_RotatesTokensAndReissuesJWT covers the full
// success branch: hash lookup, rotation closure runs without error,
// downstream Person/Tenant/Membership resolved, JWT reissued. State
// assertions: new tokens are different from old; presented hash is
// CONSUMED in the family; new hash is now the current token.
func TestRefresh_HappyPath_RotatesTokensAndReissuesJWT(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.AccessToken == "" {
		t.Error("AccessToken empty")
	}
	if res.RefreshTokenPlain == "" {
		t.Error("RefreshTokenPlain empty")
	}
	if res.RefreshTokenPlain == fx.plaintext {
		t.Error("RefreshTokenPlain unchanged — rotation did not run")
	}
	if res.PersonID != fx.person.ID() {
		t.Errorf("PersonID = %q, want %q", res.PersonID, fx.person.ID())
	}
	if res.TenantID != fx.tenant.ID() {
		t.Errorf("TenantID = %q, want %q", res.TenantID, fx.tenant.ID())
	}
	if res.MembershipID != fx.mem.ID() {
		t.Errorf("MembershipID = %q, want %q", res.MembershipID, fx.mem.ID())
	}

	// JWT claim-shape lock.
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if claims.TenantSlug != fx.tenant.Slug().String() {
		t.Errorf("tenant_slug = %q", claims.TenantSlug)
	}
	if claims.IsPlatform {
		t.Error("IsPlatform=true for non-platform tenant — refresh regression")
	}
}

// TestRefresh_MustChangePassword_SurvivesRefreshAndClearsAfterChange: refresh mints
// from the stored Person like login (plan D8), so the flag is in the new token and
// in the result while the credential is temporary, and is gone once the Person has
// changed it.
func TestRefresh_MustChangePassword_SurvivesRefreshAndClearsAfterChange(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	addr, _ := email.New("invited-refresh@acme.test")
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "Invited", "User", testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	if err := rig.persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	tn := newTenantWithSlug(t, "refresh-flagged")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	m := activeMembership(t, p, tn)
	if err := rig.memberships.Add(t.Context(), m); err != nil {
		t.Fatalf("memberships.Add: %v", err)
	}
	seedTemporaryPassword(t, rig.logins, m, "Temporary-Pass-1", testNow.Add(time.Hour))
	plain := seedFamilyForPerson(t, rig, p, tn)

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: plain})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if !res.MustChangePassword || !claims.MustChangePassword {
		t.Fatalf("flagged person: result=%v claim=%v, want both true", res.MustChangePassword, claims.MustChangePassword)
	}

	// The person changes the password: the next refresh carries no flag.
	newHash, err := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$c2FsdHky$abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatalf("NewPasswordHash: %v", err)
	}
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(stored *login.Login) (bool, error) {
		return true, stored.ChangePassword(newHash, person.NewSecurityStamp(ids.NewV7()), testNow)
	}); err != nil {
		t.Fatalf("logins.UpdateByID: %v", err)
	}
	res, err = rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: res.RefreshTokenPlain})
	if err != nil {
		t.Fatalf("Handle after change: %v", err)
	}
	claims, err = rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if res.MustChangePassword || claims.MustChangePassword {
		t.Fatalf("after change: result=%v claim=%v, want both false", res.MustChangePassword, claims.MustChangePassword)
	}
}

// Re-review 2 RR2-M7: a must-change session cannot outlive the temporary password it signed
// in with. Within the lifetime the refresh mints; from its end it is refused with
// ErrTemporaryPasswordExpired (alongside ErrRefreshRejected) and the family is revoked.
func TestRefresh_MustChangeSessionEndsWithTheTemporaryPassword(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 0, &clock)
	addr, _ := email.New("temporary-refresh@acme.test")
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "Temp", "User", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	tn := newTenantWithSlug(t, "refresh-temporary")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	if err := rig.memberships.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	seedTemporaryPassword(t, rig.logins, m, "Temporary-Pass-1", testNow.Add(time.Hour))
	plain := seedFamilyForPerson(t, rig, p, tn)

	clock = testNow.Add(59 * time.Minute)
	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: plain})
	if err != nil {
		t.Fatalf("within the lifetime: %v", err)
	}
	clock = testNow.Add(time.Hour)
	_, err = rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: res.RefreshTokenPlain})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrTemporaryPasswordExpired) {
		t.Fatalf("past the lifetime: %v, want ErrRefreshRejected and ErrTemporaryPasswordExpired", err)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(fams) != 0 {
		t.Fatalf("%d families still active past the temporary password's lifetime", len(fams))
	}
}

// TestRefresh_RankClaim_MintedLikeLogin: refresh re-mints the rank claim from
// the member's CURRENT roles (ADR 0069), so a promotion or demotion shows at
// the next refresh; no role gives RankNone (99).
func TestRefresh_RankClaim_MintedLikeLogin(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	r, err := role.New(role.ID(ids.NewV7().String()), fx.tenant.ID(), "Mgr", false, 20, false, testNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := rig.roles.Add(t.Context(), r); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	if err := fx.mem.AssignRole(r.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if claims.Rank == nil || *claims.Rank != 20 {
		t.Fatalf("rank claim = %v, want 20", claims.Rank)
	}
}

// ----- malformed / unknown / lookup-error branches -------------------------

// TestRefresh_UnknownHash_ReturnsErrRefreshRejected covers the
// ErrNotFound branch on GetByTokenHash: a forged / stale-from-other-
// session token surfaces as the single ErrRefreshRejected.
func TestRefresh_UnknownHash_ReturnsErrRefreshRejected(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: "some-not-in-fake-token-value",
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected", err)
	}
}

// TestRefresh_LookupError_WrappedAndPropagated covers the non-
// ErrNotFound branch of GetByTokenHash — a real DB error surfaces
// as a wrapped "refresh: lookup family" error.
func TestRefresh_LookupError_WrappedAndPropagated(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	sentinel := errors.New("pgx: connection reset")
	rig.families.getByHashErr = sentinel

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: "any",
	})
	if err == nil {
		t.Fatal("expected wrapped lookup error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("got %v, want chain containing %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "lookup family") {
		t.Errorf("err msg %q missing 'lookup family' prefix", err.Error())
	}
}

// ----- rotation branches ---------------------------------------------------

// TestRefresh_ReuseDetected_RevokesFamilyAndReturnsRejected is the
// security-critical RFC 9700 §4.13 branch. Pre-seed a family +
// rotate once so the original token is consumed; presenting the
// ORIGINAL plaintext again triggers reuse detection. Assertions:
//   - handler returns ErrRefreshRejected (enumeration-safe)
//   - the family is REVOKED in the families fake (the post-Rotate
//     side effect persisted)
func TestRefresh_ReuseDetected_RevokesFamilyAndReturnsRejected(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)

	// First refresh — legitimate rotation.
	first, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if err != nil {
		t.Fatalf("first Handle: %v", err)
	}
	_ = first

	// Replay original plaintext — should trigger reuse detection.
	_, err = rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected on reuse", err)
	}
	// Family revoked side effect persisted.
	fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
	if err != nil {
		t.Fatalf("ListActiveForPerson: %v", err)
	}
	if len(fams) != 0 {
		t.Fatalf("ListActiveForPerson: got %d families, want 0 (family must be revoked)", len(fams))
	}
}

// TestRefresh_OtherRotateError_NoPersistAndReturnsRejected covers
// the rotate-error-but-not-reuse branch: revoked family, expired
// token, unknown-token-in-family. Per refresh.go: no state change to
// persist; surface ErrRefreshRejected directly. We exercise the
// "family already revoked" path — revoke the family out-of-band,
// then attempt a refresh with the still-valid plaintext.
func TestRefresh_OtherRotateError_NoPersistAndReturnsRejected(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)

	// Out-of-band revoke the family to put Rotate into the ErrRevoked
	// branch.
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	if err := rig.families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke("admin-out-of-band", testNow)
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	_, err = rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected on revoked-family rotate", err)
	}
	after, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	if got := after.RevokeReason(); got != "admin-out-of-band" {
		t.Errorf("revoke reason = %q, want the first one kept", got)
	}
}

// TestRefresh_UpdateByIDError_Wrapped covers the families.UpdateByID
// plumbing-error branch — surfaces as a wrapped "refresh: persist
// rotation" error.
func TestRefresh_UpdateByIDError_Wrapped(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)

	sentinel := errors.New("pgx: serialization failure")
	rig.families.updateByIDErr = sentinel

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if err == nil {
		t.Fatal("expected wrapped UpdateByID error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("got %v, want chain containing %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "persist rotation") {
		t.Errorf("err msg %q missing 'persist rotation' prefix", err.Error())
	}
}

// ----- post-rotate aggregate-state branches -------------------------------

// A session that must end but cannot be revoked is a server fault: answering "rejected" would
// report an ended session whose family is still alive.
func TestRefresh_RevocationFailure_IsNotARefusal(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]func(*testing.T, *refreshRig, refreshFixture){
		"no active membership": func(_ *testing.T, rig *refreshRig, _ refreshFixture) {
			rig.memberships.getActiveForPersonErr = membership.ErrNotFound
		},
		"person may not sign in": func(t *testing.T, rig *refreshRig, fx refreshFixture) {
			if err := rig.persons.UpdateByID(t.Context(), fx.person.ID(), func(p *person.Person) (bool, error) {
				return true, p.GloballySuspend("fraud review", testNow)
			}); err != nil {
				t.Fatal(err)
			}
		},
		"session replaced": func(t *testing.T, rig *refreshRig, fx refreshFixture) {
			startSessionIn(t, rig, fx.person.ID(), person.SessionCompany{TenantID: fx.tenant.ID().String(), MembershipID: fx.mem.ID().String()})
		},
		"company suspended": func(t *testing.T, rig *refreshRig, fx refreshFixture) {
			if err := rig.tenants.UpdateByID(t.Context(), fx.tenant.ID(), func(tn *tenant.Tenant) (bool, error) {
				return true, tn.Suspend("unpaid", testNow)
			}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRefreshRig(t)
			fx := seedFullRefreshFixture(t, rig)
			refuse(t, rig, fx)
			sentinel := errors.New("pgx: connection reset")
			rig.families.revokeErr = sentinel

			_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
			if !errors.Is(err, sentinel) || errors.Is(err, command.ErrRefreshRejected) {
				t.Fatalf("got %v, want the revocation failure and not a refusal", err)
			}
		})
	}
}

// TestRefresh_PersonDeactivated_RevokesFamilyAndRejects covers the
// post-rotate !IsActive() branch — operator deactivated the Person
// AFTER family creation; the refresh kills the family with reason
// "person-no-longer-active" + returns ErrRefreshRejected.
func TestRefresh_PersonDeactivated_RevokesFamilyAndRejects(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	// Build Person as deactivated FROM THE START — refresh resolves
	// Person AFTER rotation, so the inactive flag triggers the revoke
	// branch.
	p := newPersonInactive(t)
	if err := rig.persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	tn := newTenantWithSlug(t, "deactivated-acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	m := activeMembership(t, p, tn)
	if err := rig.memberships.Add(t.Context(), m); err != nil {
		t.Fatalf("memberships.Add: %v", err)
	}
	pt := seedFamilyForPerson(t, rig, p, tn)

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: pt,
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected for deactivated Person", err)
	}
	// Family revoked side effect persisted.
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatalf("ListActiveForPerson: %v", err)
	}
	if len(fams) != 0 {
		t.Fatalf("ListActiveForPerson: got %d, want 0 (family must be revoked)", len(fams))
	}
}

// TestRefresh_PersonLookupError_Wrapped covers the persons.GetByID
// error wrap: "refresh: resolve person: <wrapped>".
func TestRefresh_PersonLookupError_Wrapped(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	sentinel := errors.New("pgx: timeout")
	rig.persons.getByIDErr = sentinel

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if err == nil {
		t.Fatal("expected wrapped person error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("got %v, want chain containing %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "resolve person") {
		t.Errorf("err msg %q missing 'resolve person' prefix", err.Error())
	}
}

// TestRefresh_TenantLookupError_Wrapped covers the tenants.GetByID
// error wrap: "refresh: resolve tenant: <wrapped>".
func TestRefresh_TenantLookupError_Wrapped(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	sentinel := errors.New("pgx: connection failure")
	rig.tenants.getByIDErr = sentinel

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if err == nil {
		t.Fatal("expected wrapped tenant error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("got %v, want chain containing %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "resolve tenant") {
		t.Errorf("err msg %q missing 'resolve tenant' prefix", err.Error())
	}
}

// TestRefresh_NoActiveMembership_RevokesFamilyAndRejects covers the
// memberships.GetActiveForPersonInTenant not-found branch — the person holds no
// Active membership in the family's company any more; family killed.
func TestRefresh_NoActiveMembership_RevokesFamilyAndRejects(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	// Force the lookup to fail — caller's branch revokes + rejects.
	rig.memberships.getActiveForPersonErr = membership.ErrNotFound

	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected", err)
	}
	// Toggle off the error so we can inspect the family state.
	rig.memberships.getActiveForPersonErr = nil
	fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
	if err != nil {
		t.Fatalf("ListActiveForPerson: %v", err)
	}
	if len(fams) != 0 {
		t.Fatalf("ListActiveForPerson: got %d, want 0", len(fams))
	}
}

// TestRefresh_ResolverError_Wrapped covers the resolver.ResolveAuth
// error branch. We force the membership-lookup path inside the
// resolver to fail by deleting the role the membership references —
// the resolver itself never errors on missing roles (it silently
// drops them), so to hit the resolver error branch we substitute a
// roles repo that fails GetByIDs. Inline via a tiny decorator.
func TestRefresh_ResolverError_Wrapped(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	// Seed a role assignment on the membership so the resolver's
	// GetByIDs path is reached.
	fx := seedFullRefreshFixture(t, rig)
	roleID := mustAssignNewRole(t, fx.mem)

	// Replace rig.roles with an error-injecting decorator by re-wiring
	// a fresh handler — the rig's roles handle isn't used by the
	// handler directly (resolver holds it). Build a fresh handler with
	// the injected roles.
	failRoles := &rolesErrRepo{getByIDsErr: errors.New("pgx: roles down")}
	resolver := permissions.NewResolver(rig.memberships, failRoles, func() time.Time { return testNow })
	h := command.NewRefreshHandler(
		rig.families, rig.persons, rig.logins, rig.memberships, rig.tenants,
		resolver, rig.issuer, unlimitedAttempts{}, func() time.Time { return testNow }, 14*24*time.Hour, 14*24*time.Hour,
		0, refreshTestSuccessorKey, func() refreshtoken.TokenID { return refreshtoken.TokenID(ids.NewV7().String()) }, fakeUoW{},
	)
	// Sanity — silence unused.
	_ = roleID

	_, err := h.Handle(t.Context(), command.RefreshCommand{
		RefreshTokenPlain: fx.plaintext,
	})
	if err == nil {
		t.Fatal("expected wrapped resolver error, got nil")
	}
	if !strings.Contains(err.Error(), "resolve permissions") {
		t.Errorf("err msg %q missing 'resolve permissions' prefix", err.Error())
	}
}

// ----- helpers -------------------------------------------------------------

// refreshmintHashOf re-derives the hash from plaintext via the
// production helper. Used to look up the family by hash for out-of-
// band state manipulation in tests.
func refreshmintHashOf(t *testing.T, plaintext string) refreshtoken.TokenHash {
	t.Helper()
	h, err := refreshtoken.NewTokenHash(refreshmint.HashOf(plaintext))
	if err != nil {
		t.Fatalf("NewTokenHash: %v", err)
	}
	return h
}

// rolesErrRepo is the minimal error-injecting decorator over the role
// repository contract used by the resolver-error wrap test. Implements
// the [role.Repository] interface from the domain package.
type rolesErrRepo struct {
	getByIDsErr error
}

func (r *rolesErrRepo) GetByIDs(_ context.Context, _ tenancy.ID, _ []role.ID) ([]*role.Role, error) {
	return nil, r.getByIDsErr
}
func (r *rolesErrRepo) GetByIDsIncludingInactive(context.Context, tenancy.ID, []role.ID) ([]*role.Role, error) {
	return nil, r.getByIDsErr
}
func (r *rolesErrRepo) Add(context.Context, *role.Role) error { return nil }
func (r *rolesErrRepo) UpdateByID(context.Context, tenancy.ID, role.ID, func(*role.Role) (bool, error)) error {
	return nil
}
func (r *rolesErrRepo) GetByID(context.Context, tenancy.ID, role.ID) (*role.Role, error) {
	return nil, role.ErrNotFound
}
func (r *rolesErrRepo) GetByTenantAndName(context.Context, tenancy.ID, string) (*role.Role, error) {
	return nil, role.ErrNotFound
}
func (r *rolesErrRepo) ListByTenant(context.Context, tenancy.ID) ([]*role.Role, error) {
	return nil, nil
}

// mustAssignNewRole grants a fresh test role to the membership and
// returns the role ID. Wraps role.New + Membership.AssignRole for the
// resolver-error test.
func mustAssignNewRole(t *testing.T, m *membership.Membership) role.ID {
	t.Helper()
	r, err := role.New(
		role.ID(ids.NewV7().String()), m.TenantID(), "test-role-refresh",
		false, role.HierarchyLevelDefault, false, testNow,
	)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := m.AssignRole(r.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	return r.ID()
}

// TestRefresh_PersonGloballySuspended_RevokesFamilyAndRejects: the silent refresh
// must not mint a fresh token for a globally suspended person while the
// suspension's cascade lags (hierarchy round 6).
func TestRefresh_PersonGloballySuspended_RevokesFamilyAndRejects(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	base := newTestPerson(t)
	p := person.UnmarshalFromDB(person.Snapshot{
		ID: base.ID(), Email: base.Email(), FirstName: base.FirstName(), LastName: base.LastName(),
		IsActive:            true,
		IsGloballySuspended: true, GlobalSuspensionReason: "fraud review", GloballySuspendedAt: testNow, CreatedAt: base.CreatedAt(),
	})
	if err := rig.persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	tn := newTenantWithSlug(t, "susp-acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	if err := rig.memberships.Add(t.Context(), activeMembership(t, p, tn)); err != nil {
		t.Fatalf("memberships.Add: %v", err)
	}
	pt := seedFamilyForPerson(t, rig, p, tn)

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: pt})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v (token %q), want ErrRefreshRejected for a suspended Person", err, res.AccessToken)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil || len(fams) != 0 {
		t.Fatalf("ListActiveForPerson: %d families, %v; want the family revoked", len(fams), err)
	}
}

// ----- grace window (ADR 0068 D10) -------------------------------------------

// graceRefresh presents plain from the client "client-A".
func graceRefresh(t *testing.T, rig *refreshRig, plain string) (command.RefreshResult, error) {
	t.Helper()
	return graceRefreshFrom(t, rig, "client-A", plain)
}

// graceRefreshFrom presents plain from the named client (the request context's
// client key; "" is a request with no client).
func graceRefreshFrom(t *testing.T, rig *refreshRig, client, plain string) (command.RefreshResult, error) {
	t.Helper()
	return rig.handler.Handle(argon2.WithClient(t.Context(), client), command.RefreshCommand{RefreshTokenPlain: plain})
}

func TestRefresh_Grace_SameTokenTwiceGetsTheSameSuccessor(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)

	first, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	clock = clock.Add(10 * time.Second)
	second, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatalf("replay inside the window: %v", err)
	}
	if first.RefreshTokenPlain != second.RefreshTokenPlain || first.RefreshTokenPlain == fx.plaintext {
		t.Fatalf("replay must return the same, new successor: %q vs %q", first.RefreshTokenPlain, second.RefreshTokenPlain)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
	if err != nil || len(fams) != 1 {
		t.Fatalf("family must stay active: %d %v", len(fams), err)
	}
	if n := len(fams[0].AllTokens()); n != 2 {
		t.Fatalf("a replay writes no rotation: %d tokens, want 2", n)
	}
	// The returned successor is the real chain head: it rotates on.
	if _, err := graceRefresh(t, rig, first.RefreshTokenPlain); err != nil {
		t.Fatalf("successor must be usable: %v", err)
	}
}

func TestRefresh_Grace_OutsideTheWindowIsReuse(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	if _, err := graceRefresh(t, rig, fx.plaintext); err != nil {
		t.Fatalf("first: %v", err)
	}
	clock = clock.Add(31 * time.Second)
	if _, err := graceRefresh(t, rig, fx.plaintext); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("late replay: got %v, want ErrRefreshRejected", err)
	}
	if fams, _ := rig.families.ListActiveForPerson(t.Context(), fx.person.ID()); len(fams) != 0 {
		t.Fatalf("a late replay must revoke the family: %d active", len(fams))
	}
}

func TestRefresh_Grace_TwoGenerationsOldIsReuseInsideTheWindow(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	first, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := graceRefresh(t, rig, first.RefreshTokenPlain); err != nil {
		t.Fatalf("second: %v", err)
	}
	clock = clock.Add(time.Second)
	if _, err := graceRefresh(t, rig, fx.plaintext); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("a token two generations old: got %v, want ErrRefreshRejected", err)
	}
	if fams, _ := rig.families.ListActiveForPerson(t.Context(), fx.person.ID()); len(fams) != 0 {
		t.Fatalf("family must be revoked: %d active", len(fams))
	}
}

func TestRefresh_Grace_NeverReturnsATokenForARevokedFamily(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	first, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	if err := rig.families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke("password-changed", clock)
	}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	res, err := graceRefresh(t, rig, fx.plaintext)
	if !errors.Is(err, command.ErrRefreshRejected) || res.AccessToken != "" || res.RefreshTokenPlain != "" {
		t.Fatalf("replay on a revoked family: %+v %v", res, err)
	}
	if _, err := graceRefresh(t, rig, first.RefreshTokenPlain); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("successor on a revoked family: %v", err)
	}
	cur, _ := rig.families.GetByID(t.Context(), fam.ID())
	if cur.RevokeReason() != "password-changed" {
		t.Fatalf("revocation reason overwritten: %q", cur.RevokeReason())
	}
}

func TestNewRefreshHandler_ShortSuccessorKeyPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("a successor key under 32 bytes must panic at construction")
		}
	}()
	_ = command.NewRefreshHandler(nil, nil, logintest.NewFakeRepository(), nil, nil, nil, nil, unlimitedAttempts{}, nil, time.Hour, time.Hour, time.Second, []byte("short"), nil, nil) // arch-test:ignore-err - test fixture setup
}

// ----- absolute lifetime (fix round 13, item 12) -------------------------------

// A session ends at its absolute lifetime, counted from the login, however often it
// was rotated: a family refreshed every day is refused on the first refresh after
// day 14, answers 401 with the session-expired reason, and is revoked.
func TestRefresh_AbsoluteLifetime_EndsAnOtherwiseHealthySession(t *testing.T) {
	t.Parallel()
	const abs = 14 * 24 * time.Hour
	clock := testNow
	rig := newRefreshRigGrace(t, 0, &clock)
	fx := seedFullRefreshFixture(t, rig)

	plain := fx.plaintext
	for day := 1; day <= 13; day++ {
		clock = testNow.Add(time.Duration(day) * 24 * time.Hour)
		res, err := graceRefresh(t, rig, plain)
		if err != nil {
			t.Fatalf("day %d: %v", day, err)
		}
		plain = res.RefreshTokenPlain
	}
	// One second before the deadline: still allowed.
	clock = testNow.Add(abs - time.Second)
	res, err := graceRefresh(t, rig, plain)
	if err != nil {
		t.Fatalf("one second before the absolute lifetime: %v", err)
	}
	plain = res.RefreshTokenPlain

	// One second after: refused, with the distinct reason, and the family is dead.
	clock = testNow.Add(abs + time.Second)
	_, err = graceRefresh(t, rig, plain)
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionExpired) {
		t.Fatalf("one second after: %v, want ErrRefreshRejected + ErrSessionExpired", err)
	}
	fam, gerr := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, plain))
	if gerr != nil {
		t.Fatal(gerr)
	}
	if !fam.IsRevoked() || fam.RevokeReason() != refreshtoken.RevokeReasonAbsoluteTTL {
		t.Fatalf("family revoked=%v reason=%q, want revoked with absolute_ttl", fam.IsRevoked(), fam.RevokeReason())
	}
	// The reason is only the session's own: a plain unknown token has none.
	if _, err := graceRefresh(t, rig, "unknown-token-plaintext"); errors.Is(err, command.ErrSessionExpired) {
		t.Fatal("an unknown token must not answer session_expired")
	}
}

// ----- grace replay is bound to the client that consumed the token (fix round 13, item 3) --

func TestRefresh_Grace_AnotherClientIsReuse_AndTheFamilyIsRevoked(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	first, err := graceRefreshFrom(t, rig, "victim", fx.plaintext)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	clock = clock.Add(2 * time.Second)
	res, err := graceRefreshFrom(t, rig, "thief", fx.plaintext)
	if !errors.Is(err, command.ErrRefreshRejected) || res.RefreshTokenPlain != "" || res.AccessToken != "" {
		t.Fatalf("another client inside the window: %+v %v, want ErrRefreshRejected and no token", res, err)
	}
	// The victim's successor is dead too: the family is revoked.
	if _, err := graceRefreshFrom(t, rig, "victim", first.RefreshTokenPlain); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("the victim's successor after the theft: %v, want ErrRefreshRejected", err)
	}
	if fams, _ := rig.families.ListActiveForPerson(t.Context(), fx.person.ID()); len(fams) != 0 {
		t.Fatalf("family must be revoked: %d active", len(fams))
	}
}

func TestRefresh_Grace_ThreeReplaysThenReuse(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	first, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	for i := 1; i <= refreshtoken.MaxGraceReplays; i++ {
		clock = clock.Add(time.Second)
		again, err := graceRefresh(t, rig, fx.plaintext)
		if err != nil || again.RefreshTokenPlain != first.RefreshTokenPlain {
			t.Fatalf("replay %d: %v same=%v", i, err, again.RefreshTokenPlain == first.RefreshTokenPlain)
		}
	}
	clock = clock.Add(time.Second)
	if _, err := graceRefresh(t, rig, fx.plaintext); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("replay %d: %v, want ErrRefreshRejected", refreshtoken.MaxGraceReplays+1, err)
	}
	if fams, _ := rig.families.ListActiveForPerson(t.Context(), fx.person.ID()); len(fams) != 0 {
		t.Fatalf("the budget overrun must revoke the family: %d active", len(fams))
	}
}

// A request that carries no client (a worker, a test without the middleware) can
// rotate, but its token is replayable by nobody.
func TestRefresh_Grace_NoClientMeansNoReplay(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	if _, err := graceRefreshFrom(t, rig, "", fx.plaintext); err != nil {
		t.Fatalf("rotate without a client: %v", err)
	}
	if _, err := graceRefreshFrom(t, rig, "", fx.plaintext); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("replay of a token consumed without a client: %v, want ErrRefreshRejected", err)
	}
}

// Only a keyed hash of the client reaches storage, and it differs per family.
func TestRefresh_Grace_StoresAnHMACOfTheClientNeverTheClient(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	fx := seedFullRefreshFixture(t, rig)
	const client = "203.0.113.77"
	if _, err := graceRefreshFrom(t, rig, client, fx.plaintext); err != nil {
		t.Fatal(err)
	}
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	stored := fam.AllTokens()[0].ConsumedClient()
	bindingKey, err := refreshmint.DeriveClientBindingKey(refreshTestSuccessorKey)
	if err != nil {
		t.Fatal(err)
	}
	if want := refreshmint.ClientBinding(bindingKey, fam.ID(), client); stored != want || stored == "" || strings.Contains(stored, client) {
		t.Fatalf("stored binding %q, want the HMAC %q and no trace of the address", stored, want)
	}
	if other := refreshmint.ClientBinding(bindingKey, refreshtoken.FamilyID("another-family"), client); other == stored {
		t.Fatal("the binding must differ across families")
	}
}

// Every grace presentation is logged (a WARN when refused) with the family and the
// outcome and nothing about the client; the counter is a no-op without a provider.
func TestRefresh_Grace_LogsEveryReplayWithoutTheClient(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig := newRefreshRigGrace(t, 30*time.Second, &clock)
	var buf strings.Builder
	rig.handler = rig.handler.WithLogger(slog.New(slog.NewTextHandler(&buf, nil)))
	fx := seedFullRefreshFixture(t, rig)
	if _, err := graceRefreshFrom(t, rig, "198.51.100.9", fx.plaintext); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("a first rotation is not a replay, got a log line: %s", buf.String())
	}
	if _, err := graceRefreshFrom(t, rig, "198.51.100.9", fx.plaintext); err != nil {
		t.Fatal(err)
	}
	if _, err := graceRefreshFrom(t, rig, "198.51.100.66", fx.plaintext); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatal("the other client must be refused")
	}
	out := buf.String()
	for _, want := range []string{"outcome=same_client", "level=INFO", "outcome=refused_other_client", "level=WARN", "family_id="} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q in: %s", want, out)
		}
	}
	for _, leak := range []string{"198.51.100", fx.plaintext} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q in: %s", leak, out)
		}
	}
}

// A refreshed access token still names the same session (the family survives rotation).
func TestRefresh_AccessTokenKeepsItsFamily(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if claims.FamilyID == "" {
		t.Fatal("a refreshed token carries no family_id")
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
	if err != nil || len(fams) != 1 || fams[0].ID().String() != claims.FamilyID {
		t.Errorf("family_id = %q, families %v (%v); want the one rotated family", claims.FamilyID, fams, err)
	}
}

// Refresh meets no per-address limit (owner decision 2026-11-29): its budget is the
// session's, keyed by the person the presented token's family belongs to (one device
// at a time, so the person is the session), so every device behind one office address
// refreshes on its own budget. Keying by the person, not the family id, bounds the
// limiter's keys by the number of people: a person who keeps the refresh token of
// every family they ever opened (each sign-in revokes the last) cannot fill the key
// table and lock every other session out (review PSR-M1). A refused refresh rotates
// nothing.
func TestRefresh_PerSessionAttemptBudget(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	budget := &spyAttempts{left: 1}
	h := rig.within(budget)

	first, err := h.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	_, err = h.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: first.RefreshTokenPlain})
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) || tooMany.RetryAfter <= 0 {
		t.Fatalf("second refresh over the budget: %v, want signin.TooManyAttemptsError carrying the wait", err)
	}
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, first.RefreshTokenPlain))
	if err != nil {
		t.Fatal(err)
	}
	if len(budget.keys) != 2 || budget.keys[0] != fam.PersonID().String() || budget.keys[1] != fam.PersonID().String() {
		t.Fatalf("budget keyed by %v, want the person id %s twice", budget.keys, fam.PersonID())
	}
	if cur := fam.CurrentToken(); cur == nil || !cur.Hash().Equal(refreshmintHashOf(t, first.RefreshTokenPlain)) {
		t.Fatal("a refused refresh rotated the family")
	}
}

// A token that names no session spends no budget (there is no session to key), and is
// refused as before.
func TestRefresh_AnUnknownTokenSpendsNoBudget(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	budget := &spyAttempts{left: 5}
	h := rig.within(budget)
	if _, err := h.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: "not-a-token-anyone-was-given"}); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("err = %v, want ErrRefreshRejected", err)
	}
	if len(budget.keys) != 0 {
		t.Fatalf("budget consulted for an unknown token: %v", budget.keys)
	}
}

// The device a sign-in elsewhere ended: its family was revoked as session_replaced, so
// its refresh answers ErrRefreshRejected together with ErrSessionReplaced (the BFF
// says why), and mints nothing.
func TestRefresh_ASessionEndedBySignInElsewhereAnswersSessionReplaced(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	signInElsewhere(t, rig, fx)
	if err := rig.families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke(refreshtoken.RevokeReasonSessionReplaced, testNow)
	}); err != nil {
		t.Fatal(err)
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionReplaced) {
		t.Fatalf("err = %v (token %q), want ErrRefreshRejected and ErrSessionReplaced", err, res.AccessToken)
	}
}

// ADR 0079 (review T7 M1): a session a company switch ended answers like one a sign-in
// elsewhere ended (the switch's new session replaced it): ErrSessionReplaced, the same reason the
// access token of that session already gets from authn.
func TestRefresh_ASessionEndedByACompanySwitchAnswersSessionReplaced(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	signInElsewhere(t, rig, fx)
	if err := rig.families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke(refreshtoken.RevokeReasonCompanySwitched, testNow)
	}); err != nil {
		t.Fatal(err)
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionReplaced) {
		t.Fatalf("err = %v (token %q), want ErrRefreshRejected and ErrSessionReplaced", err, res.AccessToken)
	}
}

// A family that is not the person's current session (a sign-in elsewhere committed
// while this refresh ran, or a session from before the column existed) is ended as
// replaced at its refresh, and no token is minted for it.
func TestRefresh_AFamilyThatIsNotTheCurrentSessionIsEndedAsReplaced(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	signInElsewhere(t, rig, fx)

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionReplaced) {
		t.Fatalf("err = %v (token %q), want ErrRefreshRejected and ErrSessionReplaced", err, res.AccessToken)
	}
	got, err := rig.families.GetByID(t.Context(), fam.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsRevoked() || got.RevokeReason() != refreshtoken.RevokeReasonSessionReplaced {
		t.Fatalf("family revoked=%v reason=%q, want revoked as session_replaced", got.IsRevoked(), got.RevokeReason())
	}
}

// The refreshed token of the current session names that session, like the login's.
func TestRefresh_TheTokenNamesTheCurrentSession(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	p, err := rig.persons.GetByID(t.Context(), fx.person.ID())
	if err != nil {
		t.Fatal(err)
	}
	if claims.FamilyID == "" || person.SessionID(claims.FamilyID) != onlySession(t, p) {
		t.Fatalf("family_id %q, want the current session %q", claims.FamilyID, onlySession(t, p))
	}
}

// signInElsewhere makes a new session the current one of the fixture's login, as a
// sign-in on another device does.
func signInElsewhere(t *testing.T, rig *refreshRig, fx refreshFixture) {
	t.Helper()
	startSessionIn(t, rig, fx.person.ID(), person.SessionCompany{TenantID: fx.tenant.ID().String(), MembershipID: fx.mem.ID().String()})
}

func startSessionIn(t *testing.T, rig *refreshRig, id person.ID, in person.SessionCompany) {
	t.Helper()
	if err := rig.persons.UpdateByID(t.Context(), id, func(p *person.Person) (bool, error) {
		return true, p.StartSession(person.SessionID(ids.NewV7().String()), in, testNow)
	}); err != nil {
		t.Fatal(err)
	}
}

// One device per login (fix round 1, I1): a session the same person opened in another
// company leaves this one current, and its refresh succeeds.
func TestRefresh_ASessionInAnotherCompanyLeavesThisOneCurrent(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	startSessionIn(t, rig, fx.person.ID(), person.SessionCompany{TenantID: ids.NewV7().String(), MembershipID: ids.NewV7().String()})

	if _, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext}); err != nil {
		t.Fatalf("refresh after a sign-in in another company = %v, want success", err)
	}
}

// A refresh keeps what the session proved: the rotated token still says a second factor was given
// and when it was last re-proven.
func TestRefresh_CarriesTheSecondFactorIntoTheNewToken(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
	if err != nil || len(fams) != 1 {
		t.Fatalf("families %d (%v), want the seeded one", len(fams), err)
	}
	if err := rig.families.UpdateByID(t.Context(), fams[0].ID(), func(f *refreshtoken.Family) (bool, error) {
		f.RecordSecondFactor(testNow)
		f.KeepStepUp(testNow)
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateByID: %v", err)
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !slices.Equal(claims.Amr, []string{"pwd", "otp"}) || !claims.StepUpTime().Equal(testNow) {
		t.Fatalf("amr %v step_up_at %v, want [pwd otp] at %v", claims.Amr, claims.StepUpTime(), testNow)
	}
}
