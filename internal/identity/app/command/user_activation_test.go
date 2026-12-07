package command_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// Bulk activation (ADR 0079): switched-off members come back; a person Active nowhere gets a
// fresh temporary password (ADR 0078's add-member rule, pre-flight F7), a person Active in another
// company keeps their login. One call takes at most command.ActivationBatchMax members.

func (w *credWorld) activator() command.ActivateUsersHandler {
	return w.activatorWithin(unlimitedAttempts{})
}

func (w *credWorld) activatorWithin(attempts command.AttemptLimiter) command.ActivateUsersHandler {
	return command.NewActivateUsersHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.families, tenanttest.NewFakeRepository(), attempts, awClock)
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

// named is a person called first last at addr, holding a password of their own.
func named(t *testing.T, first, last, addr string) func(id person.ID) *person.Person {
	t.Helper()
	return func(id person.ID) *person.Person {
		hash, err := person.NewPasswordHash("$argon2id$v=19$m=65536,t=3,p=4$YWJjZGVmZ2g$ZS1zdHViLWhhc2gtdGVzdC1maXh0dXJlLW9ubHk")
		if err != nil {
			t.Fatal(err)
		}
		p, err := person.New(id, mustAddr(t, addr), first, last, hash, testNow.Add(-48*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
}

func activate(t *testing.T, h command.ActivateUsersHandler, a authority.Actor, ids ...membership.ID) command.ActivateUsersResult {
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

func (w *credWorld) statusOf(t *testing.T, id membership.ID) membership.Status {
	t.Helper()
	m, err := w.members.GetByID(t.Context(), awTenant, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.Status()
}

func activatedIDs(res command.ActivateUsersResult) []membership.ID {
	out := make([]membership.ID, 0, len(res.Activated))
	for _, a := range res.Activated {
		out = append(out, a.MembershipID)
	}
	return out
}

// Pre-flight F7: a person Active nowhere always gets a new temporary password, whatever they held:
// their own password, an expired temporary one, or no credential at all.
func TestActivateUsers_ActiveNowhereGetsAPassword(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	own := w.switchedOff(t, nil)
	expired := w.switchedOff(t, nil)
	err := w.persons.UpdateByID(t.Context(), expired.PersonID(), func(p *person.Person) (bool, error) {
		return true, p.ResetPasswordByAdmin(p.PasswordHash(), person.ID(awID(7001)), testNow.Add(-time.Hour), testNow.Add(-2*time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	// an imported person: no credential until this activation (plan 2026-12-07)
	none := w.switchedOff(t, func(id person.ID) *person.Person {
		p, err := person.NewAwaitingActivation(id, mustAddr(t, "awaiting@authz.test"), "No", "Credential", testNow)
		if err != nil {
			t.Fatal(err)
		}
		return p
	})
	fams := map[membership.ID]refreshtoken.FamilyID{}
	for _, m := range []*membership.Membership{own, expired, none} {
		fams[m.ID()] = seedActiveFamily(t, w.families, m.PersonID())
	}

	res := activate(t, w.activator().WithTemporaryPasswordTTL(2*time.Hour), admin, own.ID(), expired.ID(), none.ID())
	if len(res.Activated) != 3 || len(res.Skipped) != 0 {
		t.Fatalf("activated %d, skipped %v, want 3 and none", len(res.Activated), res.Skipped)
	}
	for _, a := range res.Activated {
		if a.TemporaryPassword == "" || a.PersonExisted {
			t.Fatalf("%s: temporary password %q, person existed %v, want a password and false", a.MembershipID, a.TemporaryPassword, a.PersonExisted)
		}
		m, _ := w.members.GetByID(t.Context(), awTenant, a.MembershipID)
		got := w.got(t, m.PersonID())
		if err := argon2.Verify(a.TemporaryPassword, got.PasswordHash().String()); err != nil {
			t.Fatalf("%s: the temporary password does not sign in: %v", a.MembershipID, err)
		}
		if !got.HasCredential() || !got.MaySignIn() {
			t.Fatalf("%s: has credential %v, may sign in %v, want both", a.MembershipID, got.HasCredential(), got.MaySignIn())
		}
		if !got.MustChangePassword() || !got.TemporaryPasswordExpiresAt().Equal(testNow.Add(2*time.Hour)) {
			t.Fatalf("%s: must change %v, expires %v", a.MembershipID, got.MustChangePassword(), got.TemporaryPasswordExpiresAt())
		}
		if m.Status() != membership.StatusActive {
			t.Fatalf("%s: status %s, want active", a.MembershipID, m.Status())
		}
	}
	for id, fam := range fams {
		if f, _ := w.families.GetByID(t.Context(), fam); f == nil || !f.IsRevoked() {
			t.Fatalf("%s: the person's sessions did not end with the old credential", id)
		}
	}
}

// Pre-flight F7, ADR 0079: a person Active in another company keeps their login: no password,
// the hash, the temporary password and the sessions untouched.
func TestActivateUsers_ActiveElsewhereKeepsTheCredential(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	m := w.switchedOff(t, nil)
	w.activeElsewhere(t, m)
	err := w.persons.UpdateByID(t.Context(), m.PersonID(), func(p *person.Person) (bool, error) {
		return true, p.ResetPasswordByAdmin(p.PasswordHash(), person.ID(awID(7001)), testNow.Add(time.Hour), testNow.Add(-time.Minute))
	})
	if err != nil {
		t.Fatal(err)
	}
	before := w.got(t, m.PersonID())
	hash, expires, stamp := before.PasswordHash(), before.TemporaryPasswordExpiresAt(), before.SecurityStamp()
	fam := seedActiveFamily(t, w.families, m.PersonID())

	res := activate(t, w.activator(), admin, m.ID())
	if len(res.Activated) != 1 || res.Activated[0].TemporaryPassword != "" || !res.Activated[0].PersonExisted {
		t.Fatalf("activated %+v, want one with no password and person_existed", res.Activated)
	}
	if s := w.statusOf(t, m.ID()); s != membership.StatusActive {
		t.Fatalf("status %s, want active", s)
	}
	got := w.got(t, m.PersonID())
	if got.PasswordHash() != hash || !got.TemporaryPasswordExpiresAt().Equal(expires) || !got.SecurityStamp().Equal(stamp) {
		t.Fatal("the credential of a person active elsewhere changed")
	}
	if f, _ := w.families.GetByID(t.Context(), fam); f == nil || f.IsRevoked() {
		t.Fatal("the sessions of a person active elsewhere ended")
	}
}

// Pre-flight F7: an expired temporary password is the other company's to reset when the person is
// Active there: activation keeps it (no password, PersonExisted). The same expired temporary
// password of a person Active nowhere is replaced by a new one.
func TestActivateUsers_ActiveElsewhereExpiredTemporaryKept(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	elsewhere, nowhere := w.switchedOff(t, nil), w.switchedOff(t, nil)
	w.activeElsewhere(t, elsewhere)
	for _, m := range []*membership.Membership{elsewhere, nowhere} {
		if err := w.persons.UpdateByID(t.Context(), m.PersonID(), func(p *person.Person) (bool, error) {
			return true, p.ResetPasswordByAdmin(p.PasswordHash(), person.ID(awID(7001)), testNow.Add(-time.Hour), testNow.Add(-2*time.Hour))
		}); err != nil {
			t.Fatal(err)
		}
	}
	kept := w.got(t, elsewhere.PersonID()).PasswordHash()

	res := activate(t, w.activator(), admin, elsewhere.ID(), nowhere.ID())
	byID := map[membership.ID]command.ActivatedUser{}
	for _, a := range res.Activated {
		byID[a.MembershipID] = a
	}
	if a, ok := byID[elsewhere.ID()]; !ok || a.TemporaryPassword != "" || !a.PersonExisted {
		t.Fatalf("active elsewhere: %+v, want activated with no password and PersonExisted", a)
	}
	if got := w.got(t, elsewhere.PersonID()); got.PasswordHash() != kept || !got.TemporaryPasswordExpired(testNow) {
		t.Fatal("the expired temporary password of a person active elsewhere was replaced")
	}
	a, ok := byID[nowhere.ID()]
	if !ok || a.TemporaryPassword == "" || a.PersonExisted {
		t.Fatalf("active nowhere: %+v, want a new temporary password", a)
	}
	if err := argon2.Verify(a.TemporaryPassword, w.got(t, nowhere.PersonID()).PasswordHash().String()); err != nil {
		t.Fatalf("the new temporary password does not sign in: %v", err)
	}
}

// Pre-flight F3: the answer names each activated member, so the result list and file need no roster.
func TestActivateUsers_NamesEachActivatedMember(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	priya := w.switchedOff(t, named(t, "Priya", "Sharma", "priya@authz.test"))
	ravi := w.switchedOff(t, named(t, "Ravi", "Kumar", "ravi@authz.test"))
	w.activeElsewhere(t, ravi)

	res := activate(t, w.activator(), admin, priya.ID(), ravi.ID())
	want := map[membership.ID][2]string{priya.ID(): {"Priya Sharma", "priya@authz.test"}, ravi.ID(): {"Ravi Kumar", "ravi@authz.test"}}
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
	var all []membership.ID
	for range 120 {
		all = append(all, w.switchedOff(t, nil).ID())
	}
	h := w.activator()
	var seen []membership.ID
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
	all := make([]membership.ID, 0, switchedOff)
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
	unknown := membership.ID(awID(4444))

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
	if got := activatedIDs(res); !slices.Equal(got, []membership.ID{ok.ID()}) {
		t.Fatalf("activated %v, want only %s", got, ok.ID())
	}
	if w.statusOf(t, left.ID()) != membership.StatusLeft || w.statusOf(t, owner.ID()) != membership.StatusInactive {
		t.Fatal("a skipped member was written")
	}
	if w.got(t, owner.PersonID()).MustChangePassword() {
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
	if got := activatedIDs(res); !slices.Equal(got, []membership.ID{a.ID(), b.ID()}) {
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
		"named":        {TenantID: awTenant, MembershipIDs: []membership.ID{m.ID()}, Actor: impersonating},
		"all inactive": {TenantID: awTenant, AllInactive: true, Actor: impersonating},
	} {
		if _, err := w.activatorWithin(limiter).Handle(t.Context(), cmd); !errors.Is(err, authority.ErrImpersonationNotAllowed) {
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
	var ids []membership.ID
	for range command.ActivationBatchMax {
		ids = append(ids, w.switchedOff(t, nil).ID())
	}
	limiter := &budget{allow: 1}
	res := activate(t, w.activatorWithin(limiter), admin, ids...)
	if len(res.Activated) != command.ActivationBatchMax || len(limiter.keys) != 1 {
		t.Fatalf("activated %d with %d attempts, want %d with 1", len(res.Activated), len(limiter.keys), command.ActivationBatchMax)
	}
	extra := w.switchedOff(t, nil)
	_, err := w.activatorWithin(limiter).Handle(t.Context(), command.ActivateUsersCommand{TenantID: awTenant, MembershipIDs: []membership.ID{extra.ID()}, Actor: admin})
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
	tooMany := make([]membership.ID, command.ActivationBatchMax+1)
	for i := range tooMany {
		tooMany[i] = membership.ID(awID(6000 + i))
	}
	limiter := &budget{allow: 100}
	for name, cmd := range map[string]command.ActivateUsersCommand{
		"neither":    {TenantID: awTenant, Actor: admin},
		"both":       {TenantID: awTenant, MembershipIDs: []membership.ID{m.ID()}, AllInactive: true, Actor: admin},
		"51 ids":     {TenantID: awTenant, MembershipIDs: tooMany, Actor: admin},
		"a repeated": {TenantID: awTenant, MembershipIDs: []membership.ID{m.ID(), m.ID()}, Actor: admin},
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
	journal := &txJournal{}
	persons := failingPersons{Repository: journalPersons{Repository: w.personsRepo(), j: journal}, fail: ms[2].PersonID()}
	h := command.NewActivateUsersHandler(journalUoW{journal}, w.lock, journalMembers{FakeRepository: w.members, j: journal}, w.roles, persons,
		w.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)

	res, err := h.Handle(t.Context(), command.ActivateUsersCommand{TenantID: awTenant, MembershipIDs: []membership.ID{ms[0].ID(), ms[1].ID(), ms[2].ID()}, Actor: admin})
	if !errors.Is(err, errPersonWrite) {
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
		if w.got(t, m.PersonID()).MustChangePassword() {
			t.Errorf("%s: the password was replaced after the rollback", m.ID())
		}
	}
}

// A member who changed between the check and the transaction is skipped as changed and not
// touched: here the person looked Active in another company (no password prepared) and is not by
// the time the transaction reads them again.
func TestActivateUsers_ChangedSinceTheCheckIsSkipped(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.adminActing(t)
	m := w.switchedOff(t, nil)
	ok := w.switchedOff(t, nil)
	members := staleElsewhere{FakeRepository: w.members, person: m.PersonID()}
	h := command.NewActivateUsersHandler(fakeUoW{}, w.lock, members, w.roles, w.personsRepo(), w.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)

	res := activate(t, h, admin, m.ID(), ok.ID())
	if len(res.Skipped) != 1 || res.Skipped[0].MembershipID != m.ID() || res.Skipped[0].Code != command.SkipChanged {
		t.Fatalf("skipped %v, want %s changed", res.Skipped, m.ID())
	}
	if got := activatedIDs(res); !slices.Equal(got, []membership.ID{ok.ID()}) {
		t.Fatalf("activated %v, want only %s", got, ok.ID())
	}
	if w.statusOf(t, m.ID()) != membership.StatusInactive || w.got(t, m.PersonID()).MustChangePassword() {
		t.Fatal("a changed member was written")
	}
}

// staleElsewhere answers the read outside the transaction as if person were Active in another
// company; the read inside it sees the truth.
type staleElsewhere struct {
	*membershiptest.FakeRepository
	person person.ID
}

func (s staleElsewhere) ListAllForPerson(ctx context.Context, id person.ID) ([]*membership.Membership, error) {
	all, err := s.FakeRepository.ListAllForPerson(ctx, id)
	if id == s.person {
		all = append(all, membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(8888)), PersonID: id,
			TenantID: tenant.ID(awID(8000)), Status: membership.StatusActive, JoinedAt: testNow}))
	}
	return all, err
}

// ----- a transaction over the fakes ----------------------------------------

var errPersonWrite = errors.New("person write failed")

// txJournal is the transaction double of the rollback test: every membership and person row a write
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

func (r journalMembers) UpdateByID(ctx context.Context, tenantID tenant.ID, id membership.ID, fn func(*membership.Membership) (bool, error)) error {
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

type journalPersons struct {
	person.Repository
	j *txJournal
}

func (r journalPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	return r.Repository.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		before := *p
		r.j.record(func() {
			_ = r.Repository.UpdateByID(ctx, id, func(p *person.Person) (bool, error) { // arch-test:ignore-err - restoring a fake row
				*p = before
				return true, nil
			})
		})
		return fn(p)
	})
}

// failingPersons fails every write that changes person fail.
type failingPersons struct {
	person.Repository
	fail person.ID
}

func (r failingPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	return r.Repository.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		ok, err := fn(p)
		if ok && err == nil && id == r.fail {
			return false, errPersonWrite
		}
		return ok, err
	})
}

// Owner decision 2026-12-08 (review C1(a)): a person still with another company (Active OR switched
// off there) keeps the login they share with it, so a company that activates them can never issue
// a credential an admin of the other company would not know (the takeover chain: issue here, then
// enter the other company as them). Only a Left membership elsewhere is not current; and a person
// with no credential yet (imported, never activated anywhere) gets the first temporary password from
// whichever company activates them first.
func TestActivateUsers_CurrentElsewhereKeepsTheLogin(t *testing.T) {
	t.Parallel()
	awaiting := func(addr string) func(id person.ID) *person.Person {
		return func(id person.ID) *person.Person {
			p, err := person.NewAwaitingActivation(id, mustAddr(t, addr), "No", "Credential", testNow)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	cases := []struct {
		name       string
		seed       func(id person.ID) *person.Person
		elsewhere  membership.Status
		wantIssued bool
	}{
		{"switched off elsewhere, holding a login", nil, membership.StatusInactive, false},
		{"active elsewhere, holding a login", nil, membership.StatusActive, false},
		{"left elsewhere, holding a login", nil, membership.StatusLeft, true},
		{"switched off elsewhere, no credential yet", awaiting("imported-twice@authz.test"), membership.StatusInactive, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCredWorld(t)
			admin := w.adminActing(t)
			m := w.switchedOff(t, tc.seed)
			w.elsewhere(t, m, tc.elsewhere)
			before := w.got(t, m.PersonID())

			res := activate(t, w.activator(), admin, m.ID())
			if len(res.Activated) != 1 {
				t.Fatalf("activated %+v skipped %+v, want one activated", res.Activated, res.Skipped)
			}
			a := res.Activated[0]
			if issued := a.TemporaryPassword != ""; issued != tc.wantIssued || a.PersonExisted == tc.wantIssued {
				t.Fatalf("answer %+v, want a password issued %v", a, tc.wantIssued)
			}
			got := w.got(t, m.PersonID())
			if !tc.wantIssued && (got.PasswordHash() != before.PasswordHash() || !got.SecurityStamp().Equal(before.SecurityStamp())) {
				t.Fatal("the login of a person still with another company changed")
			}
		})
	}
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
	unknown := membership.ID(awID(4445))

	res := activate(t, w.activator(), admin, active.ID(), left.ID(), unknown)
	got := map[membership.ID]command.SkippedUser{}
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
