package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// personFor seeds the person behind a membership of the world.
func personFor(t *testing.T, repo *persontest.FakeRepository, id person.ID) *person.Person {
	t.Helper()
	p, err := anyPersons{}.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("person: %v", err)
	}
	if err := repo.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	return p
}

func TestPersonChangeGuard_LastOwnerCannotBeSuspended(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	persons := persontest.NewFakeRepository()
	owner1 := w.member(t, w.owner)
	p1 := personFor(t, persons, owner1.PersonID())
	guard := command.NewPersonChangeGuard(fakeUoW{}, w.lock, w.members, w.roles, persons, logintest.NewFakeRepository(), testNewStamp, awClock)
	suspend := command.NewGlobalSuspendPersonHandler(guard, persons, awClock)

	if err := suspend.Handle(t.Context(), command.GlobalSuspendPersonCommand{PersonID: p1.ID(), Reason: "compliance hold"}); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("suspend the only owner: %v, want ErrLastOwnerProtected", err)
	}
	if p1.IsGloballySuspended() {
		t.Fatal("a refused person-level change was applied")
	}
	if w.lock.calls == 0 {
		t.Fatal("the tenant authority lock was not taken")
	}
}

func TestPersonChangeGuard_SecondOwnerAndNoMembershipsAllowTheChange(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	persons := persontest.NewFakeRepository()
	owner1 := w.member(t, w.owner)
	owner2 := w.member(t, w.owner)
	p1 := personFor(t, persons, owner1.PersonID())
	personFor(t, persons, owner2.PersonID())
	guard := command.NewPersonChangeGuard(fakeUoW{}, w.lock, w.members, w.roles, persons, logintest.NewFakeRepository(), testNewStamp, awClock)
	suspend := command.NewGlobalSuspendPersonHandler(guard, persons, awClock)
	if err := suspend.Handle(t.Context(), command.GlobalSuspendPersonCommand{PersonID: p1.ID(), Reason: "compliance hold"}); err != nil {
		t.Fatalf("suspend with a second active owner: %v", err)
	}
	if !p1.IsGloballySuspended() {
		t.Fatal("change not applied")
	}
	// the other owner is now the last one: its person cannot be suspended too
	p2, _ := persons.GetByID(t.Context(), owner2.PersonID())
	if err := suspend.Handle(t.Context(), command.GlobalSuspendPersonCommand{PersonID: p2.ID(), Reason: "compliance hold"}); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("suspend the remaining owner: %v, want ErrLastOwnerProtected", err)
	}
	// a person with no membership at all is simply changed
	lone := personFor(t, persons, person.ID(awID(7777)))
	if err := suspend.Handle(t.Context(), command.GlobalSuspendPersonCommand{PersonID: lone.ID(), Reason: "compliance hold"}); err != nil {
		t.Fatalf("person without memberships: %v", err)
	}
	// a zero guard must never skip the check
	var zero command.PersonChangeGuard
	if err := zero.Run(t.Context(), lone.ID(), func(context.Context) error { return nil }); err == nil {
		t.Fatal("zero guard ran the change")
	}
}

// scriptedMemberships answers ListAllForPerson from a script (the last entry
// repeats), simulating memberships that change between the guard's reads.
type scriptedMemberships struct {
	membership.Repository
	lists [][]*membership.Membership
	calls int
	// ownConnectionInsideTx counts ListAllForPerson calls made INSIDE the guard's
	// transaction: that read opens a connection of its own, which the guard must
	// never do while it holds the tenant authority lock and the person row.
	ownConnectionInsideTx int
	// onTxReadOutsideTx counts on-transaction reads made with no transaction.
	onTxReadOutsideTx int
}

func (s *scriptedMemberships) ListAllForPerson(ctx context.Context, _ person.ID) ([]*membership.Membership, error) {
	if inGuardTx(ctx) {
		s.ownConnectionInsideTx++
	}
	return s.next(), nil
}

// ListCurrentRefsForPersonInTx is the same script read on the caller's
// transaction (the next entry, current memberships only).
func (s *scriptedMemberships) ListCurrentRefsForPersonInTx(ctx context.Context, _ person.ID) ([]membership.Ref, error) {
	if !inGuardTx(ctx) {
		s.onTxReadOutsideTx++
	}
	var out []membership.Ref
	for _, m := range s.next() {
		if m.Status().IsCurrent() {
			out = append(out, membership.RefOf(m))
		}
	}
	return out, nil
}

func (s *scriptedMemberships) next() []*membership.Membership {
	i := min(s.calls, len(s.lists)-1)
	s.calls++
	return s.lists[i]
}

// guardTxKey marks a context as being inside the guard's unit of work.
type guardTxKey struct{}

func inGuardTx(ctx context.Context) bool { return ctx.Value(guardTxKey{}) != nil }

// markingUoW runs fn with a context that says "inside a transaction", so a
// double can tell a read made under the guard's locks from one made before them.
type markingUoW struct{}

func (markingUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(context.WithValue(ctx, guardTxKey{}, true))
}

// The guard takes the person row, re-reads the memberships inside the change
// transaction, and starts over when their active set is not the one it checked.
func TestPersonChangeGuard_RestartsWhenTheActiveSetChangedAndNeverAppliesOnAStaleCheck(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	persons := persontest.NewFakeRepository()
	m := w.member(t, w.exec) // an active, non-owner membership: passes the last-owner check
	p := personFor(t, persons, m.PersonID())
	other := w.member(t, w.exec) // stands for the person's membership somewhere else
	personFor(t, persons, other.PersonID())
	for name, c := range map[string]struct {
		script       [][]*membership.Membership
		wantApplied  int
		wantErr      error
		wantListCall int
	}{
		"stable: checked once, re-read once, applied once": {[][]*membership.Membership{{m}}, 1, nil, 2},
		"one reactivation between the check and the change: the first attempt is dropped": {
			[][]*membership.Membership{{}, {m}, {m}, {m}}, 1, nil, 4},
		"another membership became the active one (same count, different member): the first attempt is dropped": {
			[][]*membership.Membership{{m}, {other}, {other}, {other}}, 1, nil, 4},
		"it never settles: nothing is applied": {
			[][]*membership.Membership{{}, {m}, {}, {m}, {}, {m}}, 0, command.ErrPersonMembershipsChanging, 6},
	} {
		repo := &scriptedMemberships{Repository: w.members, lists: c.script}
		guard := command.NewPersonChangeGuard(markingUoW{}, w.lock, repo, w.roles, persons, logintest.NewFakeRepository(), testNewStamp, awClock)
		applied := 0
		err := guard.Run(t.Context(), p.ID(), func(context.Context) error { applied++; return nil })
		if !errors.Is(err, c.wantErr) || (c.wantErr == nil && err != nil) {
			t.Errorf("%s: err = %v, want %v", name, err, c.wantErr)
		}
		if applied != c.wantApplied {
			t.Errorf("%s: change applied %d times, want %d", name, applied, c.wantApplied)
		}
		if repo.calls != c.wantListCall {
			t.Errorf("%s: memberships listed %d times, want %d", name, repo.calls, c.wantListCall)
		}
		// Under its locks the guard reads on its own transaction, every time: a
		// read that takes a second connection there stalls the pool (review I2).
		if repo.ownConnectionInsideTx != 0 {
			t.Errorf("%s: %d membership read(s) inside the guard's transaction asked for a connection of their own", name, repo.ownConnectionInsideTx)
		}
		if repo.onTxReadOutsideTx != 0 {
			t.Errorf("%s: %d on-transaction read(s) were made outside a transaction", name, repo.onTxReadOutsideTx)
		}
	}
}

// joinsAfterFirstList is the membership store in which the person joins another company right after
// the operator's first read of their companies.
type joinsAfterFirstList struct {
	membership.Repository
	join func()
	done *bool
}

func (j joinsAfterFirstList) ListAllForPerson(ctx context.Context, id person.ID) ([]*membership.Membership, error) {
	all, err := j.Repository.ListAllForPerson(ctx, id)
	if err == nil && !*j.done {
		*j.done = true
		j.join()
	}
	return all, err
}

// joiningRig is [newServerResetRig] with the store above, and the login of the company joined.
func joiningRig(t *testing.T) (serverResetRig, membership.Repository, func() (loginState, loginState)) {
	t.Helper()
	r := newServerResetRig(t)
	all, err := r.members.ListAllForPerson(t.Context(), r.who)
	if err != nil || len(all) != 1 {
		t.Fatalf("memberships: %d, %v", len(all), err)
	}
	var (
		joined *membership.Membership
		before loginState
	)
	store := joinsAfterFirstList{Repository: r.members, done: new(bool), join: func() {
		joined = r.elsewhere(t, all[0], membership.StatusActive)
		r.withPassword(t, joined)
		before = r.loginOf(t, joined.ID())
	}}
	return r, store, func() (loginState, loginState) {
		if joined == nil {
			t.Fatal("the person never joined")
		}
		return before, r.loginOf(t, joined.ID())
	}
}

func TestMfaReset_ACompanyJoinedMeanwhileIsReset(t *testing.T) {
	t.Parallel()
	r, store, joined := joiningRig(t)
	h := command.NewMfaResetHandler(r.guard, store, r.logins, r.families, r.factors, r.codes, r.events, awClock, testNewStamp)
	err := h.Handle(t.Context(), command.MfaResetCommand{PersonID: r.who, Reason: "lost phone, ticket 4412",
		Actor: staffActor(t, true, person.ID(awID(9010)))})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if before, after := joined(); after.stamp == before.stamp {
		t.Fatal("the joined company's login kept its stamp: its access tokens go on")
	}
}

func TestStaffEmailChange_ACompanyJoinedMeanwhileIsSignedOut(t *testing.T) {
	t.Parallel()
	r, store, joined := joiningRig(t)
	h := command.NewChangePersonEmailHandler(r.guard, store, r.personsRepo(), r.logins, testNewStamp, r.families, r.requestsRepo(), unlimitedAttempts{}, awClock)
	err := h.Handle(t.Context(), command.ChangePersonEmailCommand{PersonID: r.who,
		Email: mustAddr(t, "moved@example.test"), Actor: staffActor(t, true, person.ID(awID(9010)))})
	if err != nil {
		t.Fatalf("change: %v", err)
	}
	if before, after := joined(); after.stamp == before.stamp {
		t.Fatal("the joined company's login kept its stamp: its access tokens go on")
	}
}

// leftAfterFirstList is the membership store whose first read still holds a company the person has
// left by the time the guard reads them.
type leftAfterFirstList struct {
	membership.Repository
	left *membership.Membership
	done *bool
}

func (l leftAfterFirstList) ListAllForPerson(ctx context.Context, id person.ID) ([]*membership.Membership, error) {
	all, err := l.Repository.ListAllForPerson(ctx, id)
	if err == nil && !*l.done {
		*l.done = true
		all = append(all, l.left)
	}
	return all, err
}

func TestStaffEmailChange_TellsACompanyTheGuardHolds(t *testing.T) {
	t.Parallel()
	r := newServerResetRig(t)
	left := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(501)), PersonID: r.who,
		TenantID: "00000000-0000-0000-0000-000000000001", Status: membership.StatusActive, JoinedAt: testNow})
	store := leftAfterFirstList{Repository: r.members, left: left, done: new(bool)}
	h := command.NewChangePersonEmailHandler(r.guard, store, r.personsRepo(), r.logins, testNewStamp, r.families, r.requestsRepo(), unlimitedAttempts{}, awClock)
	err := h.Handle(t.Context(), command.ChangePersonEmailCommand{PersonID: r.who,
		Email: mustAddr(t, "moved@example.test"), Actor: staffActor(t, true, person.ID(awID(9010)))})
	if err != nil {
		t.Fatalf("change: %v", err)
	}
	p, err := r.persons.GetByID(t.Context(), r.who)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range p.PullEvents() {
		if changed, ok := e.(person.EmailChangedEvent); ok {
			if changed.NotifyTenantID == left.TenantID().String() {
				t.Fatal("the company the person left was told")
			}
			return
		}
	}
	t.Fatal("no EmailChangedEvent")
}

// The password was made for the companies first read: a reset of "every company" that would now
// miss one changes nothing and asks for a retry.
func TestStaffPasswordReset_ACompanyJoinedMeanwhileRefusesTheReset(t *testing.T) {
	t.Parallel()
	r, store, joined := joiningRig(t)
	h := command.NewPlatformResetPasswordHandler(r.guard, store, r.personsRepo(), r.logins, testNewStamp, r.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)
	_, err := h.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: r.who, Actor: staffActor(t, true, person.ID(awID(9010)))})
	if !errors.Is(err, command.ErrPersonMembershipsChanging) {
		t.Fatalf("reset: %v, want ErrPersonMembershipsChanging", err)
	}
	if before, after := joined(); after != before {
		t.Fatal("a refused reset changed a login")
	}
}

// heldLocks is a unit of work and the authority lock taken in it: a lock is released when the
// transaction that took it ends, as pg_advisory_xact_lock is.
type heldLocks struct{ held map[tenancy.ID]bool }

func (h *heldLocks) LockTenantAuthority(_ context.Context, id tenancy.ID) error {
	h.held[id] = true
	return nil
}

func (h *heldLocks) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	defer clear(h.held)
	return fn(ctx)
}

// Every guarded company's lock must be held until the change commits: released after its check, an
// owner of that company could remove the other owner before the suspension lands.
func TestPersonChangeGuard_HoldsEveryCompanysLockWhileItChanges(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	persons := persontest.NewFakeRepository()
	inA := w.member(t, w.exec)
	p := personFor(t, persons, inA.PersonID())
	other := tenancy.ID("44444444-4444-4444-4444-444444444444")
	inB := membership.UnmarshalFromDB(membership.Snapshot{
		ID: memberid.ID(awID(500)), PersonID: inA.PersonID(), TenantID: other,
		Status: membership.StatusActive, JoinedAt: testNow,
	})
	if err := w.members.Add(t.Context(), inB); err != nil {
		t.Fatalf("memberships.Add: %v", err)
	}
	locks := &heldLocks{held: map[tenancy.ID]bool{}}
	guard := command.NewPersonChangeGuard(locks, locks, w.members, w.roles, persons, logintest.NewFakeRepository(), testNewStamp, awClock)

	err := guard.Run(t.Context(), p.ID(), func(context.Context) error {
		if !locks.held[awTenant] || !locks.held[other] {
			t.Errorf("locks held at the change: %v, want both companies", locks.held)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
}
