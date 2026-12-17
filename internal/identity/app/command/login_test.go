// login_test.go — handler-unit tests for the LoginHandler. The
// negative branches are pure handler orchestration over the AuthRouter
// contract + argon2 verify + best-effort lockout persistence; the
// happy path covers refresh-family mint + JWT issuance with claim-
// shape locks. No SQL contract is exercised — per TDL canon §6 + ADR
// 0062 the coverage belongs at the fake-backed unit layer, not the
// integration tier.
//
// Replaces TestFlow_LoginUnknownEmail_GenericFailure +
// TestFlow_LoginWrongPassword_GenericFailure in
// flow_integration_test.go — both asserted only `errors.Is(err,
// ErrInvalidCredentials)`, an observable mirror-able by the fake.
// Wall time: ~200ms per failure-only test vs. testcontainer +
// miniredis + JWT issuer boot for the integration equivalents.

package command_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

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
	names map[tenant.ID]string
	// slugs name a company's slug (the platform company's staff sign in with a second factor).
	slugs    map[tenant.ID]string
	statuses map[tenant.ID]tenant.Status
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
func loginCounts(router command.AuthRouter) map[membership.ID]int {
	out := map[membership.ID]int{}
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
	l := login.UnmarshalFromDB(login.Snapshot{Owner: login.OwnerOf(m), PasswordHash: hashOf(t, plain), SecurityStamp: person.NewSecurityStamp()})
	logins.Seed(l)
	return l
}

// seedTemporaryPassword stores m's login with plain as an admin-issued temporary password
// (forced change) living until expiresAt, no event.
func seedTemporaryPassword(t *testing.T, logins *logintest.FakeRepository, m *membership.Membership, plain string, expiresAt time.Time) *login.Login {
	t.Helper()
	l := login.UnmarshalFromDB(login.Snapshot{
		Owner: login.OwnerOf(m), PasswordHash: hashOf(t, plain), SecurityStamp: person.NewSecurityStamp(),
		MustChangePassword: true, TemporaryPasswordExpiresAt: expiresAt,
	})
	logins.Seed(l)
	return l
}

// loginOf is m's stored login.
func loginOf(t *testing.T, logins *logintest.FakeRepository, id membership.ID) *login.Login {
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
func (f *fakeAuthRouter) status(id tenant.ID) tenant.Status {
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
func (f *fakeAuthRouter) CheckSessionTarget(_ context.Context, id membership.ID) (command.SessionTarget, error) {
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
func (f *fakeAuthRouter) LoadMembership(_ context.Context, id membership.ID) (*membership.Membership, error) {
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
		func() refreshtoken.FamilyID { return refreshtoken.FamilyID("never-minted-on-failure") },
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
		now, 14*24*time.Hour, 14*24*time.Hour, dummy, mintFamilyID, newFakePhantomLockout(), uow,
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
		tenant.ID(ids.NewV7().String()),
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
		membership.ID(ids.NewV7().String()),
		p.ID(), tn.ID(),
		membership.ID(""), // no creator — system-bootstrapped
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
		membership.ID("11111111-1111-1111-1111-111111111111"),
		p.ID(),
		tenant.ID("33333333-3333-3333-3333-333333333333"),
		membership.ID(""),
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
		return true, l.ResetPasswordByAdmin(hashOf(t, plain), "admin", expiresAt, resetAt)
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
		membership.ID(ids.NewV7().String()),
		p.ID(), tenant.ID(ids.NewV7().String()),
		membership.ID(""), testNow,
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
		membership.ID(ids.NewV7().String()),
		p.ID(), tenant.ID(ids.NewV7().String()),
		membership.ID(""), testNow,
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
	missingTenantID := tenant.ID(ids.NewV7().String())
	m, err := membership.New(
		membership.ID(ids.NewV7().String()),
		p.ID(), missingTenantID, membership.ID(""), testNow,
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
		membership.ID(ids.NewV7().String()),
		p.ID(), tenant.ID(ids.NewV7().String()),
		membership.ID(""), testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	router := routerFor(p, m)
	router.credentials().Seed(login.UnmarshalFromDB(login.Snapshot{Owner: login.OwnerOf(m), PasswordHash: broken, SecurityStamp: person.NewSecurityStamp()}))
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
