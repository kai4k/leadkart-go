package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

// Re-review 2: the join of an existing person (POST /users, POST /tenants) and every initial
// password an admin types.

// joinWorld is the credential world's company with an administrator acting as themself (not an
// operator scope, not an impersonation session), their person stored.
type joinWorld struct {
	*credWorld
	admin       authority.Actor
	adminPerson person.ID
}

func newJoinWorld(t *testing.T) *joinWorld {
	t.Helper()
	w := newCredWorld(t)
	m := w.member(t, w.admin)
	personFor(t, w.persons, m.PersonID())
	return &joinWorld{credWorld: w, admin: w.adminOf(t, m), adminPerson: m.PersonID()}
}

// handler is a create-user handler over persons and members, the families wired.
func (w *joinWorld) handler(t *testing.T, persons person.Repository, members membership.Repository) command.CreateUserHandler {
	t.Helper()
	return w.handlerWithin(t, persons, members, unlimitedAttempts{})
}

// handlerWithin is the handler on the budget attempts (re-review 4: required at construction).
func (w *joinWorld) handlerWithin(t *testing.T, persons person.Repository, members membership.Repository, attempts command.AttemptLimiter) command.CreateUserHandler {
	t.Helper()
	return command.NewCreateUserHandler(fakeUoW{}, persons, members, awTenantRepo(t), w.families, w.logins, testNewStamp, attempts, awClock, testNewPersonID, testNewMembershipID).
		WithAuthority(w.lock, w.roles).WithBreachChecker(passwordpolicy.Noop{})
}

func (w *joinWorld) create(t *testing.T) command.CreateUserHandler {
	t.Helper()
	return w.handler(t, w.persons, w.members)
}

// impersonation is an impersonation session inside the company.
func (w *joinWorld) impersonation(t *testing.T) authority.Actor {
	t.Helper()
	r := authority.RankOwner.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9303)), TenantID: awTenant, Rank: &r,
		EffectivePermissions: tenantAdminEffective(), IsImpersonation: true, OperatorPersonID: person.ID(awID(9304))})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// returning stores an existing person at to, active in no company.
func (w *joinWorld) returning(t *testing.T, to string) *person.Person {
	t.Helper()
	p := newPersonWithEmail(t, to, "Returning", "Member")
	p.PullEvents()
	if err := w.persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func joinCmd(t *testing.T, to string, a authority.Actor) command.CreateUserCommand {
	t.Helper()
	return command.CreateUserCommand{Actor: a, TenantID: awTenant, Email: mustAddr(t, to), Password: "Tr0ub4dor&3-strong", FirstName: "Join", LastName: "Er"}
}

// RR2-M6: a brand-new person's initial password lives the temporary-password lifetime too.
func TestCreateUser_NewPersonsInitialPasswordLivesTheLifetime(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	cmd := joinCmd(t, faketest.New(t).Email("new"), w.admin)
	res, err := w.create(t).WithTemporaryPasswordTTL(3*time.Hour).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	wantInitialPassword(t, w.logins, res.MembershipID, cmd.Password, 3*time.Hour, nil, "", w.adminPerson)
}

// RR2-M3, ADR 0079 amendment: the refresh families and the logins are constructor dependencies:
// a handler without them is never built (it could not end a returning person's sessions in the
// company, or give the membership its login).
func TestNewCreateUserHandler_RequiresTheFamiliesAndTheLogins(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(){
		"no families": func() {
			_ = command.NewCreateUserHandler(fakeUoW{}, persontest.NewFakeRepository(), newFakeMembershipRepo(), defaultTenantRepo(t), nil, logintest.NewFakeRepository(), testNewStamp, // arch-test:ignore-err - constructor panics, return unused
				unlimitedAttempts{}, func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
		},
		"no logins": func() {
			_ = command.NewCreateUserHandler(fakeUoW{}, persontest.NewFakeRepository(), newFakeMembershipRepo(), defaultTenantRepo(t), refreshtokentest.NewFakeRepository(), nil, testNewStamp, // arch-test:ignore-err - constructor panics, return unused
				unlimitedAttempts{}, func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("a create-user handler was built without it")
				}
			}()
			build()
		})
	}
}

// ADR 0079 amendment (supersedes re-review 2 RR2-M1): an impersonation session adding a person
// who signs in to another company gives only this company's membership its login; the login in
// the other company is untouched, so the session learns nothing that signs in there.
func TestCreateUser_ImpersonationGivesOnlyThisCompanysLogin(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	existing := w.returning(t, "returning@example.test")
	inY := w.memberElsewhere(t, existing.ID(), membership.StatusActive)
	yBefore := seedPassword(t, w.logins, inY, "Y-Own-Passw0rd").PasswordHash()
	cmd := joinCmd(t, "returning@example.test", w.impersonation(t))
	res, err := w.create(t).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("an impersonation session adding a returning person: %v", err)
	}
	if res.PersonID != existing.ID() {
		t.Fatalf("person %s, want the existing one", res.PersonID)
	}
	if !w.signsIn(t, res.MembershipID, cmd.Password) {
		t.Fatal("the company's membership does not hold the typed initial password")
	}
	if w.loginOf(t, inY.ID()).hash != yBefore {
		t.Fatal("the impersonation session changed the login of another company")
	}
}

// orderedJoinPersons and orderedJoinMembers record the person row and membership writes in order.
type orderedJoinPersons struct {
	*persontest.FakeRepository
	writes *[]string
}

func (o orderedJoinPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	*o.writes = append(*o.writes, "person")
	return o.FakeRepository.UpdateByID(ctx, id, fn)
}

type orderedJoinMembers struct {
	*membershiptest.FakeRepository
	writes *[]string
}

func (o orderedJoinMembers) Add(ctx context.Context, m *membership.Membership) error {
	*o.writes = append(*o.writes, "membership")
	return o.FakeRepository.Add(ctx, m)
}

// RR2-M4: one lock order for every return to a company: the person row before the membership
// (a reactivation takes the person row before it writes the status), so a join and a
// reactivation of one person never wait on each other in a cycle.
func TestCreateUser_ReturningPersonIsLockedBeforeTheMembership(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	w.returning(t, "returning@example.test")
	writes := &[]string{}
	persons := orderedJoinPersons{FakeRepository: w.persons, writes: writes}
	members := orderedJoinMembers{FakeRepository: w.members, writes: writes}
	if _, err := w.handler(t, persons, members).Handle(t.Context(), joinCmd(t, "returning@example.test", w.admin)); err != nil {
		t.Fatal(err)
	}
	if len(*writes) < 2 || (*writes)[0] != "person" || (*writes)[1] != "membership" {
		t.Fatalf("writes %v, want the person row first, then the membership", *writes)
	}
}

// staleLookup answers the first GetByEmail with a copy of the person as it was read before a
// concurrent email change committed.
type staleLookup struct {
	*persontest.FakeRepository
	stale *person.Person
	used  bool
}

func (s *staleLookup) GetByEmail(ctx context.Context, e email.Address) (*person.Person, error) {
	if !s.used {
		s.used = true
		return s.stale, nil
	}
	return s.FakeRepository.GetByEmail(ctx, e)
}

// RR2-M4: the person found by the typed address is read again under their row lock; one whose
// address changed in between (a staff edit) is not attached: the join starts over and the
// address, now free, gets a brand-new person.
func TestCreateUser_ReturningPersonIsReadAgainUnderTheLock(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	stale := newPersonWithEmail(t, "returning@example.test", "Returning", "Member")
	moved := person.UnmarshalFromDB(person.Snapshot{ID: stale.ID(), Email: mustAddr(t, faketest.New(t).Email("moved")), FirstName: "Returning", LastName: "Member",
		IsActive: true, CreatedAt: testNow})
	if err := w.persons.Add(t.Context(), moved); err != nil {
		t.Fatal(err)
	}
	persons := &staleLookup{FakeRepository: w.persons, stale: stale}
	res, err := w.handler(t, persons, w.members).Handle(t.Context(), joinCmd(t, "returning@example.test", w.admin))
	if err != nil {
		t.Fatal(err)
	}
	if res.PersonID == stale.ID() {
		t.Fatalf("attached %s, want a brand-new person for the freed address", res.PersonID)
	}
	if all, _ := w.members.ListAllForPerson(t.Context(), stale.ID()); len(all) != 0 {
		t.Fatal("the person who moved away from the address was attached")
	}
}

// memberElsewhere stores a membership of p in a company other than the join's, in status s.
func (w *joinWorld) memberElsewhere(t *testing.T, p person.ID, s membership.Status) *membership.Membership {
	t.Helper()
	w.next++
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(w.next)), PersonID: p, TenantID: tenancy.ID(awID(9502 + w.next)),
		Status: s, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

// ADR 0079 amendment, goal 9 (supersedes pre-flight F7 and owner decision 2026-12-08 C1(a)): a
// login is (company, email). A person who signs in to another company, Active, switched off or
// left there, joins with this company's own login: the typed initial password, must change, the
// temporary-password lifetime, their session in this company ended. Their login in the other
// company, its password, stamp and session, is untouched, and its password never signs in here.
func TestCreateUser_PersonKnownElsewhereGetsThisCompanysOwnLogin(t *testing.T) {
	t.Parallel()
	const yPassword = "Y-Own-Passw0rd"
	for _, status := range []membership.Status{membership.StatusActive, membership.StatusInactive, membership.StatusLeft} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			w := newJoinWorld(t)
			existing := w.returning(t, "elsewhere@example.test")
			inY := w.memberElsewhere(t, existing.ID(), status)
			yBefore := seedPassword(t, w.logins, inY, yPassword)
			yFamily := seedFamilyIn(t, w.families, existing.ID(), inY.TenantID())
			xFamily := seedFamilyIn(t, w.families, existing.ID(), awTenant)

			cmd := joinCmd(t, "elsewhere@example.test", w.admin)
			res, err := w.create(t).WithTemporaryPasswordTTL(2*time.Hour).Handle(t.Context(), cmd)
			if err != nil {
				t.Fatalf("join: %v", err)
			}
			if res.PersonID != existing.ID() {
				t.Fatalf("person %s, want the existing one", res.PersonID)
			}
			wantInitialPassword(t, w.logins, res.MembershipID, cmd.Password, 2*time.Hour, w.families, xFamily, w.adminPerson)
			if w.signsIn(t, res.MembershipID, yPassword) {
				t.Fatal("the other company's password signs in to the joining company")
			}
			y := loginOf(t, w.logins, inY.ID())
			if y.PasswordHash() != yBefore.PasswordHash() || !y.SecurityStamp().Equal(yBefore.SecurityStamp()) || y.MustChangePassword() {
				t.Fatal("the join changed the login of the other company")
			}
			if f, _ := w.families.GetByID(t.Context(), yFamily); f == nil || f.IsRevoked() {
				t.Fatal("the join ended the session of the other company")
			}
			if m, err := w.members.GetByID(t.Context(), awTenant, res.MembershipID); err != nil || m.Status() != membership.StatusActive {
				t.Fatalf("the new membership: %v, want Active", err)
			}
		})
	}
}

// racingPersons loses the first insert of a person to a concurrent join that created rival (and
// its membership elsewhere) first: the insert answers person.ErrEmailTaken, as the unique index
// does once the rival commits.
type racingPersons struct {
	*persontest.FakeRepository
	rival  *person.Person
	before func()
	raced  bool
}

func (r *racingPersons) Add(ctx context.Context, p *person.Person) error {
	if r.raced {
		return r.FakeRepository.Add(ctx, p)
	}
	r.raced = true
	if err := r.FakeRepository.Add(ctx, r.rival); err != nil {
		return err
	}
	r.before()
	return person.ErrEmailTaken
}

// Two joins of a new address race: the one that loses the person insert looks the address up
// again and joins the person the other created; its membership gets its own login with the typed
// password, and the winner's login is untouched.
func TestCreateUser_LosingTheRaceForANewAddressJoinsTheWinner(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	rival := newPersonWithEmail(t, "racing@example.test", "Racing", "Member")
	rival.PullEvents()
	var winner *membership.Membership
	persons := &racingPersons{FakeRepository: w.persons, rival: rival, before: func() {
		winner = w.memberElsewhere(t, rival.ID(), membership.StatusActive)
		seedPassword(t, w.logins, winner, "Winner-Passw0rd")
	}}

	cmd := joinCmd(t, "racing@example.test", w.admin)
	res, err := w.handler(t, persons, w.members).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("the losing join: %v", err)
	}
	if res.PersonID != rival.ID() {
		t.Fatalf("person %s, want the winner's", res.PersonID)
	}
	if !w.signsIn(t, res.MembershipID, cmd.Password) || !w.signsIn(t, winner.ID(), "Winner-Passw0rd") {
		t.Fatal("each company's login does not hold its own password")
	}
}

// Re-review 2 OOS-A: a person who already has a membership in the company (an inactive one: the
// way back is a reactivation) is refused with a typed conflict, never a server error, and keeps
// their login.
func TestCreateUser_AFormerMemberOfTheCompanyIsToldToReactivate(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	existing := w.returning(t, "former@example.test")
	former := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(9401)), PersonID: existing.ID(), TenantID: awTenant,
		Status: membership.StatusInactive, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), former); err != nil {
		t.Fatal(err)
	}
	seedPassword(t, w.logins, former, memberPassword)
	before := w.loginOf(t, former.ID())
	if _, err := w.create(t).Handle(t.Context(), joinCmd(t, "former@example.test", w.admin)); !errors.Is(err, command.ErrUserAlreadyMember) {
		t.Fatalf("a former member: %v, want ErrUserAlreadyMember", err)
	}
	if w.loginOf(t, former.ID()) != before {
		t.Fatal("the refused add changed the former member's login")
	}
}

// Re-review 2 OOS-C: adding members is budgeted per acting person (each add can answer
// user_already_member), spent once the caller may add members and before any address is looked
// up or password hashed: over it, 429 and nothing is created. A caller who may not add members
// spends nothing.
func TestCreateUser_BudgetPerActingPerson(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	limiter := &budget{allow: 1}
	h := w.handlerWithin(t, w.persons, w.members, limiter)
	if _, err := h.Handle(t.Context(), joinCmd(t, faketest.New(t).Email("first"), w.admin)); err != nil {
		t.Fatal(err)
	}
	_, err := h.Handle(t.Context(), joinCmd(t, "second@example.test", w.admin))
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("over the budget: %v, want signin.TooManyAttemptsError", err)
	}
	if _, err := w.persons.GetByEmail(t.Context(), mustAddr(t, "second@example.test")); !errors.Is(err, person.ErrNotFound) {
		t.Fatal("a person was created over the budget")
	}
	if len(limiter.keys) != 2 || limiter.keys[0] != w.adminPerson.String() || limiter.keys[1] != limiter.keys[0] {
		t.Fatalf("budget keys %v, want the acting person's twice", limiter.keys)
	}
	r := authority.RankUser.Int()
	noPerm, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9305)), TenantID: awTenant, Rank: &r, OperatorPersonID: person.ID(awID(9306))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Handle(t.Context(), joinCmd(t, faketest.New(t).Email("third"), noPerm)); err == nil || len(limiter.keys) != 2 {
		t.Fatalf("a caller who may not add members: %v, spent %d", err, len(limiter.keys)-2)
	}
}

// ----- registration --------------------------------------------------------------

// RR2-M6: the new owner's initial password lives the temporary-password lifetime.
func TestRegisterTenant_NewOwnersInitialPasswordLivesTheLifetime(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	out, err := b2NewRegisterHandler(deps).WithTemporaryPasswordTTL(5*time.Hour).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	wantInitialPassword(t, deps.logins, out.MembershipID, cmd.AdminPassword, 5*time.Hour, nil, "", "")
}

// RR2-M3, ADR 0079 amendment: the registration handler is never built without the refresh
// families or the logins.
func TestNewRegisterTenantHandler_RequiresTheFamiliesAndTheLogins(t *testing.T) {
	t.Parallel()
	d := b2NewRegisterDeps()
	for name, deps := range map[string]struct {
		families refreshtoken.Repository
		logins   login.Repository
	}{
		"no families": {logins: d.logins},
		"no logins":   {families: d.families},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("a registration handler was built without it")
				}
			}()
			_ = command.NewRegisterTenantHandler(d.uow, d.tenants, d.persons, d.memberships, d.roles, deps.families, deps.logins, testNewStamp, func() time.Time { return testNow }, // arch-test:ignore-err - constructor panics, return unused
				func() tenancy.ID { return tenancy.ID(awID(9501)) }, func() person.ID { return person.ID(awID(9502)) }, func() memberid.ID { return memberid.ID(awID(9503)) })
		})
	}
}

// RR2-M2: the operator who registers a company whose owner is a returning person is named on
// the audit event of the owner membership's initial password.
func TestRegisterTenant_ReturningOwnersPasswordNamesTheOperator(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	cmd.IssuedBy = person.ID(awID(9504))
	existing := b2PrebuiltPerson(t, cmd.AdminEmail, person.ID(awID(9505)))
	existing.PullEvents()
	if err := deps.persons.Add(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	out, err := b2NewRegisterHandler(deps).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	wantInitialPassword(t, deps.logins, out.MembershipID, cmd.AdminPassword, command.DefaultTemporaryPasswordTTL, nil, "", cmd.IssuedBy)
}

// RR2-M4: registration takes the returning owner's person row before it inserts the membership.
func TestRegisterTenant_ReturningOwnerIsLockedBeforeTheMembership(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	writes := &[]string{}
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), b2PrebuiltPerson(t, cmd.AdminEmail, person.ID(awID(9506)))); err != nil {
		t.Fatal(err)
	}
	deps.persons = orderedJoinPersons{FakeRepository: persons, writes: writes}
	deps.memberships = orderedJoinMembers{FakeRepository: membershiptest.NewFakeRepository(), writes: writes}
	if _, err := b2NewRegisterHandler(deps).Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if len(*writes) < 2 || (*writes)[0] != "person" || (*writes)[1] != "membership" {
		t.Fatalf("writes %v, want the person row first, then the membership", *writes)
	}
}

// Owner decision 2026-12-08: a LeadKart staff email (a current member of the platform tenant,
// switched off there or not) is never attached to a company: POST /users answers ErrStaffEmail
// and writes nothing. LeadKart's own tenant adds its staff as ever.
func TestCreateUser_LeadKartStaffIsNeverAttached(t *testing.T) {
	t.Parallel()
	platform := tenancy.ID(awID(9000))
	for _, status := range []membership.Status{membership.StatusActive, membership.StatusInactive} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			cw := newCredWorld(t)
			m := cw.member(t, cw.admin)
			personFor(t, cw.persons, m.PersonID())
			r := authority.RankAdmin.Int()
			admin, err := authority.NewActor(authority.ActorInput{MembershipID: m.ID(), TenantID: awTenant, Rank: &r,
				EffectivePermissions: tenantAdminEffective(), OperatorPersonID: m.PersonID(), PlatformTenantID: platform})
			if err != nil {
				t.Fatal(err)
			}
			w := &joinWorld{credWorld: cw, admin: admin, adminPerson: m.PersonID()}
			staffer := w.returning(t, "staffer@example.test")
			w.next++
			staffM := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(w.next)), PersonID: staffer.ID(),
				TenantID: platform, Status: status, JoinedAt: testNow})
			if err := w.members.Add(t.Context(), staffM); err != nil {
				t.Fatal(err)
			}
			seedPassword(t, w.logins, staffM, "Staff-Own-Passw0rd")
			before := w.loginOf(t, staffM.ID())

			if _, err := w.create(t).Handle(t.Context(), joinCmd(t, "staffer@example.test", admin)); !errors.Is(err, command.ErrStaffEmail) {
				t.Fatalf("join a staff email: %v, want ErrStaffEmail", err)
			}
			all, err := w.members.ListAllForPerson(t.Context(), staffer.ID())
			if err != nil || len(all) != 1 {
				t.Fatalf("the staff person's memberships: %d (%v), want only the platform one", len(all), err)
			}
			if w.loginOf(t, staffM.ID()) != before || len(w.logins.Events) != 0 {
				t.Fatal("the refused join wrote a login")
			}
		})
	}
}
