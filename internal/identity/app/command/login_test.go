package command_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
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
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// login_test.go — handler-unit tests for the LoginHandler. The
// negative branches are pure handler orchestration over the AuthRouter
// contract + argon2 verify + best-effort lockout persistence; the
// happy path covers refresh-family mint + JWT issuance with claim-
// shape locks. No SQL contract is exercised — per TDL canon §6 + ADR
// 0062 the coverage belongs at the fake-backed unit layer, not the
// integration tier.

// loginTestSigningKey is the deterministic HS256 secret used by the
// happy-path / claim-shape login tests. 32+ bytes per RFC 7518 §3.2.
// Kept local to login_test.go to avoid collisions with the impersonation
// test's own key constant.
//
// nolint:gochecknoglobals // test fixture constant
var loginTestSigningKey = jwt.SigningKey{
	KeyID:  "login-test-key",
	Secret: []byte("login-test-secret-bytes-32-plus-bytes!"),
}

// fakeAuthRouter is a minimal in-memory AuthRouter for handler-unit
// tests. The contract method `ResolveByEmail` is the single seam the
// Login handler exercises; the fake mirrors the SQL adapter's
// observable shape (returns person.ErrNotFound for unknown email;
// returns the seeded person with a sign-in candidate per current
// membership, its login read from logins).
//
// resolveErr — when non-nil + not ErrNotFound — is propagated so the
// handler's "non-ErrNotFound" branch can be exercised.
type fakeAuthRouter struct {
	byEmail map[email.Address]struct {
		p *person.Person
		m *membership.Membership
	}
	resolveErr error
	loads      atomic.Int32
	// tenantStatus is what the fake reports for every membership's tenant (the zero value,
	// StatusUnknown, is reported as active); a test sets it to simulate a tenant that changed
	// between the verify and the session insert.
	tenantStatus tenant.Status
	// more are further memberships of a person, by email (ADR 0079: Active in several
	// companies); names and statuses name a company and override tenantStatus for it.
	more  map[email.Address][]*membership.Membership
	names map[tenancy.ID]string
	// slugs name a company's slug (the platform company's staff sign in with a second factor).
	slugs    map[tenancy.ID]string
	statuses map[tenancy.ID]tenant.Status
	// logins are the memberships' logins (ADR 0079 amendment: a login is (company, email)); the
	// rig's login handler reads the same fake.
	logins *logintest.FakeRepository
	// onLoad, when set, runs as the session step loads the membership: after the verify, before the
	// session transaction.
	onLoad func()
}

// credentials is the fake's login store, made on first use.
func (f *fakeAuthRouter) credentials() *logintest.FakeRepository {
	if f.logins == nil {
		f.logins = logintest.NewFakeRepository()
	}
	return f.logins
}

// givePassword makes plain the member's own password on m's login (no forced change).
func (f *fakeAuthRouter) givePassword(t *testing.T, m *membership.Membership, plain string) *login.Login {
	t.Helper()
	return seedPassword(t, f.credentials(), m, plain)
}

// memberRouter is a router for p, a member of one company whose login holds plain, and the
// stored hash of that login.
func memberRouter(t *testing.T, p *person.Person, plain string) (*fakeAuthRouter, string) {
	t.Helper()
	m := someMembership(t, p)
	router := routerFor(p, m)
	return router, router.givePassword(t, m, plain).PasswordHash().String()
}

// lockedRouter is a router for p, a member of one company whose login holds plain and is locked
// by MaxFailedLogins earlier wrong passwords, and that login.
func lockedRouter(t *testing.T, p *person.Person, plain string) (*fakeAuthRouter, *login.Login) {
	t.Helper()
	m := someMembership(t, p)
	router := routerFor(p, m)
	router.givePassword(t, m, plain)
	return router, failLogin(t, router.credentials(), m, person.MaxFailedLogins)
}

// loginCounts is the failed-attempt count of every login the router holds, by membership.
func loginCounts(router command.AuthRouter) map[memberid.ID]int {
	out := map[memberid.ID]int{}
	if f, ok := router.(*fakeAuthRouter); ok && f.logins != nil {
		for _, l := range f.logins.Logins() {
			out[l.MembershipID()] = l.FailedLoginCount()
		}
	}
	return out
}

// seedPassword stores m's login with plain as the member's own password, no event.
func seedPassword(t *testing.T, logins *logintest.FakeRepository, m *membership.Membership, plain string) *login.Login {
	t.Helper()
	l := login.UnmarshalFromDB(login.Snapshot{Owner: login.OwnerOf(m), PasswordHash: hashOf(t, plain), SecurityStamp: person.NewSecurityStamp(ids.NewV7())})
	logins.Seed(l)
	return l
}

// seedTemporaryPassword stores m's login with plain as an admin-issued temporary password
// (forced change) living until expiresAt, no event.
func seedTemporaryPassword(t *testing.T, logins *logintest.FakeRepository, m *membership.Membership, plain string, expiresAt time.Time) *login.Login {
	t.Helper()
	l := login.UnmarshalFromDB(login.Snapshot{
		Owner: login.OwnerOf(m), PasswordHash: hashOf(t, plain), SecurityStamp: person.NewSecurityStamp(ids.NewV7()),
		MustChangePassword: true, TemporaryPasswordExpiresAt: expiresAt,
	})
	logins.Seed(l)
	return l
}

// loginOf is m's stored login.
func loginOf(t *testing.T, logins *logintest.FakeRepository, id memberid.ID) *login.Login {
	t.Helper()
	l, err := logins.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("login of %s: %v", id, err)
	}
	return l
}

// failLogin registers n wrong passwords at testNow on m's login (it must hold one) and answers
// the login after them (the lockout is the login's, ADR 0079 amendment fix round 1, C1).
func failLogin(t *testing.T, logins *logintest.FakeRepository, m *membership.Membership, n int) *login.Login {
	t.Helper()
	err := logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		for range n {
			l.RegisterFailedLogin(testNow)
		}
		l.PullEvents()
		return true, nil
	})
	if err != nil {
		t.Fatalf("fail login: %v", err)
	}
	return loginOf(t, logins, m.ID())
}

// hashOf is the stored hash of plain.
func hashOf(t *testing.T, plain string) person.PasswordHash {
	t.Helper()
	encoded, err := argon2.Hash(plain)
	if err != nil {
		t.Fatalf("argon2.Hash: %v", err)
	}
	h, err := person.NewPasswordHash(encoded)
	if err != nil {
		t.Fatalf("NewPasswordHash: %v", err)
	}
	return h
}

// status is the status the fake reports for tenant id now.
func (f *fakeAuthRouter) status(id tenancy.ID) tenant.Status {
	if st, ok := f.statuses[id]; ok {
		return st
	}
	if f.tenantStatus == tenant.StatusUnknown {
		return tenant.StatusActive
	}
	return f.tenantStatus
}

// all is every seeded membership.
func (f *fakeAuthRouter) all() []*membership.Membership {
	var out []*membership.Membership
	for addr, row := range f.byEmail {
		if row.m != nil {
			out = append(out, row.m)
		}
		out = append(out, f.more[addr]...)
	}
	return out
}

// CheckSessionTarget is the in-transaction re-read of the facts a session depends
// on: the seeded membership's CURRENT status, owner and tenant, and its tenant's status.
func (f *fakeAuthRouter) CheckSessionTarget(_ context.Context, id memberid.ID) (command.SessionTarget, error) {
	for _, m := range f.all() {
		if m.ID() == id {
			return command.SessionTarget{
				PersonID:         m.PersonID(),
				TenantID:         m.TenantID(),
				MembershipActive: m.Status() == membership.StatusActive,
				TenantStatus:     f.status(m.TenantID()),
			}, nil
		}
	}
	return command.SessionTarget{}, membership.ErrNotFound
}

// ResolveByEmail answers the seeded person and a candidate per current (Active or Inactive)
// seeded membership with its login (none: no password), ordered by name then membership id like
// the SQL adapter.
func (f *fakeAuthRouter) ResolveByEmail(ctx context.Context, e email.Address) (*person.Person, []signin.Candidate, error) {
	if f.resolveErr != nil {
		return nil, nil, f.resolveErr
	}
	row, ok := f.byEmail[e]
	if !ok {
		return nil, nil, person.ErrNotFound
	}
	var candidates []signin.Candidate
	for _, m := range append([]*membership.Membership{row.m}, f.more[e]...) {
		if m == nil || (m.Status() != membership.StatusActive && m.Status() != membership.StatusInactive) {
			continue
		}
		c := signin.Candidate{
			Company: signin.Company{MembershipID: m.ID(), TenantID: m.TenantID(), Slug: f.slugs[m.TenantID()], DisplayName: f.names[m.TenantID()], TenantStatus: f.status(m.TenantID())},
			Active:  m.Status() == membership.StatusActive,
		}
		if l, err := f.credentials().GetByID(ctx, m.ID()); err == nil && l.PersonID() == row.p.ID() {
			c.Hash, c.Stamp = l.PasswordHash(), l.SecurityStamp().String()
			c.MustChangePassword, c.TemporaryPasswordExpiresAt = l.MustChangePassword(), l.TemporaryPasswordExpiresAt()
			c.PasswordSetAt = l.PasswordSetAt()
		}
		candidates = append(candidates, c)
	}
	slices.SortFunc(candidates, func(a, b signin.Candidate) int {
		if c := strings.Compare(strings.ToLower(a.Company.DisplayName), strings.ToLower(b.Company.DisplayName)); c != 0 {
			return c
		}
		return strings.Compare(a.Company.MembershipID.String(), b.Company.MembershipID.String())
	})
	return row.p, candidates, nil
}

// LoadMembership returns the seeded membership by id (the real adapter hydrates
// roles and overrides here; the fake rows are hydrated already).
func (f *fakeAuthRouter) LoadMembership(_ context.Context, id memberid.ID) (*membership.Membership, error) {
	f.loads.Add(1)
	if f.onLoad != nil {
		f.onLoad()
	}
	for _, m := range f.all() {
		if m.ID() == id {
			return m, nil
		}
	}
	return nil, membership.ErrNotFound
}

// loginHandlerForFailurePaths constructs a LoginHandler wired with the
// minimum deps needed for the failure-only branches: the AuthRouter +
// person repo (for best-effort lockout persistence on wrong-password)
// + a real dummyHash (so the timing-equalization argon2.Verify runs
// against a valid PHC string). The rest of the deps (refresh families,
// tenants, resolver, jwt) are not reached on failure paths — passing
// nil exposes any drift where the failure branch accidentally falls
// through to the success path.
func loginHandlerForFailurePaths(t *testing.T, router command.AuthRouter, persons person.Repository) command.LoginHandler {
	t.Helper()
	return loginHandlerWithPhantom(t, router, persons, newFakePhantomLockout())
}

// loginHandlerWithPhantom is loginHandlerForFailurePaths over a caller-supplied
// phantom lockout, so enumeration tests can observe what the handler asks of it.
func loginHandlerWithPhantom(t *testing.T, router command.AuthRouter, persons person.Repository, phantom command.PhantomFailureCounter) command.LoginHandler {
	t.Helper()
	dummy, err := argon2.Hash("dummy-handler-unit-test")
	if err != nil {
		t.Fatalf("dummyHash: %v", err)
	}
	logins := logintest.NewFakeRepository()
	if f, ok := router.(*fakeAuthRouter); ok {
		logins = f.credentials()
	}
	return command.NewLoginHandler(
		router, logins,
		nil, // families — not reached on failure
		nil, // tenants — not reached on failure
		persons,
		nil, // resolver — not reached on failure
		nil, // jwt issuer — not reached on failure
		func() time.Time { return testNow },
		0, // refreshTTL — not reached on failure
		0, // idleTTL — not reached on failure
		dummy,
		func() refreshtoken.FamilyID { return refreshtoken.FamilyID("never-minted-on-failure") }, testNewTokenID,
		phantom,
		fakeUoW{},
	)
}

// wiredLoginRig groups the deps + handler for happy-path login tests.
// Built once via newLoginRig(t) per test so each test has its own
// fakes (TDL single-test-owner pattern — no cross-test shared state).
type wiredLoginRig struct {
	handler     command.LoginHandler
	router      *fakeAuthRouter
	families    *refreshtokentest.FakeRepository
	tenants     *tenanttest.FakeRepository
	persons     *persontest.FakeRepository
	memberships *membershiptest.FakeRepository
	roles       *roletest.FakeRepository
	logins      *logintest.FakeRepository
	issuer      *jwt.Issuer
	// clock is the rig's time (testNow until a test moves it).
	clock *time.Time
}

// newLoginRig wires a full LoginHandler over per-aggregate fakes + a
// real (test-signed) JWT issuer + permission resolver. Tests seed the
// fakes via the returned struct's repo handles before calling Handle.
func newLoginRig(t *testing.T) wiredLoginRig {
	t.Helper()
	return newLoginRigOver(t, fakeUoW{})
}

// newLoginRigOver is newLoginRig over the unit of work given.
func newLoginRigOver(t *testing.T, uow pg.UnitOfWork) wiredLoginRig {
	t.Helper()

	dummy, err := argon2.Hash("dummy-handler-unit-test")
	if err != nil {
		t.Fatalf("dummyHash: %v", err)
	}

	clock := new(time.Time)
	*clock = testNow
	now := func() time.Time { return *clock }
	issuer, err := jwt.NewIssuer(loginTestSigningKey, nil, now)
	if err != nil {
		t.Fatalf("jwt.NewIssuer: %v", err)
	}

	logins := logintest.NewFakeRepository()
	router := &fakeAuthRouter{byEmail: map[email.Address]struct {
		p *person.Person
		m *membership.Membership
	}{}, logins: logins}
	persons := persontest.NewFakeRepository()
	families := refreshtokentest.NewFakeRepository()
	tenants := tenanttest.NewFakeRepository()
	memberships := membershiptest.NewFakeRepository()
	roles := roletest.NewFakeRepository()
	resolver := permissions.NewResolver(memberships, roles, now)

	famSeq := 0
	mintFamilyID := func() refreshtoken.FamilyID {
		famSeq++
		// Deterministic UUID-shaped FamilyID for pinnable assertions.
		return refreshtoken.FamilyID(ids.NewV7().String())
	}

	h := command.NewLoginHandler(
		router, logins, families, tenants, persons, resolver, issuer,
		now, 14*24*time.Hour, 14*24*time.Hour, dummy, mintFamilyID, testNewTokenID, newFakePhantomLockout(), uow,
	)
	return wiredLoginRig{
		handler: h, router: router, families: families, tenants: tenants,
		persons: persons, memberships: memberships, roles: roles, logins: logins, issuer: issuer, clock: clock,
	}
}

// seedLoginCandidate seeds a Person + (optional) Membership into the
// rig, gives the membership's login plain as its password, and registers
// them with the AuthRouter for resolution by email.
func seedLoginCandidate(t *testing.T, rig wiredLoginRig, p *person.Person, m *membership.Membership, plain string) {
	t.Helper()
	if err := rig.persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	if m != nil {
		if err := rig.memberships.Add(t.Context(), m); err != nil {
			t.Fatalf("memberships.Add: %v", err)
		}
		seedPassword(t, rig.logins, m, plain)
	}
	rig.router.byEmail[p.Email()] = struct {
		p *person.Person
		m *membership.Membership
	}{p: p, m: m}
}

// newPersonInactive builds a Person + flips IsActive=false via the
// Snapshot path (the aggregate doesn't expose a Deactivate mutator —
// rehydration is the canonical way to construct deactivated state per
// TDL Wild Workouts canon).
func newPersonInactive(t *testing.T) *person.Person {
	t.Helper()
	live := newTestPerson(t)
	snap := person.Snapshot{
		ID:        live.ID(),
		Email:     live.Email(),
		FirstName: live.FirstName(),
		LastName:  live.LastName(),
		IsActive:  false, // <-- the load-bearing bit
		CreatedAt: live.CreatedAt(),
	}
	return person.UnmarshalFromDB(snap)
}

// newTenantWithSlug helper for the slug-driven IsPlatform claim test.
func newTenantWithSlug(t *testing.T, sStr string) *tenant.Tenant {
	t.Helper()
	tSlug, err := slug.New(sStr)
	if err != nil {
		t.Fatalf("slug.New: %v", err)
	}
	addr, _ := email.New("admin@" + sStr + ".test")
	tn, err := tenant.New(
		tenancy.ID(ids.NewV7().String()),
		tSlug, sStr+" Pharma Pvt Ltd", sStr+" Pharma", addr,
		testNow,
	)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	// Owner ruling 2026-11-21: only an active company's members sign in, and
	// registration creates an active company; the fixture is the registered shape.
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("tenant.Activate: %v", err)
	}
	tn.PullEvents()
	return tn
}

// activeMembership constructs an Active Membership for the supplied
// Person + Tenant. Convenience for happy-path test seeding.
func activeMembership(t *testing.T, p *person.Person, tn *tenant.Tenant) *membership.Membership {
	t.Helper()
	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		p.ID(), tn.ID(),
		memberid.ID(""), // no creator — system-bootstrapped
		testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	return m
}

// ----- existing failure-path tests -----------------------------------------

// TestLogin_UnknownEmail_ReturnsInvalidCredentials covers the
// unknown-email branch: AuthRouter returns person.ErrNotFound; the
// handler runs argon2.Verify against the dummy hash for timing
// equalization (OWASP API §A07 — credential enumeration defense); the
// observable is ErrInvalidCredentials.
//
// SQL coverage of `ErrNotFound` lives in the adapter integration
// tests (membership_repository_pg_test). This test only proves the
// HANDLER ORCHESTRATION on the unknown-email branch.
func TestLogin_UnknownEmail_ReturnsInvalidCredentials(t *testing.T) {
	t.Parallel()
	persons := persontestRepo(t) // empty
	router := &fakeAuthRouter{byEmail: map[email.Address]struct {
		p *person.Person
		m *membership.Membership
	}{}}
	h := loginHandlerForFailurePaths(t, router, persons)

	addr, _ := email.New("nobody@flow.test")
	_, err := h.Handle(t.Context(), command.LoginCommand{
		Email:    addr,
		Password: "any-password",
	})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("Handle: got %v, want ErrInvalidCredentials", err)
	}
}

// TestLogin_WrongPassword_ReturnsInvalidCredentials covers the
// wrong-password branch: AuthRouter returns the real (person,
// membership); argon2.Verify on the supplied plaintext returns
// ErrMismatch; the handler records the failed attempt via
// persons.UpdateLockoutState; observable is ErrInvalidCredentials.
//
// State assertion: the login's FailedLoginCount must increment by 1 (the canonical
// post-condition of RegisterFailedLogin).
func TestLogin_WrongPassword_ReturnsInvalidCredentials(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	persons := seedPersonRepo(t, p)

	// Person needs an Active Membership for the wrong-password branch
	// (m != nil); else the handler takes the "no Active Membership"
	// branch (which is a separate test case).
	m, err := membership.New(
		memberid.ID("11111111-1111-1111-1111-111111111111"),
		p.ID(),
		tenancy.ID("33333333-3333-3333-3333-333333333333"),
		memberid.ID(""),
		testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}

	router := routerFor(p, m)
	router.givePassword(t, m, "the-real-password")
	h := loginHandlerForFailurePaths(t, router, persons)

	priorFailed := loginOf(t, router.credentials(), m.ID()).FailedLoginCount()
	_, err = h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: "WRONG-password",
	})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("Handle: got %v, want ErrInvalidCredentials", err)
	}
	if got := loginOf(t, router.credentials(), m.ID()).FailedLoginCount(); got != priorFailed+1 {
		t.Fatalf("FailedLoginCount: got %d, want %d (RegisterFailedLogin not invoked)", got, priorFailed+1)
	}
}

// persontestRepo is a one-line alias so the test reads "empty repo for
// the unknown-email scenario" rather than the longer call chain.
func persontestRepo(t *testing.T) person.Repository {
	t.Helper()
	return seedPersonRepo(t, nil)
}

// ----- happy path + claim shape --------------------------------------------

// TestLogin_HappyPath_IssuesTokensAndJWT covers the success branch:
// resolves Person + active Membership, mints a refresh family, issues
// a signed JWT, returns the LoginResult tuple. State assertions cover:
//   - tokens populated (access + refresh plaintext)
//   - returned IDs match the seeded aggregates
//   - MustChangePassword=false propagates
//   - refresh-token family persisted in the families fake
//   - issued JWT verifies + claims carry tenant_slug / membership_id /
//     security_stamp / IsPlatform=false (slug != "platform")
//   - FailedLoginCount reset to 0 on success (Wave 9.2a-b lockout flow)
func TestLogin_HappyPath_IssuesTokensAndJWT(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}

	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{
		Email:       p.Email(),
		Password:    plain,
		DeviceLabel: "iPhone 15 / Safari",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.AccessToken == "" {
		t.Error("AccessToken empty — issuer did not run")
	}
	if res.RefreshTokenPlain == "" {
		t.Error("RefreshTokenPlain empty — mint did not run")
	}
	if res.PersonID != p.ID() {
		t.Errorf("PersonID = %q, want %q", res.PersonID, p.ID())
	}
	if res.TenantID != tn.ID() {
		t.Errorf("TenantID = %q, want %q", res.TenantID, tn.ID())
	}
	if res.MembershipID != m.ID() {
		t.Errorf("MembershipID = %q, want %q", res.MembershipID, m.ID())
	}
	if res.MustChangePassword {
		t.Error("MustChangePassword = true; the seeded Person was self-rotated, want false")
	}

	// State assertion: refresh family persisted.
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatalf("ListActiveForPerson: %v", err)
	}
	if len(fams) != 1 {
		t.Fatalf("ListActiveForPerson: got %d families, want 1", len(fams))
	}

	// JWT claim-shape lock.
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if claims.TenantSlug != "acme" {
		t.Errorf("tenant_slug = %q, want %q", claims.TenantSlug, "acme")
	}
	if claims.IsPlatform {
		t.Error("IsPlatform=true for non-platform tenant — slug-anchored mint regressed")
	}
	if claims.MembershipID != m.ID().String() {
		t.Errorf("membership_id = %q, want %q", claims.MembershipID, m.ID().String())
	}
	if claims.SecurityStamp != loginOf(t, rig.logins, m.ID()).SecurityStamp().String() {
		t.Error("security_stamp claim does not match the login's stamp")
	}
	if claims.Subject != p.ID().String() {
		t.Errorf("sub = %q, want %q", claims.Subject, p.ID().String())
	}

	// The login's FailedLoginCount cleared by the success.
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 0 {
		t.Errorf("FailedLoginCount = %d, want 0 after successful login", n)
	}
}

// TestLogin_HappyPath_PropagatesMustChangePassword proves the
// LoginResult.MustChangePassword bit threads through from the Person
// aggregate per ADR 0053 + BRD line 241 (admin-provisioned credentials
// require forced rotation on first login).
func TestLogin_HappyPath_PropagatesMustChangePassword(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "admin-provisioned-pw"
	addr, _ := email.New("invited@acme.test")
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "Invited", "User", testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	seedTemporaryPassword(t, rig.logins, m, plain, testNow.Add(time.Hour))
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}

	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{
		Email:       p.Email(),
		Password:    plain,
		DeviceLabel: "iPad",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !res.MustChangePassword {
		t.Error("MustChangePassword = false; expected true for admin-provisioned credential")
	}
	// Plan D8: the flag is also in the token, where authn enforces it.
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if !claims.MustChangePassword {
		t.Error("must_change_password claim missing from the access token of a flagged Person")
	}
}

// adminResetMember is a member of tn whose password an admin reset at resetAt to plain, valid
// until expiresAt (ADR 0078), after `failures` wrong passwords: the reset (an admin-issued
// password) clears that login's lockout, and the login holds the temporary password.
func adminResetMember(t *testing.T, rig wiredLoginRig, tn *tenant.Tenant, plain string, failures int, resetAt, expiresAt time.Time) *person.Person {
	t.Helper()
	addr, _ := email.New("reset@acme.test")
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "Reset", "Member", resetAt)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	failLogin(t, rig.logins, m, failures)
	err = rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ResetPasswordByAdmin(hashOf(t, plain), person.NewSecurityStamp(ids.NewV7()), "admin", expiresAt, resetAt)
	})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	return p
}

// An admin's temporary password signs in only within its lifetime (ADR 0078, review
// ACR-C2): after it, the right password answers ErrTemporaryPasswordExpired and no
// session is opened.
func TestLogin_TemporaryPassword_RefusedAfterItsLifetime(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		expiresAt time.Time
		want      error
	}{
		{"within its lifetime", testNow.Add(time.Hour), nil},
		{"at its end", testNow, command.ErrTemporaryPasswordExpired},
		{"after it", testNow.Add(-time.Hour), command.ErrTemporaryPasswordExpired},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			const plain = "Temp-Passw0rd-9xQ"
			tn := newTenantWithSlug(t, "acme")
			p := adminResetMember(t, rig, tn, plain, 0, testNow.Add(-25*time.Hour), c.expiresAt)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "web"})
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if c.want != nil && res.AccessToken != "" {
				t.Fatal("an expired temporary password opened a session")
			}
			if c.want == nil && !res.MustChangePassword {
				t.Fatal("a temporary password signs in only to change it")
			}
		})
	}
}

// The admin's reset lifts a login lockout (review ACR-I3): the member locked out by
// wrong passwords signs in at once with the temporary password.
func TestLogin_LockedPersonSignsInWithTheTemporaryPasswordAfterAReset(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "Temp-Passw0rd-9xQ"
	tn := newTenantWithSlug(t, "acme")
	p := adminResetMember(t, rig, tn, plain, person.MaxFailedLogins, testNow, testNow.Add(24*time.Hour))
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "web"}); err != nil {
		t.Fatalf("locked person after reset: %v", err)
	}
}

// TestLogin_HappyPath_PlatformSlug_SetsIsPlatformClaim covers the
// slug-anchored IsPlatform claim per Phase 1.5 hardening — only
// tenants whose Slug() == "platform" get is_platform=true on the JWT.
// Defense-in-depth so a tenant impersonating "platform" via a
// different slug can never get is_platform=true minted.
func TestLogin_HappyPath_PlatformSlug_SetsIsPlatformClaim(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "platform-op-pw"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "platform")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}

	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{
		Email:       p.Email(),
		Password:    plain,
		DeviceLabel: "Op Terminal",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if !claims.IsPlatform {
		t.Error("IsPlatform=false for platform tenant — slug-anchored mint regressed")
	}
}

// TestLogin_HappyPath_PermissionsClaimSorted covers the
// permissionNames() flattening: catalogue permission constants get
// embedded into the JWT as sorted string slice. Two logins with the
// same effective set must produce byte-identical claim arrays for
// cache + diff friendliness.
func TestLogin_HappyPath_PermissionsClaimSorted(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "complex-pw"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)

	// Build a role granting two permissions in deliberate non-sorted
	// declaration order — issuer should emit them sorted.
	r, err := role.New(
		role.ID(ids.NewV7().String()), tn.ID(), "Tester",
		false, role.HierarchyLevelDefault, false, testNow,
	)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := r.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Users.View), testNow); err != nil {
		t.Fatalf("GrantPermission: %v", err)
	}
	if err := r.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Meta.TenantAdmin), testNow); err != nil {
		t.Fatalf("GrantPermission: %v", err)
	}
	if err := rig.roles.Add(t.Context(), r); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	if err := m.AssignRole(r.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}

	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{
		Email:       p.Email(),
		Password:    plain,
		DeviceLabel: "Browser",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatalf("issuer.Verify: %v", err)
	}
	if !slices.IsSorted(claims.Permissions) {
		t.Errorf("permissions claim not sorted: %v", claims.Permissions)
	}
}

// TestLogin_RankClaim_FromSameRoleLoadAsPermissions: the `rank` claim is the
// most senior live role level (ADR 0069), minted from the load that yields the
// permission claims; a member with no role gets RankNone (99), never absent.
func TestLogin_RankClaim_FromSameRoleLoadAsPermissions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		levels []int
		want   int
	}{
		{"no role", nil, 99},
		{"manager and executive", []int{50, 20}, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			const plain = "complex-pw"
			p := newTestPerson(t)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			for i, lvl := range tc.levels {
				r, err := role.New(role.ID(ids.NewV7().String()), tn.ID(), fmt.Sprintf("R%d", i), false, lvl, false, testNow)
				if err != nil {
					t.Fatalf("role.New: %v", err)
				}
				if err := rig.roles.Add(t.Context(), r); err != nil {
					t.Fatalf("roles.Add: %v", err)
				}
				if err := m.AssignRole(r.ID(), testNow); err != nil {
					t.Fatalf("AssignRole: %v", err)
				}
			}
			seedLoginCandidate(t, rig, p, m, plain)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "Browser"})
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			claims, err := rig.issuer.Verify(res.AccessToken)
			if err != nil {
				t.Fatalf("issuer.Verify: %v", err)
			}
			if claims.Rank == nil || *claims.Rank != tc.want {
				t.Fatalf("rank claim = %v, want %d", claims.Rank, tc.want)
			}
		})
	}
}

// ----- lockout branches ----------------------------------------------------

// TestLogin_AlreadyLocked_ReturnsLockedErrorBeforeVerify covers the
// pre-verify lockout gate per NIST 800-63B §5.2.2 + ADR 0053. Locked
// Persons surface ErrAccountLocked + a LockedUntil timestamp WITHOUT the real
// password ever being verified; one dummy verify keeps the branch as slow as a
// wrong password (ADR 0068 D12; see login_enumeration_test.go).
func TestLogin_AlreadyLocked_ReturnsLockedErrorBeforeVerify(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	p := newTestPerson(t)
	persons := seedPersonRepo(t, p)

	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		p.ID(), tenancy.ID(ids.NewV7().String()),
		memberid.ID(""), testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	router := routerFor(p, m)
	router.givePassword(t, m, plain)
	locked := failLogin(t, router.credentials(), m, person.MaxFailedLogins)
	h := loginHandlerForFailurePaths(t, router, persons)

	_, err = h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: plain, // correct password — but locked supersedes
	})
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("got %v, want ErrAccountLocked", err)
	}
	until := command.LockedUntilFromError(err)
	if until.IsZero() {
		t.Error("LockedUntilFromError: zero on ErrAccountLocked — Retry-After header would be blank")
	}
	if !until.Equal(locked.LockedUntil()) {
		t.Errorf("LockedUntil = %v, want %v", until, locked.LockedUntil())
	}
}

// TestLogin_ThresholdCrossing_LocksAndReturnsLockedError covers the
// post-increment re-check branch: wrong-password attempt that pushes
// failedLoginCount across MaxFailedLogins flips IsLocked synchronously
// and the handler surfaces ErrAccountLocked instead of
// ErrInvalidCredentials (Auth0/Okta UX canon — "wait + retry" beats
// "try a different password").
func TestLogin_ThresholdCrossing_LocksAndReturnsLockedError(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	p := newTestPerson(t)
	persons := seedPersonRepo(t, p)
	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		p.ID(), tenancy.ID(ids.NewV7().String()),
		memberid.ID(""), testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	router := routerFor(p, m)
	router.givePassword(t, m, plain)
	failLogin(t, router.credentials(), m, person.MaxFailedLogins-1)
	h := loginHandlerForFailurePaths(t, router, persons)

	_, err = h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: "WRONG",
	})
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("got %v, want ErrAccountLocked (threshold-crossing)", err)
	}
	if !loginOf(t, router.credentials(), m.ID()).IsLocked(testNow) {
		t.Error("the login is not locked after the threshold-crossing failed attempt")
	}
}

// TestLockedUntilFromError_NonLockedError_ReturnsZero covers the
// errors.As branch's negative case: a non-lockout error yields a zero
// time.Time so the HTTP layer can `if !zero { setRetryAfter }` cleanly.
func TestLockedUntilFromError_NonLockedError_ReturnsZero(t *testing.T) {
	t.Parallel()
	got := command.LockedUntilFromError(command.ErrInvalidCredentials)
	if !got.IsZero() {
		t.Errorf("LockedUntilFromError(non-locked) = %v, want zero", got)
	}
	if got := command.LockedUntilFromError(nil); !got.IsZero() {
		t.Errorf("LockedUntilFromError(nil) = %v, want zero", got)
	}
}

// ----- terminal-Person paths -----------------------------------------------

// TestLogin_InactivePerson_ReturnsInvalidCredentials — !IsActive branch, same
// collapse + no counter bump.
func TestLogin_InactivePerson_ReturnsInvalidCredentials(t *testing.T) {
	t.Parallel()
	p := newPersonInactive(t)
	persons := seedPersonRepo(t, p)
	router := &fakeAuthRouter{byEmail: map[email.Address]struct {
		p *person.Person
		m *membership.Membership
	}{p.Email(): {p: p, m: nil}}}
	h := loginHandlerForFailurePaths(t, router, persons)

	_, err := h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: "not-the-password",
	})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("got %v, want ErrInvalidCredentials", err)
	}
}

// ----- no-active-membership branches ---------------------------------------

// leftRouter is a router for p whose only membership left its company, its login still holding
// plain (ADR 0079 amendment: a left membership's login is no candidate; it signs in nowhere).
func leftRouter(t *testing.T, p *person.Person, plain string) *fakeAuthRouter {
	t.Helper()
	m := someMembership(t, p)
	if err := m.MarkLeft("left the company", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatalf("MarkLeft: %v", err)
	}
	router := routerFor(p, m)
	router.givePassword(t, m, plain)
	return router
}

// TestLogin_NoActiveMembership_WrongPassword_BumpsCounter — no current
// membership + wrong password: dummy verifies only, and the attempt counts on the address's
// phantom counter (there is no current login to count against, ADR 0079 amendment fix round 1).
func TestLogin_NoActiveMembership_WrongPassword_BumpsCounter(t *testing.T) {
	t.Parallel()
	const plain = "real-pw"
	p := newTestPerson(t)
	persons := seedPersonRepo(t, p)
	phantom := newFakePhantomLockout()
	h := loginHandlerWithPhantom(t, leftRouter(t, p, plain), persons, phantom)

	_, err := h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: "WRONG",
	})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("got %v, want ErrInvalidCredentials", err)
	}
	if phantom.registerCount() != 1 {
		t.Errorf("phantom registrations = %d, want 1", phantom.registerCount())
	}
}

// TestLogin_NoActiveMembership_CorrectPassword_StillRejects — only a left
// membership, whose login holds the typed password: still ErrInvalidCredentials, and
// the attempt counts exactly like a wrong one (review RG1-C1: a reset would tell a
// guesser the password was right).
func TestLogin_NoActiveMembership_CorrectPassword_StillRejects(t *testing.T) {
	t.Parallel()
	const plain = "real-pw"
	p := newTestPerson(t)
	persons := seedPersonRepo(t, p)
	phantom := newFakePhantomLockout()
	h := loginHandlerWithPhantom(t, leftRouter(t, p, plain), persons, phantom)

	_, err := h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: plain, // correct
	})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("got %v, want ErrInvalidCredentials", err)
	}
	if phantom.registerCount() != 1 {
		t.Errorf("phantom registrations = %d, want 1 (correct-pw + no current login counts like a wrong one)", phantom.registerCount())
	}
}

// Review M7 and the ADR 0079 amendment: a member whose password matches only the login of a
// switched-off membership is told so (403 membership_switched_off, like account_suspended: only
// the owner of the password learns it) instead of "wrong password, N attempts left", and the
// attempt does not count toward the lockout. A wrong password stays the ordinary refusal, counted.
func TestLogin_SwitchedOffEverywhere_RightPasswordIsToldAndNotCounted(t *testing.T) {
	t.Parallel()
	const plain = "real-pw"
	p := newTestPerson(t)
	persons := seedPersonRepo(t, p)
	m := someMembership(t, p)
	if err := m.SwitchOff("on leave", testNow); err != nil {
		t.Fatalf("SwitchOff: %v", err)
	}
	router := routerFor(p, m)
	router.givePassword(t, m, plain)
	h := loginHandlerForFailurePaths(t, router, persons)

	if _, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-pw"}); !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v, want ErrInvalidCredentials", err)
	}
	if n := loginOf(t, router.credentials(), m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("FailedLoginCount after a wrong password = %d, want 1", n)
	}
	if _, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain}); !errors.Is(err, command.ErrMembershipSwitchedOff) {
		t.Fatalf("right password: %v, want ErrMembershipSwitchedOff", err)
	}
	if n := loginOf(t, router.credentials(), m.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("FailedLoginCount after the right password = %d, want 0 (not counted)", n)
	}
}

// ----- error-wrapping branches ---------------------------------------------

// TestLogin_AuthRouterError_WrappedAndPropagated — a non-NotFound ResolveByEmail
// error wraps as "resolve auth routing" (distinct from credentials-rejected).
func TestLogin_AuthRouterError_WrappedAndPropagated(t *testing.T) {
	t.Parallel()
	persons := persontestRepo(t)
	sentinel := errors.New("pgx: connection reset")
	router := &fakeAuthRouter{resolveErr: sentinel}
	h := loginHandlerForFailurePaths(t, router, persons)

	addr, _ := email.New("op@infra.test")
	_, err := h.Handle(t.Context(), command.LoginCommand{
		Email:    addr,
		Password: "any",
	})
	if err == nil {
		t.Fatal("expected wrapped infra error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("got %v, want chain containing %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "resolve auth routing") {
		t.Errorf("err msg %q missing 'resolve auth routing' prefix", err.Error())
	}
}

// TestLogin_TenantLookupError_Wrapped — a tenants.GetByID failure wraps as
// "login: resolve tenant".
func TestLogin_TenantLookupError_Wrapped(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "ok-pw"
	p := newTestPerson(t)
	// Membership references an unseeded tenant — the fake returns ErrNotFound.
	missingTenantID := tenancy.ID(ids.NewV7().String())
	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		p.ID(), missingTenantID, memberid.ID(""), testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	seedLoginCandidate(t, rig, p, m, plain)

	_, err = rig.handler.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: plain,
	})
	if err == nil {
		t.Fatal("expected wrapped tenant lookup error, got nil")
	}
	if !errors.Is(err, tenant.ErrNotFound) {
		t.Errorf("got %v, want chain containing tenant.ErrNotFound", err)
	}
	if !strings.Contains(err.Error(), "resolve tenant") {
		t.Errorf("err msg %q missing 'resolve tenant' prefix", err.Error())
	}
}

// TestLogin_CorruptedPasswordHash_WrappedVerifyError — a corrupted PHC string
// yields argon2.ErrFormat, which folds into the failed-attempt branch
// (ErrInvalidCredentials + counter bump).
func TestLogin_CorruptedPasswordHash_WrappedVerifyError(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("corrupt@flow.test")
	// Broken PHC string → argon2.Verify returns ErrFormat.
	broken, _ := person.NewPasswordHash("$argon2id$broken$$$but-long-enough-to-pass-length-floor-checks")
	snap := person.Snapshot{
		ID:        person.ID(ids.NewV7().String()),
		Email:     addr,
		FirstName: "Cor",
		LastName:  "Rupt",
		IsActive:  true,
		CreatedAt: testNow,
	}
	p := person.UnmarshalFromDB(snap)
	persons := seedPersonRepo(t, p)
	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		p.ID(), tenancy.ID(ids.NewV7().String()),
		memberid.ID(""), testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	router := routerFor(p, m)
	router.credentials().Seed(login.UnmarshalFromDB(login.Snapshot{Owner: login.OwnerOf(m), PasswordHash: broken, SecurityStamp: person.NewSecurityStamp(ids.NewV7())}))
	h := loginHandlerForFailurePaths(t, router, persons)

	_, err = h.Handle(t.Context(), command.LoginCommand{
		Email:    p.Email(),
		Password: "any",
	})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("got %v, want ErrInvalidCredentials (ErrFormat folds into failed-attempt branch)", err)
	}
	if loginOf(t, router.credentials(), m.ID()).FailedLoginCount() != 1 {
		t.Errorf("FailedLoginCount: ErrFormat branch did not bump counter")
	}
}

// The access token names the session (refresh-token family) it was minted for, so
// "sign out my other devices" can keep this one.
func TestLogin_AccessTokenNamesItsFamily(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "d"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil || len(fams) != 1 {
		t.Fatalf("families = %d, %v; want 1", len(fams), err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if claims.FamilyID == "" || claims.FamilyID != fams[0].ID().String() {
		t.Errorf("family_id = %q, want the persisted family %q", claims.FamilyID, fams[0].ID())
	}
}

// TestLogin_PersonWithoutCredentialIsInvalidCredentials: an imported member's login has no password
// until activation issues one (Plan 2). Their attempt answers exactly like an unknown address: the
// attempt is registered on the phantom counter (no login to count against), the verify floor runs
// against the dummy hash (never a compare against a missing hash, which would cost nothing and tell
// the branch apart), and the answer is invalid credentials.
func TestLogin_PersonWithoutCredentialIsInvalidCredentials(t *testing.T) {
	t.Parallel()
	addr, err := email.New("imported-" + ids.NewV7().String() + "@flow.test")
	if err != nil {
		t.Fatal(err)
	}
	p, err := person.NewAwaitingActivation(person.ID(ids.NewV7().String()), addr, "Asha", "Verma", testNow)
	if err != nil {
		t.Fatalf("NewAwaitingActivation: %v", err)
	}
	phantom := newFakePhantomLockout()
	var targets []string
	persons := seedPersonRepo(t, p)
	h := loginHandlerWithPhantom(t, routerFor(p, someMembership(t, p)), persons, phantom).WithPasswordVerifier(func(pw, enc string) error {
		targets = append(targets, enc)
		return argon2.Verify(pw, enc)
	})

	_, err = h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "any-password-at-all"})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("err = %v, want ErrInvalidCredentials", err)
	}
	if len(targets) != command.SignInVerifyFloor {
		t.Fatalf("%d password verifies, want exactly %d (timing parity)", len(targets), command.SignInVerifyFloor)
	}
	for _, target := range targets {
		if target == "" {
			t.Fatal("a verify ran against the missing hash, want the dummy hash")
		}
	}
	// The attempt counts once against the address, the phantom counter (fix round 1, C1).
	if phantom.registerCount() != 1 {
		t.Fatalf("phantom registrations %d, want 1", phantom.registerCount())
	}
}

// login_atomic_test.go — ADR 0068 D12 after the atomic-counter round: what the
// handler asks of its collaborators (verify arguments, one clock read after the
// verify, a refusal answered the same on every branch) and the Person-side
// behaviours the atomic statement must keep. The concurrency itself is proven
// against Postgres in adapters/lockout_atomic_integration_test.go.

// verifyCall is one argument pair the handler gave its password verifier.
type verifyCall struct{ password, encoded string }

type verifySpy struct {
	mu    sync.Mutex
	calls []verifyCall
	// err, when set, is what every verify answers instead of running.
	err error
	// onVerify runs after each recorded call (a test's stand-in for argon2 time).
	onVerify func()
}

func (s *verifySpy) verify(password, encoded string) error {
	s.mu.Lock()
	s.calls = append(s.calls, verifyCall{password, encoded})
	f, err := s.onVerify, s.err
	s.mu.Unlock()
	if f != nil {
		f()
	}
	if err != nil {
		return err
	}
	return argon2.Verify(password, encoded)
}

func (s *verifySpy) snapshot() []verifyCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]verifyCall(nil), s.calls...)
}

// handlerWith builds a failure-path handler over caller-supplied clock, dummy
// hash and phantom counter (loginHandlerWithPhantom fixes the first two).
func handlerWith(t *testing.T, router command.AuthRouter, persons person.Repository, phantom command.PhantomFailureCounter, dummy string, now func() time.Time) command.LoginHandler {
	t.Helper()
	logins := logintest.NewFakeRepository()
	if f, ok := router.(*fakeAuthRouter); ok {
		logins = f.credentials()
	}
	return command.NewLoginHandler(router, logins, nil, nil, persons, nil, nil, now, 0, 0, dummy,
		func() refreshtoken.FamilyID { return refreshtoken.FamilyID("never-minted-on-failure") }, testNewTokenID, phantom, fakeUoW{})
}

// Every branch that has no real hash to check runs its one verify against the
// handler's dummy hash WITH THE PASSWORD THE CALLER SENT, [command.SignInVerifyFloor] times
// (ADR 0079, owner ruling 2026-12-14): a verify of some other
// string would be cheaper or costlier and tell the branches apart. Counting the
// calls (the sibling test) cannot catch that; the arguments can.
func TestLogin_DummyVerifyUsesTheDummyHashAndTheSuppliedPassword(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	dummy, err := argon2.Hash("the-dummy-secret")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		name     string
		build    func(t *testing.T) (command.AuthRouter, person.Repository, email.Address)
		password string
	}{
		{"locked real account, correct password", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := lockedRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email()
		}, plain},
		{"locked real account, wrong password", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := lockedRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email()
		}, "WRONG-1"},
		{"unknown email", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			a, _ := email.New("nobody-here@flow.test")
			return &fakeAuthRouter{}, persontestRepo(t), a
		}, "WRONG-2"},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			router, repo, addr := b.build(t)
			spy := &verifySpy{}
			h := handlerWith(t, router, repo, newFakePhantomLockout(), dummy, func() time.Time { return testNow }).
				WithPasswordVerifier(spy.verify)
			if _, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: b.password}); err == nil {
				t.Fatal("login unexpectedly succeeded")
			}
			got := spy.snapshot()
			if len(got) != command.SignInVerifyFloor {
				t.Fatalf("%d verifies, want %d (the floor)", len(got), command.SignInVerifyFloor)
			}
			for _, v := range got {
				if v.password != b.password || v.encoded != dummy {
					t.Fatalf("verify(%q, <dummy=%v>), want (%q, dummy hash)", v.password, v.encoded == dummy, b.password)
				}
			}
		})
	}
}

// A real account's wrong password verifies the supplied password against ITS hash.
// So does a deactivated or globally suspended person's (web contract A-2: only the
// real hash can say the password is right, and then the answer is ErrAccountSuspended).
func TestLogin_WrongPasswordVerifiesTheSuppliedPasswordAgainstTheRealHash(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	for name, mk := range map[string]func(*testing.T) *person.Person{
		"real account":       newTestPerson,
		"deactivated":        newPersonInactive,
		"globally suspended": newPersonSuspended,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mk(t)
			spy := &verifySpy{}
			router, hash := memberRouter(t, p, plain)
			h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p)).WithPasswordVerifier(spy.verify)
			if _, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-5"}); !errors.Is(err, command.ErrInvalidCredentials) {
				t.Fatalf("err = %v", err)
			}
			// One login: exactly one verify, against its real hash, and no padding (the floor is
			// one, ADR 0079 owner ruling 2026-12-14).
			got := spy.snapshot()
			if len(got) != 1 || got[0].password != "WRONG-5" || got[0].encoded != hash {
				t.Fatalf("verify calls = %+v, want exactly one, the supplied password against the real hash", got)
			}
		})
	}
}

// A correct password with nine failures behind it still signs in and clears the
// counter: the lock is reached on the TENTH failure, and a success resets.
func TestLogin_CorrectPasswordAtNineFailuresSucceedsAndResetsTheCounter(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	rig := newLoginRig(t)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	for range person.MaxFailedLogins - 1 {
		if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-6"}); !errors.Is(err, command.ErrInvalidCredentials) {
			t.Fatalf("failure: %v", err)
		}
	}
	if got := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); got != person.MaxFailedLogins-1 {
		t.Fatalf("failed count before the correct login = %d, want %d", got, person.MaxFailedLogins-1)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "test"}); err != nil {
		t.Fatalf("the correct password at %d failures was refused: %v", person.MaxFailedLogins-1, err)
	}
	if l := loginOf(t, rig.logins, m.ID()); l.FailedLoginCount() != 0 || l.IsLocked(testNow) {
		t.Fatalf("after success: count=%d locked=%v, want 0 / unlocked", l.FailedLoginCount(), l.IsLocked(testNow))
	}
}

// The clock is read ONCE, after the verify, on the real and the phantom branch:
// the tenth failure's lock then starts at the same offset from the verify on both,
// so Retry-After and the lock length match to the second. A path that read the
// clock before the verify would differ by exactly the verify's duration.
func TestLogin_RealAndPhantomLocksStartAtTheSameInstantRelativeToTheVerify(t *testing.T) {
	t.Parallel()
	dummy, err := argon2.Hash("dummy-for-clock-test")
	if err != nil {
		t.Fatal(err)
	}
	const verifyTime = 7 * time.Second
	run := func(real bool) time.Duration {
		var mu sync.Mutex
		clock := testNow
		now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
		spy := &verifySpy{onVerify: func() { mu.Lock(); clock = clock.Add(verifyTime); mu.Unlock() }}
		var router command.AuthRouter = &fakeAuthRouter{}
		repo := persontestRepo(t)
		addr, _ := email.New("clock-test@flow.test")
		if real {
			p := newTestPerson(t)
			r, _ := memberRouter(t, p, "the-real-password")
			router, repo, addr = r, seedPersonRepo(t, p), p.Email()
		}
		h := handlerWith(t, router, repo, newFakePhantomLockout(), dummy, now).WithPasswordVerifier(spy.verify)
		var until time.Time
		var lastVerifyEnd time.Time
		for range person.MaxFailedLogins {
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-7"})
			mu.Lock()
			lastVerifyEnd = clock
			mu.Unlock()
			if errors.Is(err, command.ErrAccountLocked) {
				until = command.LockedUntilFromError(err)
			}
		}
		if until.IsZero() {
			t.Fatalf("real=%v: never locked", real)
		}
		return until.Add(-person.LockoutDuration).Sub(lastVerifyEnd)
	}
	realOffset, phantomOffset := run(true), run(false)
	if realOffset != phantomOffset {
		t.Fatalf("the lock starts %v after the last verify on a real account and %v on an unknown address", realOffset, phantomOffset)
	}
}

// When the password work cannot start (the gate is saturated) EVERY branch answers
// the same refusal, and none of them counts an attempt: a refusal that only the
// unknown-email (or only the real-account) branch gave would be an oracle. The slot
// is taken BEFORE the attempt is registered (fix round 12, item 2), so the refusal
// is injected at the acquisition; the assertions are unchanged.
func TestLogin_AGateRefusalIsTheSameOnEveryBranchAndCountsNothing(t *testing.T) {
	t.Parallel()
	for _, b := range []struct {
		name  string
		build func(t *testing.T) (command.AuthRouter, person.Repository, email.Address)
	}{
		{"real account, wrong password", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := memberRouter(t, p, "the-real-password")
			return router, seedPersonRepo(t, p), p.Email()
		}},
		{"real account, no membership", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			return routerFor(p, nil), seedPersonRepo(t, p), p.Email()
		}},
		{"locked real account", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newTestPerson(t)
			router, _ := lockedRouter(t, p, "the-real-password")
			return router, seedPersonRepo(t, p), p.Email()
		}},
		{"unknown email", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			a, _ := email.New("nobody-here@flow.test")
			return &fakeAuthRouter{}, persontestRepo(t), a
		}},
		{"deactivated", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address) {
			p := newPersonInactive(t)
			return routerFor(p, nil), seedPersonRepo(t, p), p.Email()
		}},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			router, repo, addr := b.build(t)
			before := loginCounts(router)
			phantom := newFakePhantomLockout()
			spy := &verifySpy{}
			h := loginHandlerWithPhantom(t, router, repo, phantom).WithPasswordVerifier(spy.verify).
				WithGateAcquire(func(context.Context) (func(), error) { return nil, argon2.ErrBusy })
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-8"})
			if !errors.Is(err, argon2.ErrBusy) {
				t.Fatalf("err = %v, want argon2.ErrBusy on every branch", err)
			}
			if phantom.registerCount() != 0 {
				t.Fatalf("a refused attempt registered %d phantom failures", phantom.registerCount())
			}
			if after := loginCounts(router); !maps.Equal(after, before) {
				t.Fatalf("a refused attempt moved a login's counter: %v -> %v", before, after)
			}
		})
	}
}

// A request that is gone before its slot is taken is a refusal too, not a wrong
// password: nothing was registered. (A request that goes away MID-verify had
// started its work and is counted: the attempt was registered before the verify.)
func TestLogin_ACancelledRequestIsNotCountedAsAFailedAttempt(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	repo := seedPersonRepo(t, p)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	router, _ := memberRouter(t, p, "the-real-password")
	h := loginHandlerForFailurePaths(t, router, repo).
		WithGateAcquire(func(ctx context.Context) (func(), error) { return nil, ctx.Err() })
	_, err := h.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: "WRONG-9"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := onlyLoginCount(t, router); n != 0 {
		t.Fatalf("a cancelled request counted as a failure: %d", n)
	}
}

func TestLogin_ARequestCancelledMidVerifyIsCountedOnce(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	repo := seedPersonRepo(t, p)
	ctx, cancel := context.WithCancel(t.Context())
	spy := &verifySpy{onVerify: cancel, err: context.Canceled}
	router, _ := memberRouter(t, p, "the-real-password")
	h := loginHandlerForFailurePaths(t, router, repo).WithPasswordVerifier(spy.verify)
	_, err := h.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: "WRONG-9"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := onlyLoginCount(t, router); n != 1 {
		t.Fatalf("a request cancelled mid-verify was registered %d times, want exactly once", n)
	}
}

// onlyLoginCount is the failed-attempt count of the router's one login.
func onlyLoginCount(t *testing.T, router *fakeAuthRouter) int {
	t.Helper()
	counts := loginCounts(router)
	if len(counts) != 1 {
		t.Fatalf("%d logins, want one", len(counts))
	}
	for _, n := range counts {
		return n
	}
	return 0
}

// A login that verified the OLD password must not become a session once the
// password was changed in the gap between its verify and its family insert
// (fix round 12, item 1). The verifier hook is the deterministic barrier: the
// change commits right after the old password verified, exactly in the window
// the review described.
func TestLogin_PasswordChangedBetweenVerifyAndInsert_IsRefused(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	oldHash := loginOf(t, rig.logins, m.ID()).PasswordHash().String()

	newHashStr, err := argon2.Hash("the-new-password-after-change")
	if err != nil {
		t.Fatal(err)
	}
	newHash, err := person.NewPasswordHash(newHashStr)
	if err != nil {
		t.Fatal(err)
	}

	var changed atomic.Bool
	h := rig.handler.WithPasswordVerifier(func(password, encoded string) error {
		verr := argon2.Verify(password, encoded)
		if verr == nil && encoded == oldHash && changed.CompareAndSwap(false, true) {
			// The victim changes the password right now: after the old one
			// verified, before the login persisted its session.
			if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(loaded *login.Login) (bool, error) {
				return true, loaded.ChangePassword(newHash, person.NewSecurityStamp(ids.NewV7()), testNow)
			}); err != nil {
				t.Errorf("password change in the gap: %v", err)
			}
		}
		return verr
	})

	_, err = h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "attacker"})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("login that verified the old password after the change = %v, want ErrInvalidCredentials", err)
	}
	// Review RG1-M1: the refusal is a wrong password's, countdown included (a 401
	// without attempts_left would say the password was right).
	if left, ok := command.AttemptsLeftFromError(err); !ok || left != person.MaxFailedLogins-1 {
		t.Fatalf("tries left = %d (carried %v), want %d", left, ok, person.MaxFailedLogins-1)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(fams) != 0 {
		t.Fatalf("%d active families exist for a login that was refused, want 0", len(fams))
	}
}

// A person in two companies, with and without the browser trusted on each (ADR 0079 amendment, the known
// browser; review F7 C1). A token is known on a login only where a sign-in proved that login's password, so
// the same token routes one login of an attempt to the browser's rows and another to the login's.

const secondPassword = "second company's own password"

// twoCompaniesKnown is a person in two companies whose logins hold passwords older than the lockout window,
// with the known browsers' counters wired: A's is choicePassword, B's is bPassword (the same when equal).
func twoCompaniesKnown(t *testing.T, bPassword string) (twoCompanies, *logintest.FakeDeviceCounts) {
	t.Helper()
	w := newTwoCompanies(t)
	devices := logintest.NewFakeDeviceCounts()
	w.rig.handler = w.rig.handler.WithDeviceCounts(devices)
	w.setPasswordAt(t, w.mA, choicePassword, settled)
	w.setPasswordAt(t, w.mB, bPassword, settled)
	return w, devices
}

// browserTrustedOn signs the person in as a new browser and answers its token: with different passwords the
// sign-in is A's session (trusted on A only); with the same one it is the choice, taken at A (trusted on both).
func (w twoCompanies) browserTrustedOn(t *testing.T, both bool) command.DeviceToken {
	t.Helper()
	if !both {
		res, err := w.login(t, choicePassword)
		if err != nil || res.DeviceToken == "" {
			t.Fatalf("A's sign-in: %v, token %q", err, res.DeviceToken)
		}
		return res.DeviceToken
	}
	choice := w.choice(t)
	res, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mA.ID(), DeviceLabel: "laptop"})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("the choice: %v, token %q", err, res.DeviceToken)
	}
	return res.DeviceToken
}

// Where an attempt's counts land follows the trust, login by login: a token never trusted anywhere counts
// on both logins, one trusted on A only on A's browser rows and B's login, one trusted on both on the browser's
// rows only, and the answers (the lock's schedule) are the unknown address's in every case.
func TestKnownBrowser_TwoCompaniesCountWhereTheBrowserIsTrusted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		same  bool // the logins share a password
		token func(t *testing.T, w twoCompanies) command.DeviceToken
		// where the wrong passwords count: on each login's own row, on each of the browser's
		loginA, loginB, deviceA, deviceB bool
		wantTrustA, wantTrustB           bool
	}{
		{"no trust anywhere: a valid token that signed in nowhere", false,
			func(t *testing.T, w twoCompanies) command.DeviceToken {
				return command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
			}, true, true, false, false, false, false},
		{"trusted on A only", false,
			func(t *testing.T, w twoCompanies) command.DeviceToken { return w.browserTrustedOn(t, false) },
			false, true, true, false, true, false},
		{"trusted on both", true,
			func(t *testing.T, w twoCompanies) command.DeviceToken { return w.browserTrustedOn(t, true) },
			false, false, true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bPassword := secondPassword
			if tc.same {
				bPassword = choicePassword
			}
			w, devices := twoCompaniesKnown(t, bPassword)
			token := tc.token(t, w)
			digest := deviceDigestOf(t, w.rig, w.person.Email(), token)
			if got := !devices.TrustedAt(w.mA.ID(), digest).IsZero(); got != tc.wantTrustA {
				t.Fatalf("trusted on A = %v, want %v", got, tc.wantTrustA)
			}
			if got := !devices.TrustedAt(w.mB.ID(), digest).IsZero(); got != tc.wantTrustB {
				t.Fatalf("trusted on B = %v, want %v", got, tc.wantTrustB)
			}
			var got []outcome
			for range person.MaxFailedLogins + 1 {
				_, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "WRONG-password", DeviceToken: token})
				got = append(got, classify(t, err))
			}
			if want := lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("answers %v, want the unknown address's schedule %v", got, want)
			}
			// Every attempt counted where the browser is trusted or not, never in both places.
			holds := func(counted, want bool, what string) {
				t.Helper()
				if counted != want {
					t.Errorf("%s: counted=%v, want %v", what, counted, want)
				}
			}
			holds(loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount() >= person.MaxFailedLogins, tc.loginA, "A's login")
			holds(loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount() >= person.MaxFailedLogins, tc.loginB, "B's login")
			holds(devices.State(w.mA.ID(), digest).FailedCount >= person.MaxFailedLogins, tc.deviceA, "the browser on A")
			holds(devices.State(w.mB.ID(), digest).FailedCount >= person.MaxFailedLogins, tc.deviceB, "the browser on B")
			holds(loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount()+loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount()+devices.State(w.mA.ID(), digest).FailedCount+devices.State(w.mB.ID(), digest).FailedCount > 0, true, "any row")
		})
	}
}

// Whatever token an attempt carries, its work is the same: one verify per login (two here), and the counter
// statements of a token that is no known browser (none, another email's, tampered, malformed, expired, or a
// valid one trusted nowhere) are exactly an unknown browser's, with no read of any trust. A valid token pays
// one read of its trust and at most one statement per side. With and without trust on each login.
func TestLogin_TwoCompaniesEveryKindOfDeviceTokenCostsTheSameVerifies(t *testing.T) {
	t.Parallel()
	for _, right := range []bool{false, true} {
		for _, shape := range []string{"trusted on A only", "trusted on both", "trusted nowhere"} {
			t.Run(shape, func(t *testing.T) {
				t.Parallel()
				bPassword := secondPassword
				if shape == "trusted on both" {
					bPassword = choicePassword
				}
				w, devices := twoCompaniesKnown(t, bPassword)
				var valid command.DeviceToken
				switch shape {
				case "trusted nowhere":
					valid = command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
				default:
					valid = w.browserTrustedOn(t, shape == "trusted on both")
				}
				parts := strings.Split(valid.Reveal(), ".")
				tampered := command.DeviceToken(strings.Join([]string{parts[0], parts[1], parts[2], "AAAA" + parts[3][4:]}, "."))
				expired := command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
				*w.rig.clock = w.rig.clock.Add(jwt.DeviceTokenTTL + time.Hour)
				bad := map[string]command.DeviceToken{
					"none": "", "another email's": command.DeviceToken(w.rig.issuer.IssueDeviceToken(otherAddress(t), mustDeviceID(t))),
					"tampered": tampered, "malformed": "v1.x.y.z", "expired": expired,
				}
				password := "WRONG-password"
				if right {
					password = choicePassword
				}
				type work struct{ verifies, statements, trustReads, deviceStatements int }
				run := func(token command.DeviceToken) work {
					spy := &verifySpy{}
					h := w.rig.handler.WithPasswordVerifier(spy.verify)
					statements, trusts, devs := w.rig.logins.CounterCalls(), devices.TrustCalls(), devices.Calls()
					_, err := h.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: password, DeviceLabel: "laptop", DeviceToken: token})
					if err != nil && !errors.Is(err, command.ErrInvalidCredentials) && !errors.Is(err, command.ErrAccountLocked) {
						var choice *command.CompanyChoiceRequiredError
						if !errors.As(err, &choice) {
							t.Fatalf("unexpected error %v", err)
						}
					}
					return work{len(spy.snapshot()), w.rig.logins.CounterCalls() - statements + devices.Calls() - devs, devices.TrustCalls() - trusts, devices.Calls() - devs}
				}
				none := run("")
				if none.verifies != 2 {
					t.Errorf("right=%v: no token costs %d verifies, want 2 (one per login)", right, none.verifies)
				}
				// A right password opens a session, which trusts the browser it signs in: only the verifies are
				// compared then. A wrong one is the attempt itself: a token that is no known browser costs exactly
				// what none costs and reads no trust.
				for name, token := range bad {
					got := run(token)
					if got.verifies != none.verifies {
						t.Errorf("right=%v %s runs %d verifies, want %d", right, name, got.verifies, none.verifies)
					}
					if !right && got != none {
						t.Errorf("%s costs %+v, want what no token costs, %+v", name, got, none)
					}
				}
				// A new valid token each time: the previous attempt may have locked this one.
				got := run(w.freshToken(t, shape))
				if got.verifies != none.verifies {
					t.Errorf("right=%v: a valid token runs %d verifies, want %d", right, got.verifies, none.verifies)
				}
				// The one branch that differs, the ruling's: a valid token reads its trust once and may count on a
				// second side (the logins' rows and the browser's), at most one more statement.
				if !right && (got.trustReads != 1 || got.statements > none.statements+1) {
					t.Errorf("a valid token costs %+v, want one trust read and at most one statement more than %+v", got, none)
				}
			})
		}
	}
}

// freshToken is a valid, unexpired token of the shape (the clock was moved on past the first one's life).
func (w twoCompanies) freshToken(t *testing.T, shape string) command.DeviceToken {
	t.Helper()
	switch shape {
	case "trusted nowhere":
		return command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
	default:
		return w.browserTrustedOn(t, shape == "trusted on both")
	}
}

// A trust last renewed more than the token's life ago counts for nothing, purge or no purge (F7 re-review N6):
// any login's sign-in renews the token, so the token outlives an idle login's trust. The wrong passwords of
// such a browser count on that login, as an unknown browser's do; a trust renewed inside the life counts on
// the browser's rows.
func TestKnownBrowser_ATrustNotRenewedWithinTheTokensLifeCountsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		renewedAgo time.Duration
		onDevice   bool
	}{
		{"renewed inside the life", login.DeviceTrustTTL - time.Hour, true},
		{"last renewed past the life", login.DeviceTrustTTL + time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, devices := twoCompaniesKnown(t, secondPassword)
			token := command.DeviceToken(w.rig.issuer.IssueDeviceToken(w.person.Email(), mustDeviceID(t)))
			digest := deviceDigestOf(t, w.rig, w.person.Email(), token)
			epoch := loginOf(t, w.rig.logins, w.mB.ID()).PasswordSetAt()
			if err := devices.Trust(t.Context(), digest, []login.TrustGrant{{Login: w.mB.ID(), PasswordSetAt: epoch}}, testNow.Add(-tc.renewedAgo)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "WRONG-password", DeviceToken: token}); err == nil {
				t.Fatal("a wrong password signed in")
			}
			onLogin := loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount()
			onBrowser := devices.State(w.mB.ID(), digest).FailedCount
			if tc.onDevice && (onBrowser != 1 || onLogin != 0) {
				t.Fatalf("browser rows %d, login %d: want the attempt on the browser's rows only", onBrowser, onLogin)
			}
			if !tc.onDevice && (onBrowser != 0 || onLogin != 1) {
				t.Fatalf("browser rows %d, login %d: want the attempt on the login only", onBrowser, onLogin)
			}
		})
	}
}

// A device token alone proves nothing about any login (review F7, C1): a browser is known on a login only
// where a sign-in proved that login's own, settled password, and only for as long as that password stands.

// (a) One company's admin sets the person's password there, signs in with it (a full sign-in answers a token
// for a new browser) and guesses at another company's password with each new token. No token is trusted on
// the other company: the guesses count on its login and it locks, as it does with no devices at all.
func TestKnownBrowser_AnAdminOfOneCompanyCannotMintGuessesAtAnother(t *testing.T) {
	t.Parallel()
	for _, wired := range []bool{false, true} {
		t.Run(fmt.Sprintf("devices=%v", wired), func(t *testing.T) {
			t.Parallel()
			w := newTwoCompanies(t)
			if wired {
				w.rig.handler = w.rig.handler.WithDeviceCounts(logintest.NewFakeDeviceCounts())
			}
			w.setPasswordAt(t, w.mB, "b-own-password", settled)
			w.setPassword(t, w.mA, "a-admin-set-pw")
			var tok command.DeviceToken
			for round := range 5 {
				res, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "a-admin-set-pw", DeviceLabel: "x"})
				if err != nil || res.MembershipID != w.mA.ID() {
					t.Fatalf("round %d: %v", round, err)
				}
				tok = res.DeviceToken
				for i := range person.MaxFailedLogins - 1 {
					_, _ = w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: fmt.Sprintf("guess-%d-%d", round, i), DeviceToken: tok})
				}
			}
			_, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "b-own-password", DeviceLabel: "x", DeviceToken: tok})
			if !errors.Is(err, command.ErrAccountLocked) {
				t.Fatalf("B's right password after the guesses: %v, want the lock", err)
			}
			if n := lockEventsOf(w.rig.logins.Events, w.mB.ID()); n != 1 {
				t.Fatalf("%d lock events for B, want 1: B's company must be told", n)
			}
		})
	}
}

// (b) Tokens minted before an admin reset keep no budget after it: the reset moves the login's password
// epoch, so the trust lapses with no clean-up.
func TestKnownBrowser_TokensMintedBeforeAResetGiveNothingAfterIt(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "old-password-1")
	settleLogin(t, rig, m)
	var toks []command.DeviceToken
	for range 3 {
		res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "old-password-1", DeviceLabel: "x"})
		if err != nil {
			t.Fatal(err)
		}
		toks = append(toks, res.DeviceToken)
	}
	if devices.TrustRows() != 3 {
		t.Fatalf("%d trust rows after three sign-ins, want 3 (the settled own password is trusted)", devices.TrustRows())
	}
	admin := newUUIDPerson(t)
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ResetPasswordByAdmin(hashOf(t, "new-temp-password-9"), person.NewSecurityStamp(ids.NewV7()), admin.ID(), testNow.Add(24*time.Hour), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	devices.ClearLogin(m.ID())
	for i, tok := range toks {
		for j := range person.MaxFailedLogins - 1 {
			_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: fmt.Sprintf("g-%d-%d", i, j), DeviceToken: tok})
		}
	}
	_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "new-temp-password-9", DeviceLabel: "x", DeviceToken: toks[2]})
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the new password after 27 guesses: %v, want the lock", err)
	}
}

// A temporary password (an admin's, must-change) is never a proof of trust: its sign-in answers a token and
// trusts nothing, so the browser's wrong passwords count on the login.
func TestKnownBrowser_ATemporaryPasswordSessionTrustsNothing(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "x")
	seedTemporaryPasswordSettled(t, rig, m, "temp-password-1")
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "temp-password-1", DeviceLabel: "x"})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("temporary sign-in: %v, token %q", err, res.DeviceToken)
	}
	if devices.TrustRows() != 0 {
		t.Fatalf("%d trust rows, want none for a temporary password", devices.TrustRows())
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("login count %d, want 1: an untrusted browser counts on the login", n)
	}
	if devices.Rows() != 0 {
		t.Fatalf("%d browser counter rows, want none", devices.Rows())
	}
}

// A password change ends the trust of every browser: the next wrong passwords of a token that was known
// count on the login again, until a sign-in with the new (settled) password trusts the browser once more.
func TestKnownBrowser_APasswordChangeEndsTheTrust(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "first-password-1")
	settleLogin(t, rig, m)
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "first-password-1", DeviceLabel: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("a trusted browser counted on the login (%d)", n)
	}
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hashOf(t, "second-password-2"), person.NewSecurityStamp(ids.NewV7()), testNow.Add(-time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("login count %d after the change, want 1: the old trust is over", n)
	}
}

// Two companies, trust on one: a browser that signed in as the person with company A's password is known on
// A only. Its wrong passwords count on A's row of the browser when A's password is the one tried alone, and
// on B's login always.
func TestKnownBrowser_TrustIsPerLogin(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	devices := logintest.NewFakeDeviceCounts()
	w.rig.handler = w.rig.handler.WithDeviceCounts(devices)
	w.setPasswordAt(t, w.mA, choicePassword, settled)
	w.setPasswordAt(t, w.mB, "b-own-password", settled)
	res, err := w.login(t, choicePassword)
	if err != nil || res.MembershipID != w.mA.ID() {
		t.Fatalf("A's password: %v in %s", err, res.MembershipID)
	}
	if devices.TrustedAt(w.mA.ID(), deviceDigestOf(t, w.rig, w.person.Email(), res.DeviceToken)).IsZero() {
		t.Fatal("the browser is not trusted on A")
	}
	if !devices.TrustedAt(w.mB.ID(), deviceDigestOf(t, w.rig, w.person.Email(), res.DeviceToken)).IsZero() {
		t.Fatal("the browser is trusted on B, whose password it did not prove")
	}
	for range person.MaxFailedLogins - 1 {
		_, _ = w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "guess", DeviceToken: res.DeviceToken})
	}
	if n := loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount(); n != person.MaxFailedLogins-1 {
		t.Fatalf("B's login count %d, want %d: B is not trusted", n, person.MaxFailedLogins-1)
	}
	if n := loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("A's login count %d, want 0: the browser is trusted on A", n)
	}
}

// (c) The one-step known-browser success clears only its own count: a stranger's nine guesses stay.
func TestKnownBrowser_APlainKnownBrowsersSuccessLeavesTheStrangersCount(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	rig.handler = rig.handler.WithDeviceCounts(logintest.NewFakeDeviceCounts())
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "owner-password-1")
	settleLogin(t, rig, m)
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "owner-password-1", DeviceLabel: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for range person.MaxFailedLogins - 1 {
		_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "stranger-guess"})
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "owner-password-1", DeviceLabel: "x", DeviceToken: res.DeviceToken}); err != nil {
		t.Fatal(err)
	}
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != person.MaxFailedLogins-1 {
		t.Fatalf("count %d, want %d", n, person.MaxFailedLogins-1)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "stranger-guess"}); !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the stranger's tenth guess: %v, want the lock", err)
	}
}

// settleLogin makes m's stored password older than the lockout window (the person's own, settled).
func settleLogin(t *testing.T, rig wiredLoginRig, m *membership.Membership) {
	t.Helper()
	l := loginOf(t, rig.logins, m.ID())
	rig.logins.Seed(login.UnmarshalFromDB(login.Snapshot{
		Owner: login.OwnerOf(m), PasswordHash: l.PasswordHash(), SecurityStamp: l.SecurityStamp(), PasswordSetAt: settled,
	}))
}

// seedTemporaryPasswordSettled stores m's login with plain as an admin's temporary password set long ago.
func seedTemporaryPasswordSettled(t *testing.T, rig wiredLoginRig, m *membership.Membership, plain string) {
	t.Helper()
	rig.logins.Seed(login.UnmarshalFromDB(login.Snapshot{
		Owner: login.OwnerOf(m), PasswordHash: hashOf(t, plain), SecurityStamp: person.NewSecurityStamp(ids.NewV7()),
		MustChangePassword: true, TemporaryPasswordExpiresAt: testNow.Add(24 * time.Hour), PasswordSetAt: settled,
	}))
}

// deviceDigestOf is the digest the counters key the browser of token by.
func deviceDigestOf(t *testing.T, rig wiredLoginRig, addr email.Address, token command.DeviceToken) login.DeviceDigest {
	t.Helper()
	id, ok := rig.issuer.VerifyDeviceToken(addr, token.Reveal())
	if !ok {
		t.Fatal("the token does not verify")
	}
	return rig.issuer.DeviceDigest(id)
}

// A password the person set inside the lockout window is not yet trusted (ruling 1, login.PasswordSettled):
// the sign-in answers a token and trusts nothing, so the browser's wrong passwords count on the login (F7 re-review N2;
// removing the gate in trustBrowser fails this test).
func TestKnownBrowser_APasswordSetInsideTheWindowTrustsNothingYet(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	devices := logintest.NewFakeDeviceCounts()
	rig.handler = rig.handler.WithDeviceCounts(devices)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, "first-password-1")
	settleLogin(t, rig, m)
	if err := rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hashOf(t, "second-password-2"), person.NewSecurityStamp(ids.NewV7()), testNow.Add(-person.LockoutWindow+time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "second-password-2", DeviceLabel: "x"})
	if err != nil || res.DeviceToken == "" {
		t.Fatalf("sign-in with the new password: %v, token %q", err, res.DeviceToken)
	}
	if devices.TrustRows() != 0 {
		t.Fatalf("%d trust rows, want none for a password set inside the window", devices.TrustRows())
	}
	_, _ = rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong", DeviceToken: res.DeviceToken})
	if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 1 {
		t.Fatalf("login count %d, want 1: the browser is not trusted yet", n)
	}
}

// login_lock_announce_test.go — ADR 0079 amendment fix round 4, R3-1: a lock an attempt set that
// stands is announced exactly once, whatever happens to the request after the registration
// committed it (a cancelled request, a saturated hashing pool, a refused session).

// lockEventsOf counts the AccountLockedEvent the fake recorded for the login of id.
func lockEventsOf(events []login.Event, id memberid.ID) int {
	n := 0
	for _, e := range events {
		if ev, ok := e.(login.AccountLockedEvent); ok && ev.Owner.MembershipID == id {
			n++
		}
	}
	return n
}

// oneLoginNineFailures is a rig whose person has one Active login, holding plain, with nine
// failed attempts in the window: the next attempt that counts locks it.
func oneLoginNineFailures(t *testing.T, plain string, st tenant.Status) (wiredLoginRig, *person.Person, *membership.Membership) {
	t.Helper()
	rig := newLoginRig(t)
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	if st != tenant.StatusUnknown {
		rig.router.statuses = map[tenancy.ID]tenant.Status{tn.ID(): st}
	}
	failLogin(t, rig.logins, m, person.MaxFailedLogins-1)
	return rig, p, m
}

// The tenth wrong guess locks the login; the verify that follows its registration fails because
// the caller hung up (the request context is cancelled) or the hashing pool is saturated. The lock
// committed with the registration, so it is announced, once.
func TestLogin_ALockStandsAnnouncedOnceWhenTheVerifyCannotRun(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	cases := map[string]func(cancel context.CancelFunc) error{
		"the request is cancelled": func(cancel context.CancelFunc) error { cancel(); return context.Canceled },
		"the hashing pool is busy": func(context.CancelFunc) error { return argon2.ErrBusy },
	}
	for name, verify := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, p, m := oneLoginNineFailures(t, plain, tenant.StatusUnknown)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := rig.handler.WithPasswordVerifier(func(string, string) error { return verify(cancel) })

			if _, err := h.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: "wrong-guess", DeviceLabel: "t"}); err == nil {
				t.Fatal("an attempt whose verify could not run signed in")
			}
			if !loginOf(t, rig.logins, m.ID()).IsLocked(testNow) {
				t.Fatal("the tenth attempt did not lock the login")
			}
			if n := lockEventsOf(rig.logins.Events, m.ID()); n != 1 {
				t.Fatalf("%d lock events, want exactly 1", n)
			}
			// A later attempt (locked out) announces nothing more.
			if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong-again", DeviceLabel: "t"}); !errors.Is(err, command.ErrAccountLocked) {
				t.Fatalf("an attempt after the lock: %v, want ErrAccountLocked", err)
			}
			if n := lockEventsOf(rig.logins.Events, m.ID()); n != 1 {
				t.Fatalf("%d lock events after a later attempt, want still 1", n)
			}
		})
	}
}

// The tenth attempt is the right password of a company whose members may not sign in: the
// session step refuses it, so the lock the attempt set stands. The caller hangs up as the session
// step begins; the lock is still announced, once.
func TestLogin_ALockStandsAnnouncedOnceWhenTheRequestIsCancelledAtTheSessionStep(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	rig, p, m := oneLoginNineFailures(t, plain, tenant.StatusSuspended)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rig.router.onLoad = cancel

	if _, err := rig.handler.Handle(ctx, command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "t"}); err == nil {
		t.Fatal("a sign-in to a suspended company opened a session")
	}
	if !loginOf(t, rig.logins, m.ID()).IsLocked(testNow) {
		t.Fatal("the refused attempt's lock does not stand")
	}
	if n := lockEventsOf(rig.logins.Events, m.ID()); n != 1 {
		t.Fatalf("%d lock events, want exactly 1", n)
	}
}

// A correct password whose verify finished AFTER concurrent failures locked the
// account must not sign in and must not clear the lock (fix round 12, item 2). The
// verifier hook is the barrier: the failures land exactly between this attempt's
// registration and its success reset.
func TestLogin_CorrectPasswordWhileConcurrentFailuresLockTheAccount_IsRefusedAndTheLockSurvives(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	realHash := loginOf(t, rig.logins, m.ID()).PasswordHash().String()

	var raced atomic.Bool
	h := rig.handler.WithPasswordVerifier(func(password, encoded string) error {
		verr := argon2.Verify(password, encoded)
		if verr == nil && encoded == realHash && raced.CompareAndSwap(false, true) {
			// The rest of a batch of wrong guesses lands while this correct one is
			// being verified, and crosses the threshold.
			for range person.MaxFailedLogins {
				if _, err := rig.logins.UpdateByIDsOnFailedLogins(t.Context(), []memberid.ID{m.ID()}, login.StandardLockoutPolicy(), testNow); err != nil {
					t.Errorf("concurrent failure: %v", err)
				}
			}
		}
		return verr
	})

	_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "test"})
	if !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("a correct password verified after concurrent failures locked the account = %v, want ErrAccountLocked", err)
	}
	if !loginOf(t, rig.logins, m.ID()).IsLocked(testNow) {
		t.Fatal("the success reset cleared a lock that concurrent failures had set")
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(fams) != 0 {
		t.Fatalf("%d sessions exist for a login that was answered locked", len(fams))
	}
}

// Nine wrong passwords and then the right one signs in (the threshold-crossing
// attempt's password is still checked); and ten wrong ones lock. Both are the
// behaviour before the registration moved ahead of the verify.
func TestLogin_NineWrongThenTheRightOneSignsIn_AndTheLockItSetItselfIsCleared(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	for range person.MaxFailedLogins - 1 {
		if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong"}); !errors.Is(err, command.ErrInvalidCredentials) {
			t.Fatalf("wrong password = %v", err)
		}
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "test"}); err != nil {
		t.Fatalf("the right password at the threshold-crossing attempt = %v, want success", err)
	}
	if l := loginOf(t, rig.logins, m.ID()); l.IsLocked(testNow) || l.FailedLoginCount() != 0 {
		t.Fatalf("count %d locked=%v after a successful login, want cleared", l.FailedLoginCount(), l.IsLocked(testNow))
	}
}

// A1: a password over the size bound is answered exactly like a wrong one on every
// branch: the verify floor, every one against the DUMMY hash and never the real one,
// and the same outcome.
func TestLogin_OverlongPassword_IsAWrongPasswordOnEveryBranch_NeverHashedAgainstTheRealHash(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	over := strings.Repeat("x", tenant.MaxPasswordBytes+1)
	type branch struct {
		name  string
		build func(t *testing.T) (command.AuthRouter, person.Repository, email.Address, string)
	}
	for _, b := range []branch{
		{"real account", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address, string) {
			p := newTestPerson(t)
			router, hash := memberRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email(), hash
		}},
		{"real account, no membership", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address, string) {
			p := newTestPerson(t)
			return routerFor(p, nil), seedPersonRepo(t, p), p.Email(), ""
		}},
		{"locked real account", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address, string) {
			p := newTestPerson(t)
			router, l := lockedRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email(), l.PasswordHash().String()
		}},
		{"unknown email", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address, string) {
			a, _ := email.New("nobody-here@flow.test")
			return &fakeAuthRouter{}, persontestRepo(t), a, ""
		}},
		{"deactivated", func(t *testing.T) (command.AuthRouter, person.Repository, email.Address, string) {
			p := newPersonInactive(t)
			router, hash := memberRouter(t, p, plain)
			return router, seedPersonRepo(t, p), p.Email(), hash
		}},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			router, repo, addr, realHash := b.build(t)
			phantom := newFakePhantomLockout()
			spy := &verifySpy{}
			dummy, err := argon2.Hash("dummy-for-the-overlong-test")
			if err != nil {
				t.Fatal(err)
			}
			h := handlerWith(t, router, repo, phantom, dummy, func() time.Time { return testNow }).WithPasswordVerifier(spy.verify)
			_, gotErr := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: over})

			calls := spy.snapshot()
			if len(calls) != command.SignInVerifyFloor {
				t.Fatalf("%d verifies, want the floor %d", len(calls), command.SignInVerifyFloor)
			}
			for _, c := range calls {
				if c.encoded != dummy {
					t.Fatalf("the over-long password was verified against a hash that is not the dummy (real hash: %v)", c.encoded == realHash)
				}
				if len(c.password) > tenant.MaxPasswordBytes {
					t.Fatalf("a %d-byte password reached the verifier", len(c.password))
				}
			}
			want := classify(t, func() error {
				// The same attempt with a short wrong password, on a fresh handler.
				router2, repo2, addr2, _ := b.build(t)
				h2 := handlerWith(t, router2, repo2, newFakePhantomLockout(), dummy, func() time.Time { return testNow })
				_, e := h2.Handle(t.Context(), command.LoginCommand{Email: addr2, Password: "short-wrong"})
				return e
			}())
			if got := classify(t, gotErr); got != want {
				t.Fatalf("over-long password answered %v, a wrong password answers %v", got, want)
			}
		})
	}
}

// Item 6: the two hydration reads (role assignments, overrides) belong to a login
// that verified; no failing branch pays for them, so no branch can be told apart by
// the queries it ran.
func TestLogin_MembershipIsHydratedOnlyAfterTheVerify(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	seedLoginCandidate(t, rig, p, activeMembership(t, p, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "wrong"}); !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("wrong password = %v", err)
	}
	if n := rig.router.loads.Load(); n != 0 {
		t.Fatalf("a wrong password hydrated the membership %d times", n)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "t"}); err != nil {
		t.Fatalf("correct password: %v", err)
	}
	if n := rig.router.loads.Load(); n != 1 {
		t.Fatalf("a successful login hydrated the membership %d times, want once", n)
	}
}

// One device at a time (owner decision 2026-11-29): "1 person can login from 1 device
// at a time only. If he tries to sign in from other device sign out from other one."
// A sign-in makes its family the person's one session and revokes every other family
// of the person with reason session_replaced; the last sign-in wins.
func TestLogin_ASignInEndsThePersonsOtherSession(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	seedLoginCandidate(t, rig, p, activeMembership(t, p, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	signIn := func(device string) string {
		t.Helper()
		res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: device})
		if err != nil {
			t.Fatalf("sign in on %s: %v", device, err)
		}
		claims, err := rig.issuer.Verify(res.AccessToken)
		if err != nil {
			t.Fatal(err)
		}
		return claims.FamilyID
	}

	laptop := signIn("laptop")
	if got := currentSession(t, rig, p.ID()); got != person.SessionID(laptop) {
		t.Fatalf("after the first sign-in the current session is %q, want the laptop's %q", got, laptop)
	}
	phone := signIn("phone")
	if got := currentSession(t, rig, p.ID()); got != person.SessionID(phone) {
		t.Fatalf("after the second sign-in the current session is %q, want the phone's %q", got, phone)
	}

	active, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].ID().String() != phone {
		t.Fatalf("%d active families, want only the phone's", len(active))
	}
	ended, err := rig.families.GetByID(t.Context(), refreshtoken.FamilyID(laptop))
	if err != nil {
		t.Fatal(err)
	}
	if !ended.IsRevoked() || ended.RevokeReason() != refreshtoken.RevokeReasonSessionReplaced {
		t.Fatalf("the laptop's family: revoked=%v reason=%q, want revoked as %q", ended.IsRevoked(), ended.RevokeReason(), refreshtoken.RevokeReasonSessionReplaced)
	}
}

func currentSession(t *testing.T, rig wiredLoginRig, id person.ID) person.SessionID {
	t.Helper()
	p, err := rig.persons.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return onlySession(t, p)
}

// onlySession is the person's one current session (a person signed in to one company), zero when
// they have none; more than one fails the test.
func onlySession(t *testing.T, p *person.Person) person.SessionID {
	t.Helper()
	all := p.Sessions()
	if len(all) > 1 {
		t.Fatalf("the person has %d current sessions (%v), want at most one", len(all), all)
	}
	for _, s := range all {
		return s
	}
	return ""
}

// newPersonSuspended is a Person under a global suspension (the operator's ban).
// Their logins are intact and the person stays "active": the flag is the only
// thing that says no.
func newPersonSuspended(t *testing.T) *person.Person {
	t.Helper()
	live := newTestPerson(t)
	return person.UnmarshalFromDB(person.Snapshot{
		ID: live.ID(), Email: live.Email(), FirstName: live.FirstName(), LastName: live.LastName(),
		IsActive: true, IsGloballySuspended: true, GlobalSuspensionReason: "fraud review",
		GloballySuspendedAt: testNow, CreatedAt: live.CreatedAt(),
	})
}

// Fix round 13, item 1 + web contract A-2: a globally suspended or deactivated
// person's CORRECT password must not sign them in, and it answers
// ErrAccountSuspended: the password was verified, so naming the state tells a
// stranger nothing (the same rule as ErrTenantSuspended). No family opens and the
// person's own counter never moves.
func TestLogin_TerminalPerson_CorrectPassword_AnswersAccountSuspendedWithoutASession(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	for name, mk := range map[string]func(*testing.T) *person.Person{
		"globally suspended": newPersonSuspended,
		"deactivated":        newPersonInactive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			p := mk(t)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			seedLoginCandidate(t, rig, p, m, plain)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}

			_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "banned"})
			if !errors.Is(err, command.ErrAccountSuspended) {
				t.Fatalf("%s person, correct password = %v, want ErrAccountSuspended", name, err)
			}
			fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(fams) != 0 {
				t.Fatalf("%d refresh families for a %s person, want 0", len(fams), name)
			}
			if n := loginOf(t, rig.logins, m.ID()).FailedLoginCount(); n != 0 {
				t.Fatalf("a %s person's login counter moved to %d", name, n)
			}
		})
	}
}

// A terminal person's WRONG password is still the ordinary refusal: nothing is said
// to someone who does not know the password.
func TestLogin_TerminalPerson_WrongPassword_IsTheOrdinaryRefusal(t *testing.T) {
	t.Parallel()
	for name, mk := range map[string]func(*testing.T) *person.Person{
		"globally suspended": newPersonSuspended,
		"deactivated":        newPersonInactive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mk(t)
			m := someMembership(t, p)
			router := routerFor(p, m)
			router.givePassword(t, m, "the-real-password")
			h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "WRONG-password"})
			if !errors.Is(err, command.ErrInvalidCredentials) || errors.Is(err, command.ErrAccountSuspended) {
				t.Fatalf("%s person, wrong password = %v, want ErrInvalidCredentials only", name, err)
			}
		})
	}
}

// Lifting the suspension restores sign-in (the flag is the only gate).
func TestLogin_SuspensionLifted_SignsInAgain(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)

	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
		return true, loaded.GloballySuspend("review", testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "d"}); !errors.Is(err, command.ErrAccountSuspended) {
		t.Fatalf("while suspended: %v, want ErrAccountSuspended", err)
	}
	if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
		return true, loaded.LiftGlobalSuspension(testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "d"}); err != nil {
		t.Fatalf("after the lift: %v, want a session", err)
	}
}

// openSession's re-read under the SHARE lock refuses a person who stopped being
// allowed to sign in between the verify and the family insert. One case per
// terminal state, so removing any single term of the predicate fails a test (fix
// round 13: the surviving mutants of the round-12 review). The password was verified,
// so the answer is the one a terminal person's right password gets at the front
// door, ErrAccountSuspended (review RG1-M1; web contract A-2).
func TestLogin_PersonBecomesTerminalBetweenVerifyAndInsert_IsRefused(t *testing.T) {
	t.Parallel()
	for name, becomeTerminal := range map[string]func(t *testing.T, loaded *person.Person) error{
		"globally suspended": func(_ *testing.T, loaded *person.Person) error {
			return loaded.GloballySuspend("fraud", testNow)
		},
		"deactivated": func(t *testing.T, loaded *person.Person) error {
			t.Helper()
			*loaded = *person.UnmarshalFromDB(person.Snapshot{
				ID: loaded.ID(), Email: loaded.Email(), FirstName: loaded.FirstName(), LastName: loaded.LastName(),
				IsActive: false, CreatedAt: loaded.CreatedAt(),
			})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			const plain = "correct horse battery staple"
			p := newTestPerson(t)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			seedLoginCandidate(t, rig, p, m, plain)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			realHash := loginOf(t, rig.logins, m.ID()).PasswordHash().String()

			var fired atomic.Bool
			h := rig.handler.WithPasswordVerifier(func(password, encoded string) error {
				verr := argon2.Verify(password, encoded)
				if verr == nil && encoded == realHash && fired.CompareAndSwap(false, true) {
					if err := rig.persons.UpdateByID(t.Context(), p.ID(), func(loaded *person.Person) (bool, error) {
						return true, becomeTerminal(t, loaded)
					}); err != nil {
						t.Errorf("state change in the gap: %v", err)
					}
				}
				return verr
			})
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "gap"})
			if !errors.Is(err, command.ErrAccountSuspended) {
				t.Fatalf("%s between verify and insert: %v, want ErrAccountSuspended", name, err)
			}
			fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(fams) != 0 {
				t.Fatalf("%d active families after a refused login, want 0", len(fams))
			}
		})
	}
}

// Fix round 13, item 8: the membership and the tenant are re-read INSIDE the
// session transaction (after the person's SHARE lock). A membership deactivated, or
// a tenant suspended, between the resolve and the family insert yields no session.
func TestLogin_MembershipOrTenantChangesBetweenVerifyAndInsert_IsRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(rig wiredLoginRig, m *membership.Membership) error{
		"membership deactivated": func(_ wiredLoginRig, m *membership.Membership) error {
			return m.MarkLeft("offboarded", membership.HandoverPlan{}, testNow)
		},
		"tenant suspended": func(rig wiredLoginRig, _ *membership.Membership) error {
			rig.router.tenantStatus = tenant.StatusSuspended
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			const plain = "correct horse battery staple"
			p := newTestPerson(t)
			tn := newTenantWithSlug(t, "acme")
			m := activeMembership(t, p, tn)
			seedLoginCandidate(t, rig, p, m, plain)
			if err := rig.tenants.Add(t.Context(), tn); err != nil {
				t.Fatalf("tenants.Add: %v", err)
			}
			realHash := loginOf(t, rig.logins, m.ID()).PasswordHash().String()
			var fired atomic.Bool
			h := rig.handler.WithPasswordVerifier(func(password, encoded string) error {
				verr := argon2.Verify(password, encoded)
				if verr == nil && encoded == realHash && fired.CompareAndSwap(false, true) {
					if err := change(rig, m); err != nil {
						t.Errorf("change in the gap: %v", err)
					}
				}
				return verr
			})
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: "gap"})
			// A suspension is named only after the password was verified, which it was.
			want := command.ErrInvalidCredentials
			if name == "tenant suspended" {
				want = command.ErrTenantSuspended
			}
			if !errors.Is(err, want) {
				t.Fatalf("%s between verify and insert: %v, want %v", name, err, want)
			}
			// Review RG1-M1: an ordinary refusal carries the attempt's countdown.
			if errors.Is(want, command.ErrInvalidCredentials) {
				if left, ok := command.AttemptsLeftFromError(err); !ok || left != person.MaxFailedLogins-1 {
					t.Fatalf("tries left = %d (carried %v), want %d", left, ok, person.MaxFailedLogins-1)
				}
			}
			fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(fams) != 0 {
				t.Fatalf("%d active families after a refused login, want 0", len(fams))
			}
		})
	}
}

// lostAddressPersons is a registration that loses the owner's address: between its look-up and its
// insert another one commits the same person.
type lostAddressPersons struct {
	person.Repository
	winner *person.Person
	lost   bool
}

func (r *lostAddressPersons) Add(ctx context.Context, p *person.Person) error {
	if r.lost {
		return r.Repository.Add(ctx, p)
	}
	r.lost = true
	if err := r.Repository.Add(ctx, r.winner); err != nil {
		return err
	}
	return person.ErrEmailTaken
}

// rolledBackTenants drops the first insert, as the rolled-back first attempt does in the database.
type rolledBackTenants struct {
	tenant.Repository
	adds int
}

func (r *rolledBackTenants) Add(ctx context.Context, t *tenant.Tenant) error {
	if r.adds++; r.adds == 1 {
		return nil
	}
	return r.Repository.Add(ctx, t)
}

func TestRegisterTenant_LosingTheOwnerAddress_StartsOverAndJoinsThatPerson(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	winner := b2PrebuiltPerson(t, cmd.AdminEmail, person.ID("0190b0a0-0000-7000-8000-000000000001"))
	tenants := &rolledBackTenants{Repository: deps.tenants}
	deps.tenants = tenants
	deps.persons = &lostAddressPersons{Repository: deps.persons, winner: winner}

	out, err := b2NewRegisterHandler(deps).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.PersonID != winner.ID() || tenants.adds != 2 {
		t.Fatalf("person %s after %d tenant inserts, want the winner %s after 2", out.PersonID, tenants.adds, winner.ID())
	}
	if l := loginOf(t, deps.logins, out.MembershipID); l.PersonID() != winner.ID() || !l.MustChangePassword() {
		t.Fatalf("the owner's login here: person %s must-change %v", l.PersonID(), l.MustChangePassword())
	}
}
