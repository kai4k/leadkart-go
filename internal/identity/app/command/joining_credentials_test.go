package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
	return command.NewCreateUserHandler(fakeUoW{}, persons, members, awTenantRepo(t), w.families, attempts, awClock, testNewPersonID, testNewMembershipID).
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
	a, err := authority.NewActor(authority.ActorInput{MembershipID: membership.ID(awID(9303)), TenantID: awTenant, Rank: &r,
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
	res, err := w.create(t).WithTemporaryPasswordTTL(3*time.Hour).Handle(t.Context(), joinCmd(t, "new@example.test", w.admin))
	if err != nil {
		t.Fatal(err)
	}
	got := w.got(t, res.PersonID)
	if !got.MustChangePassword() || !got.TemporaryPasswordExpiresAt().Equal(testNow.Add(3*time.Hour)) {
		t.Fatalf("must change %v, expires %v, want true and now + 3h", got.MustChangePassword(), got.TemporaryPasswordExpiresAt())
	}
}

// RR2-M3: the refresh families are a constructor dependency: a handler without them is never
// built (it could not end a returning person's sessions).
func TestNewCreateUserHandler_RequiresTheFamilies(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("a create-user handler was built without the refresh families")
		}
	}()
	_ = command.NewCreateUserHandler(fakeUoW{}, persontest.NewFakeRepository(), newFakeMembershipRepo(), defaultTenantRepo(t), nil, unlimitedAttempts{}, // arch-test:ignore-err - constructor panics, return unused
		func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
}

// RR2-M1: an impersonation session never gives a returning person the company's password
// (impersonation_not_allowed): nothing is attached or changed. A brand-new person is added.
// The admin side does: the company's administrator (the other tests) and staff through an
// operator scope.
func TestCreateUser_ReturningPersonNeverInAnImpersonationSession(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	existing := w.returning(t, "returning@example.test")
	before := existing.PasswordHash()
	h := w.create(t)
	if _, err := h.Handle(t.Context(), joinCmd(t, "returning@example.test", w.impersonation(t))); !errors.Is(err, authority.ErrImpersonationNotAllowed) {
		t.Fatalf("returning person: %v, want ErrImpersonationNotAllowed", err)
	}
	if got := w.got(t, existing.ID()); got.PasswordHash() != before || got.MustChangePassword() {
		t.Fatal("the refused join changed the returning person's credential")
	}
	if all, _ := w.members.ListAllForPerson(t.Context(), existing.ID()); len(all) != 0 {
		t.Fatalf("the refused join attached the person: %d memberships", len(all))
	}
	if _, err := h.Handle(t.Context(), joinCmd(t, "brand-new@example.test", w.impersonation(t))); err != nil {
		t.Fatalf("a brand-new person: %v", err)
	}

	operator := staffActor(t, false, person.ID(awID(9310)))
	if _, err := h.Handle(t.Context(), joinCmd(t, "returning@example.test", operator)); err != nil {
		t.Fatalf("an operator scope adding the returning person: %v", err)
	}
	if !w.got(t, existing.ID()).MustChangePassword() {
		t.Fatal("the operator's join did not issue the company's password")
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
	moved := person.UnmarshalFromDB(person.Snapshot{ID: stale.ID(), Email: mustAddr(t, "moved@example.test"), FirstName: "Returning", LastName: "Member",
		PasswordHash: stale.PasswordHash(), SecurityStamp: stale.SecurityStamp(), IsActive: true, CreatedAt: testNow})
	if err := w.persons.Add(t.Context(), moved); err != nil {
		t.Fatal(err)
	}
	persons := &staleLookup{FakeRepository: w.persons, stale: stale}
	res, err := w.handler(t, persons, w.members).Handle(t.Context(), joinCmd(t, "returning@example.test", w.admin))
	if err != nil {
		t.Fatal(err)
	}
	if res.PersonExisted || res.PersonID == stale.ID() {
		t.Fatalf("attached %s (existed %v), want a brand-new person for the freed address", res.PersonID, res.PersonExisted)
	}
	if got := w.got(t, stale.ID()); got.PasswordHash() != stale.PasswordHash() || got.MustChangePassword() {
		t.Fatal("the person who moved away from the address had their credential replaced")
	}
}

// memberElsewhere stores a membership of p in a company other than the join's, in status s.
func (w *joinWorld) memberElsewhere(t *testing.T, p person.ID, s membership.Status) {
	t.Helper()
	w.next++
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(w.next)), PersonID: p, TenantID: tenant.ID(awID(9502 + w.next)),
		Status: s, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
}

// ADR 0079 (pre-flight F7): a person Active in another company joins with the login they already
// have there: the typed initial password is ignored, and their password, temporary password, stamp
// and sessions are untouched (PersonExisted). Decided under the person row lock, on what is there
// then. An impersonation session may add them too: no credential is given (re-review 2 RR2-M1 is
// about replacing one).
func TestCreateUser_PersonActiveElsewhereKeepsTheirPassword(t *testing.T) {
	t.Parallel()
	for name, actor := range map[string]func(w *joinWorld) authority.Actor{
		"the company's administrator": func(w *joinWorld) authority.Actor { return w.admin },
		"an impersonation session":    func(w *joinWorld) authority.Actor { return w.impersonation(t) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newJoinWorld(t)
			existing := w.returning(t, "elsewhere@example.test")
			if err := w.persons.UpdateByID(t.Context(), existing.ID(), func(p *person.Person) (bool, error) {
				return true, p.ResetPasswordByAdmin(p.PasswordHash(), person.ID(awID(7001)), testNow.Add(time.Hour), testNow.Add(-time.Minute))
			}); err != nil {
				t.Fatal(err)
			}
			w.memberElsewhere(t, existing.ID(), membership.StatusActive)
			before := w.got(t, existing.ID())
			before.PullEvents()
			fam := seedActiveFamily(t, w.families, existing.ID())

			res, err := w.create(t).Handle(t.Context(), joinCmd(t, "elsewhere@example.test", actor(w)))
			if err != nil {
				t.Fatalf("join: %v", err)
			}
			if !res.PersonExisted || res.PersonID != existing.ID() {
				t.Fatalf("result %+v, want the existing person, PersonExisted", res)
			}
			got := w.got(t, existing.ID())
			if got.PasswordHash() != before.PasswordHash() || !got.SecurityStamp().Equal(before.SecurityStamp()) ||
				!got.TemporaryPasswordExpiresAt().Equal(before.TemporaryPasswordExpiresAt()) || got.MustChangePassword() != before.MustChangePassword() {
				t.Fatal("the credential of a person active elsewhere changed")
			}
			for _, e := range got.PullEvents() {
				if _, ok := e.(person.InitialPasswordIssuedEvent); ok {
					t.Fatal("an initial password was issued to a person active elsewhere")
				}
			}
			if f, _ := w.families.GetByID(t.Context(), fam); f == nil || f.IsRevoked() {
				t.Fatal("the sessions of a person active elsewhere ended")
			}
			if m, err := w.members.GetByID(t.Context(), awTenant, res.MembershipID); err != nil || m.Status() != membership.StatusActive {
				t.Fatalf("the new membership: %v, want Active", err)
			}
		})
	}
}

// ADR 0078 unchanged for a person current nowhere: a membership elsewhere they have left does not
// let them keep a credential; the joining company's initial password replaces theirs.
func TestCreateUser_PersonActiveNowhereGetsTheInitialPassword(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	existing := w.returning(t, "nowhere@example.test")
	w.memberElsewhere(t, existing.ID(), membership.StatusLeft)
	before := w.got(t, existing.ID()).SecurityStamp()
	fam := seedActiveFamily(t, w.families, existing.ID())

	cmd := joinCmd(t, "nowhere@example.test", w.admin)
	res, err := w.create(t).WithTemporaryPasswordTTL(2*time.Hour).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if res.PersonExisted || res.PersonID != existing.ID() {
		t.Fatalf("result %+v, want the existing person, not PersonExisted (the typed password applies)", res)
	}
	wantInitialPassword(t, w.got(t, existing.ID()), before, cmd.Password, 2*time.Hour, w.families, fam, awTenant, res.MembershipID, w.adminPerson)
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
// again and joins the person the other created, who is Active there now: their credential is the
// winner's (no second initial password).
func TestCreateUser_LosingTheRaceForANewAddressJoinsTheWinner(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	rival := newPersonWithEmail(t, "racing@example.test", "Racing", "Member")
	rival.PullEvents()
	persons := &racingPersons{FakeRepository: w.persons, rival: rival, before: func() { w.memberElsewhere(t, rival.ID(), membership.StatusActive) }}

	res, err := w.handler(t, persons, w.members).Handle(t.Context(), joinCmd(t, "racing@example.test", w.admin))
	if err != nil {
		t.Fatalf("the losing join: %v", err)
	}
	if !res.PersonExisted || res.PersonID != rival.ID() {
		t.Fatalf("result %+v, want the winner's person, PersonExisted", res)
	}
	if got := w.got(t, rival.ID()); got.PasswordHash() != rival.PasswordHash() {
		t.Fatal("the losing join replaced the winner's credential")
	}
}

// Re-review 2 OOS-A: a person who already has a membership in the company (an inactive one: the
// way back is a reactivation) is refused with a typed conflict, never a server error, and keeps
// their credential.
func TestCreateUser_AFormerMemberOfTheCompanyIsToldToReactivate(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	existing := w.returning(t, "former@example.test")
	before := existing.PasswordHash()
	former := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(9401)), PersonID: existing.ID(), TenantID: awTenant,
		Status: membership.StatusInactive, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), former); err != nil {
		t.Fatal(err)
	}
	if _, err := w.create(t).Handle(t.Context(), joinCmd(t, "former@example.test", w.admin)); !errors.Is(err, command.ErrUserAlreadyMember) {
		t.Fatalf("a former member: %v, want ErrUserAlreadyMember", err)
	}
	if got := w.got(t, existing.ID()); got.PasswordHash() != before || got.MustChangePassword() {
		t.Fatal("the refused add changed the former member's credential")
	}
}

// Re-review 2 OOS-C: adding members is budgeted per acting person (each add can answer
// person_existed or user_already_member), spent once the caller may add members and
// before any address is looked up or password hashed: over it, 429 and nothing is created. A
// caller who may not add members spends nothing.
func TestCreateUser_BudgetPerActingPerson(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	limiter := &budget{allow: 1}
	h := w.handlerWithin(t, w.persons, w.members, limiter)
	if _, err := h.Handle(t.Context(), joinCmd(t, "first@example.test", w.admin)); err != nil {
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
	noPerm, err := authority.NewActor(authority.ActorInput{MembershipID: membership.ID(awID(9305)), TenantID: awTenant, Rank: &r, OperatorPersonID: person.ID(awID(9306))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Handle(t.Context(), joinCmd(t, "third@example.test", noPerm)); err == nil || len(limiter.keys) != 2 {
		t.Fatalf("a caller who may not add members: %v, spent %d", err, len(limiter.keys)-2)
	}
}

// ----- registration --------------------------------------------------------------

// RR2-M6: the new owner's initial password lives the temporary-password lifetime.
func TestRegisterTenant_NewOwnersInitialPasswordLivesTheLifetime(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	out, err := b2NewRegisterHandler(deps).WithTemporaryPasswordTTL(5*time.Hour).Handle(t.Context(), b2RegisterCmd(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := deps.persons.GetByID(t.Context(), out.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.MustChangePassword() || !got.TemporaryPasswordExpiresAt().Equal(testNow.Add(5*time.Hour)) {
		t.Fatalf("must change %v, expires %v, want true and now + 5h", got.MustChangePassword(), got.TemporaryPasswordExpiresAt())
	}
}

// RR2-M3: the registration handler is never built without the refresh families.
func TestNewRegisterTenantHandler_RequiresTheFamilies(t *testing.T) {
	t.Parallel()
	d := b2NewRegisterDeps()
	defer func() {
		if recover() == nil {
			t.Fatal("a registration handler was built without the refresh families")
		}
	}()
	_ = command.NewRegisterTenantHandler(d.uow, d.tenants, d.persons, d.memberships, d.roles, nil, func() time.Time { return testNow }, // arch-test:ignore-err - constructor panics, return unused
		func() tenant.ID { return tenant.ID(awID(9501)) }, func() person.ID { return person.ID(awID(9502)) }, func() membership.ID { return membership.ID(awID(9503)) })
}

// RR2-M2: the operator who registers a company whose owner is a returning person is named on
// the audit event of the replaced credential.
func TestRegisterTenant_ReturningOwnersPasswordNamesTheOperator(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	cmd.IssuedBy = person.ID(awID(9504))
	existing := b2PrebuiltPerson(t, cmd.AdminEmail, person.ID(awID(9505)))
	existing.PullEvents()
	before := existing.SecurityStamp()
	if err := deps.persons.Add(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	families := refreshtokentest.NewFakeRepository()
	fam := seedActiveFamily(t, families, existing.ID())
	deps.families = families
	out, err := b2NewRegisterHandler(deps).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	got, err := deps.persons.GetByID(t.Context(), existing.ID())
	if err != nil {
		t.Fatal(err)
	}
	wantInitialPassword(t, got, before, cmd.AdminPassword, command.DefaultTemporaryPasswordTTL, families, fam, out.TenantID, out.MembershipID, cmd.IssuedBy)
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

// Owner decision 2026-12-08 (review C1(a)): a person switched off in another company is still with
// it; joining them keeps the login they share with it (PersonExisted, the typed password ignored).
// Adding them is never blocked (owner decision 1): it is that company's job to mark them as left.
func TestCreateUser_PersonSwitchedOffElsewhereKeepsTheirPassword(t *testing.T) {
	t.Parallel()
	w := newJoinWorld(t)
	existing := w.returning(t, "switched-off@example.test")
	w.memberElsewhere(t, existing.ID(), membership.StatusInactive)
	before := w.got(t, existing.ID())

	res, err := w.create(t).Handle(t.Context(), joinCmd(t, "switched-off@example.test", w.admin))
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if !res.PersonExisted || res.PersonID != existing.ID() {
		t.Fatalf("result %+v, want the existing person, PersonExisted", res)
	}
	if got := w.got(t, existing.ID()); got.PasswordHash() != before.PasswordHash() || !got.SecurityStamp().Equal(before.SecurityStamp()) {
		t.Fatal("the login of a person switched off in another company changed")
	}
}

// Owner decision 2026-12-08: a LeadKart staff email (a current member of the platform tenant,
// switched off there or not) is never attached to a company: POST /users answers ErrStaffEmail
// and writes nothing. LeadKart's own tenant adds its staff as ever.
func TestCreateUser_LeadKartStaffIsNeverAttached(t *testing.T) {
	t.Parallel()
	platform := tenant.ID(awID(9000))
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
			if err := w.members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(w.next)), PersonID: staffer.ID(),
				TenantID: platform, Status: status, JoinedAt: testNow})); err != nil {
				t.Fatal(err)
			}
			before := w.got(t, staffer.ID())

			if _, err := w.create(t).Handle(t.Context(), joinCmd(t, "staffer@example.test", admin)); !errors.Is(err, command.ErrStaffEmail) {
				t.Fatalf("join a staff email: %v, want ErrStaffEmail", err)
			}
			all, err := w.members.ListAllForPerson(t.Context(), staffer.ID())
			if err != nil || len(all) != 1 {
				t.Fatalf("the staff person's memberships: %d (%v), want only the platform one", len(all), err)
			}
			if got := w.got(t, staffer.ID()); got.PasswordHash() != before.PasswordHash() {
				t.Fatal("the refused join changed the staff login")
			}
		})
	}
}
