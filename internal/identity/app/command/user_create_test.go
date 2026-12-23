package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// saturatedGate returns a one-slot gate whose only slot is held for the whole
// test, with a short queue timeout: any password work through it must refuse.
func saturatedGate(t *testing.T) *argon2.Gate {
	t.Helper()
	g := argon2.NewGate(1, 20*time.Millisecond)
	release, err := g.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return g
}

// Each command that hashes or verifies a password refuses with argon2.ErrBusy,
// without doing the work or changing state, when the gate is saturated.
func TestPasswordCommands_RefuseWithErrBusyWhenTheGateIsSaturated(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return testNow }

	t.Run("change password", func(t *testing.T) {
		t.Parallel()
		w := newPasswordMember(t, "real-current-pw")
		before := w.hash(t)
		h := w.handler(tenanttest.NewFakeRepository(), passwordpolicy.Noop{}, unlimitedAttempts{}, testNow).WithArgonGate(saturatedGate(t))
		err := h.Handle(t.Context(), w.change("real-current-pw", "A-Brand-New-Passphrase-9"))
		if !errors.Is(err, argon2.ErrBusy) {
			t.Fatalf("err = %v, want ErrBusy", err)
		}
		if w.hash(t) != before {
			t.Fatal("the password changed although the gate refused")
		}
	})

	t.Run("create user", func(t *testing.T) {
		t.Parallel()
		addr, _ := email.New("recruit@example.test")
		persons := seedPersonRepo(t, nil)
		h := newCreateUserHandlerT(fakeUoW{}, persons, newFakeMembershipRepo(), defaultTenantRepo(t), now, testNewPersonID, testNewMembershipID).
			WithArgonGate(saturatedGate(t))
		_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
			TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Email: addr,
			Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "Recruit", LastName: "Test",
		})
		if !errors.Is(err, argon2.ErrBusy) {
			t.Fatalf("err = %v, want ErrBusy", err)
		}
		if _, e := persons.GetByEmail(t.Context(), addr); e == nil {
			t.Fatal("the person was created although the gate refused")
		}
	})
}

// breachedWord is a checker that reports exactly one password as breached.
type breachedWord string

func (b breachedWord) IsBreached(_ context.Context, plaintext string) (bool, error) {
	return plaintext == string(b), nil
}

// The breached and common password block (NIST SP 800-63B §5.1.1.2) runs at EVERY
// password set, the administrator-chosen temporary passwords included: they are
// sprayable until changed (the compensating control of the per-person sign-in limit,
// ADR 0068 D11 addendum 2). A refused password writes nothing.
func TestCreateUser_RefusesABreachedTemporaryPassword(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	persons := seedPersonRepo(t, nil)
	h := newCreateUserHandlerT(fakeUoW{}, persons, newFakeMembershipRepo(), defaultTenantRepo(t), policyNow, testNewPersonID, testNewMembershipID).
		WithBreachChecker(breachedWord("Pharma@123"))
	_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Email: addr, Password: "Pharma@123", FirstName: "R", LastName: "T",
	})
	if !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("err = %v, want ErrPasswordBreached", err)
	}
	if _, err := persons.GetByEmail(t.Context(), addr); !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("a refused create added the person: %v", err)
	}
}

func TestRegisterTenant_RefusesABreachedAdminPassword(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	h := b2NewRegisterHandler(deps).WithBreachChecker(breachedWord("Welcome@123"))
	cmd := b2RegisterCmd(t)
	cmd.AdminPassword = "Welcome@123"
	if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("err = %v, want ErrPasswordBreached", err)
	}
	if all := deps.tenants.(*tenanttest.FakeRepository).All(); len(all) != 0 {
		t.Fatalf("a refused registration added a tenant: %d", len(all))
	}
}

// NIST SP 800-63B §5.1.1.2 context-specific words (review PSR-M2): a password built on
// the person's own name or email is refused at every password set, as a common one is,
// though no list holds it.
func TestPasswordSets_RefuseAPasswordBuiltOnThePersonsOwnNameOrEmail(t *testing.T) {
	t.Parallel()
	never := breachedWord("")
	addr, _ := email.New("aman.verma@example.test")
	create := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), policyNow, testNewPersonID, testNewMembershipID).
		WithBreachChecker(never)
	for _, pw := range []string{"Aman@2026", "Verma#2026", "AmanVerma1!"} {
		_, err := create.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
			TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Email: addr, Password: pw, FirstName: "Aman", LastName: "Verma",
		})
		if !errors.Is(err, command.ErrPasswordBreached) {
			t.Errorf("create user with %q: %v, want ErrPasswordBreached", pw, err)
		}
	}

	register := b2NewRegisterHandler(b2NewRegisterDeps()).WithBreachChecker(never)
	cmd := b2RegisterCmd(t)
	cmd.AdminPassword = "Alice@2026"
	if _, err := register.Handle(t.Context(), cmd); !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("register tenant with the admin's own name: %v, want ErrPasswordBreached", err)
	}

	w := newPasswordMember(t, "real-current-pw") // Alice Test, alice@example.test
	tenants, tid := lenientTenantRepo(t)
	change := w.change("real-current-pw", "Alice@2026")
	change.TenantID = tid
	if err := w.handler(tenants, never, unlimitedAttempts{}, testNow).Handle(t.Context(), change); !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("change to the person's own name: %v, want ErrPasswordBreached", err)
	}
}

// Fail closed: a handler with no checker wired refuses to set any password rather than
// set one unchecked.
func TestPasswordSets_WithoutABreachCheckerRefuse(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	create := command.NewCreateUserHandler(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), refreshtokentest.NewFakeRepository(), logintest.NewFakeRepository(), testNewStamp, unlimitedAttempts{}, policyNow, testNewPersonID, testNewMembershipID).
		WithAuthority(&fakeAuthorityLock{}, roletest.NewFakeRepository())
	_, err := create.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Email: addr, Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "R", LastName: "T",
	})
	if err == nil || !strings.Contains(err.Error(), "breach checker") {
		t.Fatalf("create user without a breach checker: %v, want a wiring refusal", err)
	}
	d := b2NewRegisterDeps()
	register := command.NewRegisterTenantHandler(d.uow, d.tenants, d.persons, d.memberships, d.roles, d.families, logintest.NewFakeRepository(), testNewStamp, policyNow,
		func() tenancy.ID { return tenancy.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() memberid.ID { return memberid.ID(ids.NewV7().String()) })
	if _, err := register.Handle(t.Context(), b2RegisterCmd(t)); err == nil || !strings.Contains(err.Error(), "breach checker") {
		t.Fatalf("register tenant without a breach checker: %v, want a wiring refusal", err)
	}
}

// Owner ruling 2026-11-21: "SuperAdmin and Platform Team, Company Admin and
// Company Owner are allowed to add users only." CreateUser decides on the FRESH
// actor, so a stale grant below the Administrator tier cannot be used.

// createUserPersons answers GetByID for the acting members (synthesised) and
// everything else from the fake repository.
type createUserPersons struct{ *persontest.FakeRepository }

func (c createUserPersons) GetByID(ctx context.Context, id person.ID) (*person.Person, error) {
	if p, err := c.FakeRepository.GetByID(ctx, id); err == nil {
		return p, nil
	}
	return anyPersons{}.GetByID(ctx, id)
}

func (c createUserPersons) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	out := make(map[person.ID]*person.Person, len(ids))
	for _, id := range ids {
		p, err := c.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, nil
}

func awTenantRepo(t *testing.T) *tenanttest.FakeRepository {
	t.Helper()
	repo := tenanttest.NewFakeRepository()
	s, err := slug.New("authz-world")
	if err != nil {
		t.Fatalf("slug.New: %v", err)
	}
	admin, err := email.New("admin@authz-world.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	tn, err := tenant.New(awTenant, s, "Authz World Pharma Pvt Ltd", "Authz", admin, testNow)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	tn.PullEvents()
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	return repo
}

func (w *authzWorld) createUserHandler(t *testing.T) (command.CreateUserHandler, *persontest.FakeRepository) {
	t.Helper()
	persons := persontest.NewFakeRepository()
	h := command.NewCreateUserHandler(fakeUoW{}, createUserPersons{persons}, w.members, awTenantRepo(t), refreshtokentest.NewFakeRepository(), logintest.NewFakeRepository(), testNewStamp, unlimitedAttempts{}, awClock, testNewPersonID, testNewMembershipID).
		WithAuthority(w.lock, w.roles).WithReportingHistory(w.history).WithBreachChecker(passwordpolicy.Noop{})
	return h, persons
}

func createUserCmd(t *testing.T, to string, a authority.Actor) command.CreateUserCommand {
	t.Helper()
	addr, err := email.New(to)
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	return command.CreateUserCommand{TenantID: awTenant, Email: addr, Password: "Sup3r-Secret-Pass!", FirstName: "New", LastName: "Member", Actor: a, CreatedByMembershipID: a.MembershipID()}
}

// stored members the tokens below name.
func (w *authzWorld) storedAt(t *testing.T, r *role.Role, granted ...string) *membership.Membership {
	t.Helper()
	g := make([]membership.GrantedOverride, 0, len(granted))
	for _, n := range granted {
		g = append(g, membership.GrantedOverride{Permission: permission.FromConstant(n)})
	}
	return w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{r.ID()}, GrantedPermissions: g})
}

func TestCreateUser_OnlyTheAdministratorTierAndOperatorsAddUsers(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	create := p.Users.Create
	type row struct {
		name  string
		actor func(t *testing.T, w *authzWorld) authority.Actor
		want  error // nil = the user is created
	}
	token := func(t *testing.T, m *membership.Membership, rank authority.Rank, perms ...string) authority.Actor {
		return actorAs(t, m.ID(), rank, perms...)
	}
	rows := []row{
		{"company owner", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.storedAt(t, w.owner), authority.RankOwner, tenantAdminEffective()...)
		}, nil},
		{"administrator", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.storedAt(t, w.admin), authority.RankAdmin, tenantAdminEffective()...)
		}, nil},
		// the stale-data cases: the permission is held by an override (the way a member
		// below the tier was given it before the ruling), the token and the stored row agree
		{"a manager holding it by override", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.storedAt(t, w.manager, create), authority.RankManager, create)
		}, authority.ErrAdminTierOnly},
		{"a team lead holding it by override", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.storedAt(t, w.teamLead, create), authority.RankTeamLead, create)
		}, authority.ErrAdminTierOnly},
		{"an executive holding it by override", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.storedAt(t, w.exec, create), authority.RankUser, create)
		}, authority.ErrAdminTierOnly},
		{"a member with no role holding it by override", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.memberSnap(t, membership.Snapshot{GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(create)}}}), authority.RankNone, create)
		}, authority.ErrAdminTierOnly},
		// a token that says Administrator over a stored executive
		{"a token that outranks the stored member", func(t *testing.T, w *authzWorld) authority.Actor {
			return token(t, w.storedAt(t, w.exec, create), authority.RankAdmin, tenantAdminEffective()...)
		}, authority.ErrAdminTierOnly},
		{"the zero actor", func(*testing.T, *authzWorld) authority.Actor { return authority.Actor{} }, authority.ErrNoAuthority},
		{"a super user", func(t *testing.T, _ *authzWorld) authority.Actor { return superActor(t) }, nil},
		{"a platform operator with platform.users.create", func(t *testing.T, _ *authzWorld) authority.Actor {
			return operatorActor(t, p.Platform.UsersCreate)
		}, nil},
		{"a platform operator with platform.users.manage", func(t *testing.T, _ *authzWorld) authority.Actor {
			return operatorActor(t, p.Platform.UsersManage)
		}, nil},
		{"a platform operator with neither", func(t *testing.T, _ *authzWorld) authority.Actor {
			return operatorActor(t, p.Platform.TenantsView)
		}, authority.ErrNoAuthority},
		{"an impersonation session", func(t *testing.T, _ *authzWorld) authority.Actor {
			a, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9996)), TenantID: awTenant, IsImpersonation: true, EffectivePermissions: tenantAdminEffective()})
			if err != nil {
				t.Fatalf("NewActor: %v", err)
			}
			return a
		}, nil},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			h, persons := w.createUserHandler(t)
			cmd := createUserCmd(t, faketest.New(t).Email("new.member"), r.actor(t, w))
			_, err := h.Handle(t.Context(), cmd)
			switch {
			case r.want == nil && err != nil:
				t.Fatalf("Handle: %v, want the user created", err)
			case r.want != nil && !errors.Is(err, r.want):
				t.Fatalf("Handle: %v, want %v", err, r.want)
			}
			_, perr := persons.GetByEmail(t.Context(), cmd.Email)
			if created := perr == nil; created != (r.want == nil) {
				t.Fatalf("person created = %v, want %v (a refusal writes nothing)", created, r.want == nil)
			}
		})
	}
}

// A refusal answers before the tenant is read, the password hashed, or the email
// looked up: a caller below the tier learns nothing about other companies.
func TestCreateUser_ARefusedCallerLearnsNothingAboutTheEmail(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h, persons := w.createUserHandler(t)
	// the email is already an active member elsewhere
	other := newTestPerson(t)
	if err := persons.Add(t.Context(), other); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	if err := w.members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(8001)), PersonID: other.ID(),
		TenantID: tenancy.ID(awID(8002)), Status: membership.StatusActive, JoinedAt: testNow})); err != nil {
		t.Fatalf("members.Add: %v", err)
	}
	mgr := w.storedAt(t, w.manager, permission.IdentityPermissions.Users.Create)
	cmd := command.CreateUserCommand{TenantID: awTenant, Email: other.Email(), Password: "Sup3r-Secret-Pass!", FirstName: "X", LastName: "Y",
		Actor: actorAs(t, mgr.ID(), authority.RankManager, permission.IdentityPermissions.Users.Create)}
	if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrAdminTierOnly) {
		t.Fatalf("Handle: %v, want ErrAdminTierOnly (before the address is looked up)", err)
	}
}

func operatorActor(t *testing.T, perms ...string) authority.Actor {
	t.Helper()
	r := authority.RankNone.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9995)), TenantID: tenancy.ID(awID(9994)), Rank: &r, IsPlatformOperator: true, EffectivePermissions: perms})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a
}

// newCreateUserHandlerT is the handler the tests that are not about authority
// use: wired with a no-op lock and an empty role store (their callers are super
// users, who are not re-read).
func newCreateUserHandlerT(uow pg.UnitOfWork, persons person.Repository, members membership.Repository, tenants tenant.Repository,
	now func() time.Time, newPersonID func() person.ID, newMembershipID func() memberid.ID) command.CreateUserHandler {
	return command.NewCreateUserHandler(uow, persons, members, tenants, refreshtokentest.NewFakeRepository(), logintest.NewFakeRepository(), testNewStamp, unlimitedAttempts{}, now, newPersonID, newMembershipID).
		WithAuthority(&fakeAuthorityLock{}, roletest.NewFakeRepository()).WithBreachChecker(passwordpolicy.Noop{})
}

// failingPersonsRepoForUser injects errors on GetByEmail + Add.
type failingPersonsRepoForUser struct {
	*persontest.FakeRepository
	getByEmailErr error
	addErr        error
}

func (r *failingPersonsRepoForUser) GetByEmail(ctx context.Context, e email.Address) (*person.Person, error) {
	if r.getByEmailErr != nil {
		return nil, r.getByEmailErr
	}
	return r.FakeRepository.GetByEmail(ctx, e)
}

func (r *failingPersonsRepoForUser) Add(ctx context.Context, p *person.Person) error {
	if r.addErr != nil {
		return r.addErr
	}
	return r.FakeRepository.Add(ctx, p)
}

// Test-local ID factories — fresh UUIDv7 per call (production shape).
func testNewPersonID() person.ID       { return person.ID(ids.NewV7().String()) }
func testNewMembershipID() memberid.ID { return memberid.ID(ids.NewV7().String()) }

// TestNewCreateUserHandler_PanicsOnNilDeps — uow, persons, memberships are all
// required at composition time.
func TestNewCreateUserHandler_PanicsOnNilDeps(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		fn   func()
	}{
		{
			name: "nil uow",
			fn: func() {
				_ = command.NewCreateUserHandler(nil, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), refreshtokentest.NewFakeRepository(), logintest.NewFakeRepository(), testNewStamp, unlimitedAttempts{}, func() time.Time { return testNow }, testNewPersonID, testNewMembershipID) // arch-test:ignore-err - test fixture setup
			},
		},
		{
			name: "nil persons",
			fn: func() {
				_ = command.NewCreateUserHandler(fakeUoW{}, nil, newFakeMembershipRepo(), defaultTenantRepo(t), refreshtokentest.NewFakeRepository(), logintest.NewFakeRepository(), testNewStamp, unlimitedAttempts{}, func() time.Time { return testNow }, testNewPersonID, testNewMembershipID) // arch-test:ignore-err - test fixture setup
			},
		},
		{
			name: "nil memberships",
			fn: func() {
				_ = command.NewCreateUserHandler(fakeUoW{}, seedPersonRepo(t, nil), nil, defaultTenantRepo(t), refreshtokentest.NewFakeRepository(), logintest.NewFakeRepository(), testNewStamp, unlimitedAttempts{}, func() time.Time { return testNow }, testNewPersonID, testNewMembershipID) // arch-test:ignore-err - test fixture setup
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Error("expected panic on nil dep")
				}
			}()
			c.fn()
		})
	}
}

// TestCreateUser_RejectsZeroTenantID — input guard before any repo/uow call.
func TestCreateUser_RejectsZeroTenantID(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)

	_, err = h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID(""),
		Email:    addr,
		Password: "Tr0ub4dor&3-fresh-passphrase",
	})
	if err == nil {
		t.Fatal("expected error for zero tenant id, got nil")
	}
}

// TestCreateUser_RejectsZeroEmail — guard-in-depth on the email VO.
func TestCreateUser_RejectsZeroEmail(t *testing.T) {
	t.Parallel()
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)

	_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"),
		Email:    email.Address{},
		Password: "Tr0ub4dor&3-fresh-passphrase",
	})
	if err == nil {
		t.Fatal("expected error for zero email, got nil")
	}
}

// TestCreateUser_BrandNewPerson_HappyPath — new Person + Membership minted in
// one pass.
func TestCreateUser_BrandNewPerson_HappyPath(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	persons := seedPersonRepo(t, nil)
	members := newFakeMembershipRepo()
	h := newCreateUserHandlerT(fakeUoW{}, persons, members, defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)

	res, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID:  tenancy.ID("11111111-1111-1111-1111-111111111111"),
		Email:     addr,
		Password:  "Tr0ub4dor&3-fresh-passphrase",
		FirstName: "Recruit",
		LastName:  "Test",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.PersonID.IsZero() {
		t.Error("PersonID is zero — handler should mint a fresh person.ID")
	}
	if res.MembershipID == memberid.ID("") {
		t.Error("MembershipID is empty — handler should mint a fresh memberid.ID")
	}
}

// TestCreateUser_RejectsEmptyPassword — hashPassword short-circuits on empty
// password with "create user: password required".
func TestCreateUser_RejectsEmptyPassword(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
	_, err = h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"),
		Email:    addr,
		Password: "", // empty
	})
	if err == nil {
		t.Fatal("expected error for empty password, got nil")
	}
	if !strings.Contains(err.Error(), "password required") {
		t.Errorf("err = %v, want contains 'password required'", err)
	}
}

// TestCreateUser_PersonsGetByEmail_NonNotFoundError_Wrapped — a generic lookup
// failure wraps as "create user: lookup person" and must NOT collapse to
// not-found (which would mint a duplicate Person).
func TestCreateUser_PersonsGetByEmail_NonNotFoundError_Wrapped(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	persons := &failingPersonsRepoForUser{
		FakeRepository: persontest.NewFakeRepository(),
		getByEmailErr:  errBoom,
	}
	h := newCreateUserHandlerT(fakeUoW{}, persons, newFakeMembershipRepo(), defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
	_, err = h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"),
		Email:    addr,
		Password: "Tr0ub4dor&3-strong",
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want chain includes errBoom", err)
	}
}

// TestCreateUser_FindOrCreatePerson_AggregateError_Wrapped — empty FirstName
// → person.ErrInvalid, wrapped as "create user: construct person".
func TestCreateUser_FindOrCreatePerson_AggregateError_Wrapped(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
	_, err = h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID:  tenancy.ID("11111111-1111-1111-1111-111111111111"),
		Email:     addr,
		Password:  "Tr0ub4dor&3-strong",
		FirstName: "", // aggregate ctor rejects empty first name
		LastName:  "x",
	})
	if !errors.Is(err, person.ErrInvalid) {
		t.Fatalf("err = %v, want wraps person.ErrInvalid", err)
	}
}

// TestCreateUser_PersonsAdd_EmailTakenEveryTime_GivesUp — a person insert that keeps losing the
// address to a person the lookup never finds is retried a bounded number of times, then answers
// ErrPersonMembershipsChanging (409 person_memberships_changing: retry).
func TestCreateUser_PersonsAdd_EmailTakenEveryTime_GivesUp(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	persons := &failingPersonsRepoForUser{
		FakeRepository: persontest.NewFakeRepository(),
		addErr:         person.ErrEmailTaken,
	}
	h := newCreateUserHandlerT(fakeUoW{}, persons, newFakeMembershipRepo(), defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
	_, err = h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID:  tenancy.ID("11111111-1111-1111-1111-111111111111"),
		Email:     addr,
		Password:  "Tr0ub4dor&3-strong",
		FirstName: "Recruit",
		LastName:  "Test",
	})
	if !errors.Is(err, command.ErrPersonMembershipsChanging) {
		t.Fatalf("err = %v, want ErrPersonMembershipsChanging", err)
	}
}

// TestCreateUser_PreExistingPerson_NoActiveMembership_AttachesAndReports — a
// Person between jobs is reused; the new membership's login gets the typed initial
// password (ADR 0079 amendment: a login is (company, email)).
func TestCreateUser_PreExistingPerson_NoActiveMembership_AttachesAndReports(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	// A returning person is attached only by the company's own administrator (re-review 2
	// RR2-M1).
	w := newJoinWorld(t)
	existing := w.returning(t, addr.String())

	res, err := w.create(t).Handle(t.Context(), command.CreateUserCommand{Actor: w.admin,
		TenantID:  awTenant,
		Email:     addr,
		Password:  "Tr0ub4dor&3-strong",
		FirstName: "Recruit",
		LastName:  "Test",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.PersonID != existing.ID() {
		t.Errorf("PersonID = %s, want %s (reuse existing)", res.PersonID, existing.ID())
	}
	if res.MembershipID.IsZero() {
		t.Error("MembershipID is empty — handler should mint a fresh memberid.ID")
	}
}

// newPersonWithEmail constructs a Person at the given email (the find-or-create
// arms need control over it, unlike newTestPerson's fixed address).
func newPersonWithEmail(t *testing.T, addrStr, first, last string) *person.Person {
	t.Helper()
	addr, err := email.New(addrStr)
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	p, err := person.New(person.ID(ids.NewV7().String()), addr, first, last, testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	_ = p.PullEvents()
	return p
}

// defaultTenantRepo seeds the two tenants the create-user tests address, each
// with the default password policy: CreateUser loads the target tenant's policy.
func defaultTenantRepo(t *testing.T) *tenanttest.FakeRepository {
	t.Helper()
	repo := tenanttest.NewFakeRepository()
	for i, id := range []tenancy.ID{"11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"} {
		s, err := slug.New("seeded-" + strconv.Itoa(i))
		if err != nil {
			t.Fatalf("slug.New: %v", err)
		}
		admin, err := email.New("admin" + strconv.Itoa(i) + "@seeded.test")
		if err != nil {
			t.Fatalf("email.New: %v", err)
		}
		tn, err := tenant.New(id, s, "Seeded Pharma Pvt Ltd", "Seeded", admin, testNow)
		if err != nil {
			t.Fatalf("tenant.New: %v", err)
		}
		tn.PullEvents()
		if err := repo.Add(t.Context(), tn); err != nil {
			t.Fatalf("tenants.Add: %v", err)
		}
	}
	return repo
}
