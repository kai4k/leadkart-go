package command_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// Bulk activation (ADR 0079): switched-off members come back, each with a fresh temporary password
// on the membership's login (ADR 0079 amendment: a login is (company, email); supersedes
// pre-flight F7's "a person Active in another company keeps their login"). One call takes at most
// command.ActivationBatchMax members.

func (w *credWorld) activator() command.ActivateUsersHandler {
	return w.activatorWithin(unlimitedAttempts{})
}

func (w *credWorld) activatorWithin(attempts command.AttemptLimiter) command.ActivateUsersHandler {
	return command.NewActivateUsersHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, testNewStamp, w.families, tenanttest.NewFakeRepository(), attempts, awClock)
}

// adminActing is an Active Administrator of the world and their actor.
func (w *credWorld) adminActing(t *testing.T) authority.Actor {
	t.Helper()
	admin := w.member(t, w.admin)
	personFor(t, w.persons, admin.PersonID())
	return w.adminOf(t, admin)
}

// switchedOff is a switched-off Sales Executive whose person is seeded by person (nil: the
// world's default person, holding a password of their own).
func (w *credWorld) switchedOff(t *testing.T, seed func(id person.ID) *person.Person) *membership.Membership {
	t.Helper()
	return w.inStatus(t, membership.StatusInactive, seed, w.exec)
}

func (w *credWorld) inStatus(t *testing.T, s membership.Status, seed func(id person.ID) *person.Person, roles ...*role.Role) *membership.Membership {
	t.Helper()
	m := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs(roles), Status: s})
	if seed == nil {
		personFor(t, w.persons, m.PersonID())
		return m
	}
	if err := w.persons.Add(t.Context(), seed(m.PersonID())); err != nil {
		t.Fatal(err)
	}
	return m
}

// named is a person called first last at addr.
func named(t *testing.T, first, last, addr string) func(id person.ID) *person.Person {
	t.Helper()
	return func(id person.ID) *person.Person {
		p, err := person.New(id, mustAddr(t, addr), first, last, testNow.Add(-48*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
}

func activate(t *testing.T, h command.ActivateUsersHandler, a authority.Actor, ids ...memberid.ID) command.ActivateUsersResult {
	t.Helper()
	res, err := h.Handle(t.Context(), command.ActivateUsersCommand{TenantID: awTenant, MembershipIDs: ids, Actor: a})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func activateAll(t *testing.T, h command.ActivateUsersHandler, a authority.Actor) command.ActivateUsersResult {
	t.Helper()
	res, err := h.Handle(t.Context(), command.ActivateUsersCommand{TenantID: awTenant, AllInactive: true, Actor: a})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (w *credWorld) statusOf(t *testing.T, id memberid.ID) membership.Status {
	t.Helper()
	m, err := w.members.GetByID(t.Context(), awTenant, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.Status()
}

func activatedIDs(res command.ActivateUsersResult) []memberid.ID {
	out := make([]memberid.ID, 0, len(res.Activated))
	for _, a := range res.Activated {
		out = append(out, a.MembershipID)
	}
	return out
}

// Every activated member gets a new temporary password on the company's login, whatever it held:
// their own password, an expired temporary one, or no login at all (an imported member, plan
// 2026-12-07); their session in the company ends with the old credential.
func TestActivateUsers_IssuesEachMemberATemporaryPassword(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	own := w.switchedOff(t, nil)
	w.withPassword(t, own)
	expired := w.switchedOff(t, nil)
	seedTemporaryPassword(t, w.logins, expired, "Expired-Temp-Passw0rd", testNow.Add(-time.Hour))
	none := w.switchedOff(t, func(id person.ID) *person.Person {
		p, err := person.NewAwaitingActivation(id, mustAddr(t, faketest.New(t).Email("awaiting")), "No", "Credential", testNow)
		if err != nil {
			t.Fatal(err)
		}
		return p
	})
	fams := map[memberid.ID]refreshtoken.FamilyID{}
	for _, m := range []*membership.Membership{own, expired, none} {
		fams[m.ID()] = seedFamilyIn(t, w.families, m.PersonID(), awTenant)
	}

	res := activate(t, w.activator().WithTemporaryPasswordTTL(2*time.Hour), admin, own.ID(), expired.ID(), none.ID())
	if len(res.Activated) != 3 || len(res.Skipped) != 0 {
		t.Fatalf("activated %d, skipped %v, want 3 and none", len(res.Activated), res.Skipped)
	}
	for _, a := range res.Activated {
		if a.TemporaryPassword == "" {
			t.Fatalf("%s: no temporary password", a.MembershipID)
		}
		wantInitialPassword(t, w.logins, a.MembershipID, a.TemporaryPassword, 2*time.Hour, w.families, fams[a.MembershipID], admin.OperatorPersonID())
		if s := w.statusOf(t, a.MembershipID); s != membership.StatusActive {
			t.Fatalf("%s: status %s, want active", a.MembershipID, s)
		}
	}
}

// ADR 0079 amendment, goal 9 (the takeover chain is closed; supersedes owner decision 2026-12-08
// C1(a)): company Y imports P (no login), company X adds P with a password X's admin types, then
// Y activates P. Y's membership gets Y's own temporary password; X's password never signs in to Y,
// Y's temporary password never to X, and X's login and session are untouched.
func TestActivateUsers_TheTakeoverChainIsClosed(t *testing.T) {
	t.Parallel()
	const xPassword = "X-Typed-Passw0rd"
	w := newCredWorld(t)
	admin := w.adminActing(t)
	inY := w.switchedOff(t, func(id person.ID) *person.Person {
		p, err := person.NewAwaitingActivation(id, mustAddr(t, faketest.New(t).Email("imported")), "Imported", "Member", testNow)
		if err != nil {
			t.Fatal(err)
		}
		return p
	})
	inX := w.elsewhere(t, inY, membership.StatusActive)
	seedPassword(t, w.logins, inX, xPassword)
	xBefore := w.loginOf(t, inX.ID())
	xFamily := seedFamilyIn(t, w.families, inY.PersonID(), inX.TenantID())

	res := activate(t, w.activator(), admin, inY.ID())
	if len(res.Activated) != 1 || res.Activated[0].TemporaryPassword == "" {
		t.Fatalf("activated %+v, want Y's own temporary password", res.Activated)
	}
	temp := res.Activated[0].TemporaryPassword
	if !w.signsIn(t, inY.ID(), temp) || w.signsIn(t, inY.ID(), xPassword) {
		t.Fatal("Y's login does not hold only Y's temporary password")
	}
	if w.signsIn(t, inX.ID(), temp) || w.loginOf(t, inX.ID()) != xBefore {
		t.Fatal("the activation in Y changed X's login")
	}
	if f, _ := w.families.GetByID(t.Context(), xFamily); f == nil || f.IsRevoked() {
		t.Fatal("the activation in Y ended the session in X")
	}
}

// Pre-flight F3: the answer names each activated member, so the result list and file need no roster.
func TestActivateUsers_NamesEachActivatedMember(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	priya := w.switchedOff(t, named(t, "Priya", "Sharma", "priya@authz.test"))
	ravi := w.switchedOff(t, named(t, "Ravi", "Kumar", "ravi@authz.test"))

	res := activate(t, w.activator(), admin, priya.ID(), ravi.ID())
	want := map[memberid.ID][2]string{priya.ID(): {"Priya Sharma", "priya@authz.test"}, ravi.ID(): {"Ravi Kumar", "ravi@authz.test"}}
	if len(res.Activated) != 2 {
		t.Fatalf("activated %d, want 2", len(res.Activated))
	}
	for _, a := range res.Activated {
		if got := [2]string{a.DisplayName, a.Email}; got != want[a.MembershipID] {
			t.Errorf("%s: named %v, want %v", a.MembershipID, got, want[a.MembershipID])
		}
	}
}

// Review Focus 3: "activate all" over more members than one call takes pages by the cap, and
// remaining counts down to zero.
func TestActivateUsers_AllInactive_PagesByCap(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	var all []memberid.ID
	for range 120 {
		all = append(all, w.switchedOff(t, nil).ID())
	}
	h := w.activator()
	var seen []memberid.ID
	for i, want := range []struct{ activated, remaining int }{{50, 70}, {50, 20}, {20, 0}} {
		res := activateAll(t, h, admin)
		if len(res.Activated) != want.activated || res.Remaining != want.remaining || res.NotAllowed != 0 {
			t.Fatalf("call %d: activated %d, remaining %d, not allowed %d, want %d, %d, 0", i+1, len(res.Activated), res.Remaining, res.NotAllowed, want.activated, want.remaining)
		}
		seen = append(seen, activatedIDs(res)...)
	}
	slices.Sort(seen)
	if !slices.Equal(slices.Compact(seen), all) {
		t.Fatal("the three calls did not activate every switched-off member exactly once")
	}
	if res := activateAll(t, h, admin); len(res.Activated) != 0 || res.Remaining != 0 {
		t.Fatalf("a fourth call: %+v, want nothing", res)
	}
}

// Review T4-6 M6a: "activate all" reads the switched-off members 500 at a time; with more than
// two pages of them, every page is read (remaining counts them all) and the oldest 50 go first.
func TestActivateUsers_AllInactive_ReadsEveryListPage(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	const switchedOff = 1020 // two full pages of 500, then 20
	all := make([]memberid.ID, 0, switchedOff)
	for range switchedOff {
		all = append(all, w.switchedOff(t, nil).ID())
	}
	slices.Sort(all) // they all joined at testNow: oldest first is id order

	res := activateAll(t, w.activator(), admin)
	if res.Remaining != switchedOff-50 || res.NotAllowed != 0 {
		t.Fatalf("remaining %d, not allowed %d, want %d and 0 (every page read)", res.Remaining, res.NotAllowed, switchedOff-50)
	}
	got := activatedIDs(res)
	slices.Sort(got)
	if !slices.Equal(got, all[:50]) {
		t.Fatalf("activated %v, want the 50 oldest %v", got, all[:50])
	}
}

// A named member the caller may not activate is skipped with why, and nothing is written for them.
func TestActivateUsers_SkipsWhatItMayNot(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	active := w.inStatus(t, membership.StatusActive, nil, w.exec)
	left := w.inStatus(t, membership.StatusLeft, nil, w.exec)
	owner := w.inStatus(t, membership.StatusInactive, nil, w.owner)
	ok := w.switchedOff(t, nil)
	unknown := memberid.ID(awID(4444))

	res := activate(t, w.activator(), admin, active.ID(), left.ID(), owner.ID(), ok.ID(), unknown)
	want := []command.SkippedUser{
		{MembershipID: active.ID(), Code: command.SkipNotInactive},
		{MembershipID: left.ID(), Code: command.SkipLeft},
		{MembershipID: owner.ID(), Code: command.SkipInsufficientRank},
		{MembershipID: unknown, Code: command.SkipNotFound},
	}
	slices.SortFunc(res.Skipped, func(a, b command.SkippedUser) int {
		return strings.Compare(string(a.MembershipID), string(b.MembershipID))
	})
	slices.SortFunc(want, func(a, b command.SkippedUser) int {
		return strings.Compare(string(a.MembershipID), string(b.MembershipID))
	})
	codes := make([]command.SkippedUser, 0, len(res.Skipped))
	for _, s := range res.Skipped {
		codes = append(codes, command.SkippedUser{MembershipID: s.MembershipID, Code: s.Code})
	}
	if !slices.Equal(codes, want) {
		t.Fatalf("skipped %v, want %v", res.Skipped, want)
	}
	if got := activatedIDs(res); !slices.Equal(got, []memberid.ID{ok.ID()}) {
		t.Fatalf("activated %v, want only %s", got, ok.ID())
	}
	if w.statusOf(t, left.ID()) != membership.StatusLeft || w.statusOf(t, owner.ID()) != membership.StatusInactive {
		t.Fatal("a skipped member was written")
	}
	if w.loginOf(t, owner.ID()).mustChange {
		t.Fatal("a skipped member's password was replaced")
	}
}

// "Activate all" never activates a member the caller may not: they are counted, not remaining, so
// the web's loop ends.
func TestActivateUsers_AllInactive_NotAllowedCounted(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	owner := w.inStatus(t, membership.StatusInactive, nil, w.owner)
	a := w.switchedOff(t, nil)
	b := w.switchedOff(t, nil)

	res := activateAll(t, w.activator(), admin)
	if res.NotAllowed != 1 || res.Remaining != 0 || len(res.Skipped) != 0 {
		t.Fatalf("not allowed %d, remaining %d, skipped %v, want 1, 0, none", res.NotAllowed, res.Remaining, res.Skipped)
	}
	if got := activatedIDs(res); !slices.Equal(got, []memberid.ID{a.ID(), b.ID()}) {
		t.Fatalf("activated %v, want %s and %s", got, a.ID(), b.ID())
	}
	if w.statusOf(t, owner.ID()) != membership.StatusInactive {
		t.Fatal("the owner the caller may not activate was activated")
	}
}

// Never in an impersonation session, refused before an attempt is spent.
func TestActivateUsers_RefusedInImpersonation(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	personFor(t, w.persons, admin.PersonID())
	m := w.switchedOff(t, nil)
	r := authority.RankOwner.Int()
	impersonating, err := authority.NewActor(authority.ActorInput{MembershipID: admin.ID(), TenantID: awTenant, Rank: &r,
		EffectivePermissions: tenantAdminEffective(), IsImpersonation: true})
	if err != nil {
		t.Fatal(err)
	}
	limiter := &budget{allow: 100}
	for name, cmd := range map[string]command.ActivateUsersCommand{
		"named":        {TenantID: awTenant, MembershipIDs: []memberid.ID{m.ID()}, Actor: impersonating},
		"all inactive": {TenantID: awTenant, AllInactive: true, Actor: impersonating},
	} {
		if _, err := w.activatorWithin(limiter).Handle(t.Context(), cmd); !errors.Is(err, impersonationrefusal.Err) {
			t.Errorf("%s: %v, want ErrImpersonationNotAllowed", name, err)
		}
	}
	if len(limiter.keys) != 0 {
		t.Fatalf("a refused activation spent %d attempts", len(limiter.keys))
	}
	if w.statusOf(t, m.ID()) != membership.StatusInactive {
		t.Fatal("activated in an impersonation session")
	}
}

// One call is one attempt from the acting person's budget, however many members it activates; over
// the budget nothing is activated.
func TestActivateUsers_OneAttemptPerCall(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	var ids []memberid.ID
	for range command.ActivationBatchMax {
		ids = append(ids, w.switchedOff(t, nil).ID())
	}
	limiter := &budget{allow: 1}
	res := activate(t, w.activatorWithin(limiter), admin, ids...)
	if len(res.Activated) != command.ActivationBatchMax || len(limiter.keys) != 1 {
		t.Fatalf("activated %d with %d attempts, want %d with 1", len(res.Activated), len(limiter.keys), command.ActivationBatchMax)
	}
	extra := w.switchedOff(t, nil)
	_, err := w.activatorWithin(limiter).Handle(t.Context(), command.ActivateUsersCommand{TenantID: awTenant, MembershipIDs: []memberid.ID{extra.ID()}, Actor: admin})
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) || w.statusOf(t, extra.ID()) != membership.StatusInactive {
		t.Fatalf("over the budget: %v, status %s, want signin.TooManyAttemptsError and inactive", err, w.statusOf(t, extra.ID()))
	}
}

// The request names 1..50 distinct members or all inactive ones, never both, never neither.
func TestActivateUsers_RequestShape(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	m := w.switchedOff(t, nil)
	tooMany := make([]memberid.ID, command.ActivationBatchMax+1)
	for i := range tooMany {
		tooMany[i] = memberid.ID(awID(6000 + i))
	}
	limiter := &budget{allow: 100}
	for name, cmd := range map[string]command.ActivateUsersCommand{
		"neither":    {TenantID: awTenant, Actor: admin},
		"both":       {TenantID: awTenant, MembershipIDs: []memberid.ID{m.ID()}, AllInactive: true, Actor: admin},
		"51 ids":     {TenantID: awTenant, MembershipIDs: tooMany, Actor: admin},
		"a repeated": {TenantID: awTenant, MembershipIDs: []memberid.ID{m.ID(), m.ID()}, Actor: admin},
	} {
		if _, err := w.activatorWithin(limiter).Handle(t.Context(), cmd); !errors.Is(err, command.ErrActivationRequestInvalid) {
			t.Errorf("%s: %v, want ErrActivationRequestInvalid", name, err)
		}
	}
	if len(limiter.keys) != 0 {
		t.Fatalf("a malformed request spent %d attempts", len(limiter.keys))
	}
}

// All or nothing: a failing write on the third member rolls the whole call back, and no password
// is answered.
func TestActivateUsers_RollsBackOnFailure(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	ms := []*membership.Membership{w.switchedOff(t, nil), w.switchedOff(t, nil), w.switchedOff(t, nil)}
	before := map[memberid.ID]loginState{}
	for _, m := range ms {
		w.withPassword(t, m)
		before[m.ID()] = w.loginOf(t, m.ID())
	}
	journal := &txJournal{}
	logins := failingLogins{journalLogins: journalLogins{FakeRepository: w.logins, j: journal}, fail: ms[2].ID()}
	h := command.NewActivateUsersHandler(journalUoW{journal}, w.lock, journalMembers{FakeRepository: w.members, j: journal}, w.roles, w.personsRepo(), logins, testNewStamp,
		w.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)

	res, err := h.Handle(t.Context(), command.ActivateUsersCommand{TenantID: awTenant, MembershipIDs: []memberid.ID{ms[0].ID(), ms[1].ID(), ms[2].ID()}, Actor: admin})
	if !errors.Is(err, errLoginWrite) {
		t.Fatalf("err %v, want the failing write", err)
	}
	if len(res.Activated) != 0 {
		t.Fatalf("a failed call answered %d passwords", len(res.Activated))
	}
	if journal.txs != 1 {
		t.Fatalf("%d transactions, want one for the whole call", journal.txs)
	}
	for _, m := range ms {
		if s := w.statusOf(t, m.ID()); s != membership.StatusInactive {
			t.Errorf("%s: status %s after the rollback, want inactive", m.ID(), s)
		}
		if w.loginOf(t, m.ID()) != before[m.ID()] {
			t.Errorf("%s: the password was replaced after the rollback", m.ID())
		}
	}
}

// A member who changed between the check and the transaction is skipped as changed and not
// touched: here another writer activated them after the check.
func TestActivateUsers_ChangedSinceTheCheckIsSkipped(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	m := w.switchedOff(t, nil)
	ok := w.switchedOff(t, nil)
	members := &activatedUnder{FakeRepository: w.members, target: m.ID()}
	h := command.NewActivateUsersHandler(fakeUoW{}, w.lock, members, w.roles, w.personsRepo(), w.logins, testNewStamp, w.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)

	res := activate(t, h, admin, m.ID(), ok.ID())
	if len(res.Skipped) != 1 || res.Skipped[0].MembershipID != m.ID() || res.Skipped[0].Code != command.SkipChanged {
		t.Fatalf("skipped %v, want %s changed", res.Skipped, m.ID())
	}
	if got := activatedIDs(res); !slices.Equal(got, []memberid.ID{ok.ID()}) {
		t.Fatalf("activated %v, want only %s", got, ok.ID())
	}
	if w.loginOf(t, m.ID()).mustChange {
		t.Fatal("a changed member was given a password")
	}
}

// activatedUnder activates target (another writer, committed) just before the activation's
// transaction writes it.
type activatedUnder struct {
	*membershiptest.FakeRepository
	target memberid.ID
	done   bool
}

func (a *activatedUnder) UpdateByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID, fn func(*membership.Membership) (bool, error)) error {
	if id == a.target && !a.done {
		a.done = true
		if err := a.FakeRepository.UpdateByID(ctx, tenantID, id, func(m *membership.Membership) (bool, error) {
			return true, m.Activate("", testNow)
		}); err != nil {
			return err
		}
	}
	return a.FakeRepository.UpdateByID(ctx, tenantID, id, fn)
}

// ----- a transaction over the fakes ----------------------------------------

var errLoginWrite = errors.New("login write failed")

// txJournal is the transaction double of the rollback test: every membership and login row a write
// touches inside the outermost transaction is put back when it fails, as Postgres rolls it back.
type txJournal struct {
	depth, txs int
	undo       []func()
}

func (j *txJournal) record(undo func()) {
	if j.depth > 0 {
		j.undo = append(j.undo, undo)
	}
}

type journalUoW struct{ j *txJournal }

func (u journalUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	u.j.depth++
	outer := u.j.depth == 1
	if outer {
		u.j.txs++
		u.j.undo = nil
	}
	err := fn(ctx)
	u.j.depth--
	if outer && err != nil {
		for _, undo := range slices.Backward(u.j.undo) {
			undo()
		}
	}
	return err
}

type journalMembers struct {
	*membershiptest.FakeRepository
	j *txJournal
}

func (r journalMembers) UpdateByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID, fn func(*membership.Membership) (bool, error)) error {
	return r.FakeRepository.UpdateByID(ctx, tenantID, id, func(m *membership.Membership) (bool, error) {
		before := *m
		r.j.record(func() {
			_ = r.FakeRepository.UpdateByID(ctx, tenantID, id, func(m *membership.Membership) (bool, error) { // arch-test:ignore-err - restoring a fake row
				*m = before
				return true, nil
			})
		})
		return fn(m)
	})
}

// journalLogins puts a login a write touches back when the transaction fails.
type journalLogins struct {
	*logintest.FakeRepository
	j *txJournal
}

func (r journalLogins) UpdateByID(ctx context.Context, owner login.Owner, fn func(*login.Login) (bool, error)) error {
	if prior, err := r.GetByID(ctx, owner.MembershipID); err == nil {
		r.j.record(func() { r.Seed(prior) })
	}
	return r.FakeRepository.UpdateByID(ctx, owner, fn)
}

// failingLogins fails every write that changes the login of membership fail.
type failingLogins struct {
	journalLogins
	fail memberid.ID
}

func (r failingLogins) UpdateByID(ctx context.Context, owner login.Owner, fn func(*login.Login) (bool, error)) error {
	return r.journalLogins.UpdateByID(ctx, owner, func(l *login.Login) (bool, error) {
		ok, err := fn(l)
		if ok && err == nil && owner.MembershipID == r.fail {
			return false, errLoginWrite
		}
		return ok, err
	})
}

// Review M5 (pre-flight F3 for skipped members): the answer names each skipped member it found, so
// "Activate all" never shows a member no loaded page held as a raw id. A named id the company does
// not have stays unnamed.
func TestActivateUsers_NamesEachSkippedMember(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	active := w.inStatus(t, membership.StatusActive, named(t, "Asha", "Rao", "asha@skipped.test"), w.exec)
	left := w.inStatus(t, membership.StatusLeft, named(t, "Ravi", "Iyer", "ravi@skipped.test"), w.exec)
	unknown := memberid.ID(awID(4445))

	res := activate(t, w.activator(), admin, active.ID(), left.ID(), unknown)
	got := map[memberid.ID]command.SkippedUser{}
	for _, s := range res.Skipped {
		got[s.MembershipID] = s
	}
	if s := got[active.ID()]; s.DisplayName != "Asha Rao" || s.Email != "asha@skipped.test" {
		t.Fatalf("skipped active member %+v, want named", s)
	}
	if s := got[left.ID()]; s.DisplayName != "Ravi Iyer" || s.Email != "ravi@skipped.test" {
		t.Fatalf("skipped leaver %+v, want named", s)
	}
	if s := got[unknown]; s.Code != command.SkipNotFound || s.DisplayName != "" || s.Email != "" {
		t.Fatalf("unknown id %+v, want not_found and unnamed", s)
	}
}
