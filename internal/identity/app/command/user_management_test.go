package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// newMarkMemberLeft builds the handler over a fake request store: a test about something else
// than a leaver's email-change request has no use for the leavers, which the constructor requires.
func newMarkMemberLeft(uow pg.UnitOfWork, lock command.AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) command.MarkMemberLeftHandler {
	return command.NewMarkMemberLeftHandler(uow, lock, m, r, p, logintest.NewFakeRepository(), command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), now)
}

// The leavers are a required constructor argument (re-review 5 M2): a deactivation built
// without them would leave the leaver's email-change request pending.
func TestNewMarkMemberLeftHandler_PanicsWithoutLeavers(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewMarkMemberLeftHandler accepted a zero EmailChangeLeavers")
		}
	}()
	_ = command.NewMarkMemberLeftHandler(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, logintest.NewFakeRepository(), command.EmailChangeLeavers{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
}

// newFakeMembershipRepo aliases the co-located membershiptest fake.
func newFakeMembershipRepo() *membershiptest.FakeRepository {
	return membershiptest.NewFakeRepository()
}

func newMembership(t *testing.T) *membership.Membership {
	t.Helper()
	m, err := membership.New(
		membership.ID("11111111-1111-1111-1111-111111111111"),
		person.ID("22222222-2222-2222-2222-222222222222"),
		tenant.ID("33333333-3333-3333-3333-333333333333"),
		membership.ID(""),
		testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	m.PullEvents()
	return m
}

func TestUpdateUserProfile_Succeeds(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	m := newMembership(t)
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err - test fixture setup

	h := command.NewUpdateUserProfileHandler(fakeUoW{}, &fakeAuthorityLock{}, repo, roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow })
	if err := h.Handle(t.Context(), command.UpdateUserProfileCommand{
		Actor:         actorAs(t, m.ID(), authority.RankUser), // editing their own profile
		TenantID:      tenant.ID("33333333-3333-3333-3333-333333333333"),
		MembershipID:  m.ID(),
		Designation:   "Sales Manager",
		Department:    "North Zone",
		StatusMessage: "On the road",
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.Designation() != "Sales Manager" {
		t.Errorf("Designation = %q", m.Designation())
	}
	if m.Department() != "North Zone" {
		t.Errorf("Department = %q", m.Department())
	}
}

func TestUpdateUserProfile_NotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	h := command.NewUpdateUserProfileHandler(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	err := h.Handle(t.Context(), command.UpdateUserProfileCommand{
		Actor:        seedAdmin(t, repo, roles),
		TenantID:     tenant.ID("33333333-3333-3333-3333-333333333333"),
		MembershipID: membership.ID("99999999-9999-9999-9999-999999999999"),
	})
	if !errors.Is(err, command.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
}

func TestMarkMemberLeft_RequiresReason(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err - test fixture setup
	h := newMarkMemberLeft(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	err := h.Handle(t.Context(), command.MarkMemberLeftCommand{Actor: seedAdmin(t, repo, roles),
		TenantID: tenant.ID("33333333-3333-3333-3333-333333333333"), MembershipID: m.ID()})
	if !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("err = %v, want wraps membership.ErrInvalid (empty reason)", err)
	}
}

func TestMarkMemberLeft_Succeeds(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err - test fixture setup
	h := newMarkMemberLeft(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	if err := h.Handle(t.Context(), command.MarkMemberLeftCommand{Actor: seedAdmin(t, repo, roles),
		TenantID:     tenant.ID("33333333-3333-3333-3333-333333333333"),
		MembershipID: m.ID(),
		Reason:       "left-the-company",
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.Status() != membership.StatusLeft {
		t.Errorf("Status = %v, want Left", m.Status())
	}
}

func TestReactivateUser_RoundTrip(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	_ = m.MarkLeft("temporary-leave", membership.HandoverPlan{}, testNow) // arch-test:ignore-err - test fixture setup
	m.PullEvents()
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err - test fixture setup

	h := newReactivateHandler(repo, roles)
	if _, err := h.Handle(t.Context(), command.ReactivateUserCommand{Actor: seedAdmin(t, repo, roles),
		TenantID: tenant.ID("33333333-3333-3333-3333-333333333333"), MembershipID: m.ID()}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.Status() != membership.StatusActive {
		t.Errorf("Status = %v, want Active", m.Status())
	}
}

func TestReactivateUser_NotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	h := newReactivateHandler(repo, roles)
	_, err := h.Handle(t.Context(), command.ReactivateUserCommand{Actor: seedAdmin(t, repo, roles),
		TenantID:     tenant.ID("33333333-3333-3333-3333-333333333333"),
		MembershipID: membership.ID("99999999-9999-9999-9999-999999999999"),
	})
	if !errors.Is(err, command.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
}

func TestNewHandlers_PanicOnNilRepo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fn   func()
	}{
		{"UpdateUserProfile", func() {
			_ = command.NewUpdateUserProfileHandler(fakeUoW{}, &fakeAuthorityLock{}, nil, roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
		}},
		{"MarkMemberLeft", func() {
			_ = newMarkMemberLeft(fakeUoW{}, &fakeAuthorityLock{}, nil, roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
		}},
		{"ReactivateUser", func() {
			_ = command.NewReactivateUserHandler(fakeUoW{}, &fakeAuthorityLock{}, nil, roletest.NewFakeRepository(), anyPersons{}, logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), unlimitedAttempts{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Error("expected panic on nil repo")
				}
			}()
			c.fn()
		})
	}
}

// TestUserManagementHandlers_InputRejections — zero TenantID/MembershipID
// short-circuit before any repo call.
func TestUserManagementHandlers_InputRejections(t *testing.T) {
	t.Parallel()
	zeroTID := tenant.ID("")
	zeroMID := membership.ID("")
	someTID := tenant.ID("33333333-3333-3333-3333-333333333333")
	someMID := membership.ID("11111111-1111-1111-1111-111111111111")
	cases := []struct {
		name string
		fn   func() error
	}{
		{"UpdateUserProfile zero tenant", func() error {
			return command.NewUpdateUserProfileHandler(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }).Handle(
				t.Context(), command.UpdateUserProfileCommand{TenantID: zeroTID, MembershipID: someMID})
		}},
		{"UpdateUserProfile zero membership", func() error {
			return command.NewUpdateUserProfileHandler(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }).Handle(
				t.Context(), command.UpdateUserProfileCommand{TenantID: someTID, MembershipID: zeroMID})
		}},
		{"MarkMemberLeft zero tenant", func() error {
			return newMarkMemberLeft(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }).Handle(
				t.Context(), command.MarkMemberLeftCommand{Actor: testAdminActor(t), TenantID: zeroTID, MembershipID: someMID, Reason: "x"})
		}},
		{"MarkMemberLeft zero membership", func() error {
			return newMarkMemberLeft(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }).Handle(
				t.Context(), command.MarkMemberLeftCommand{Actor: testAdminActor(t), TenantID: someTID, MembershipID: zeroMID, Reason: "x"})
		}},
		{"ReactivateUser zero tenant", func() error {
			_, err := newReactivateHandler(newFakeMembershipRepo(), roletest.NewFakeRepository()).Handle(
				t.Context(), command.ReactivateUserCommand{Actor: testAdminActor(t), TenantID: zeroTID, MembershipID: someMID})
			return err
		}},
		{"ReactivateUser zero membership", func() error {
			_, err := newReactivateHandler(newFakeMembershipRepo(), roletest.NewFakeRepository()).Handle(
				t.Context(), command.ReactivateUserCommand{Actor: testAdminActor(t), TenantID: someTID, MembershipID: zeroMID})
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := c.fn()
			if err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

// TestMarkMemberLeft_AlreadyInactive_Idempotent — Deactivate on an already-
// Inactive Membership returns nil and emits no event.
func TestMarkMemberLeft_AlreadyInactive_Idempotent(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	if err := m.MarkLeft("initial-leave", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatalf("setup Deactivate: %v", err)
	}
	_ = m.PullEvents()
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err

	h := newMarkMemberLeft(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	if err := h.Handle(t.Context(), command.MarkMemberLeftCommand{Actor: seedAdmin(t, repo, roles),
		TenantID:     tenant.ID("33333333-3333-3333-3333-333333333333"),
		MembershipID: m.ID(),
		Reason:       "second-deactivate-attempt",
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.Status() != membership.StatusLeft {
		t.Errorf("Status = %v, want Left (unchanged)", m.Status())
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("PullEvents len = %d, want 0 (idempotent — no event)", len(got))
	}
}

// newReactivateHandler is the reactivation over repo and roles, every person synthesised.
func newReactivateHandler(repo *membershiptest.FakeRepository, roles *roletest.FakeRepository) command.ReactivateUserHandler {
	return command.NewReactivateUserHandler(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(),
		unlimitedAttempts{}, func() time.Time { return testNow })
}

// TestReactivateUser_AlreadyActive_Refused — Reactivate on an already-Active Membership is
// refused (re-review 2 RR2-C1: a reactivation issues a temporary password, so it is never a
// silent no-op) and emits no event.
func TestReactivateUser_AlreadyActive_Refused(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t) // StatusActive by default
	_ = m.PullEvents()
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err

	h := newReactivateHandler(repo, roles)
	if _, err := h.Handle(t.Context(), command.ReactivateUserCommand{Actor: seedAdmin(t, repo, roles),
		TenantID:     tenant.ID("33333333-3333-3333-3333-333333333333"),
		MembershipID: m.ID(),
	}); !errors.Is(err, command.ErrMemberAlreadyActive) {
		t.Fatalf("Handle: %v, want ErrMemberAlreadyActive", err)
	}
	if m.Status() != membership.StatusActive {
		t.Errorf("Status = %v, want Active (unchanged)", m.Status())
	}
	if got := m.PullEvents(); len(got) != 0 {
		t.Errorf("PullEvents len = %d, want 0 (idempotent — no event)", len(got))
	}
}

// TestUpdateUserProfile_FieldCapsAreEnforcedByTheAggregate — the profile fields
// are capped in the domain (designation and department 120, status message 280,
// UTF-8 bytes after trimming): a longer CHANGED value is refused as
// membership.ErrInvalid and nothing is written; the cap itself is accepted.
func TestUpdateUserProfile_FieldCapsAreEnforcedByTheAggregate(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	m := newMembership(t)
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err

	h := command.NewUpdateUserProfileHandler(fakeUoW{}, &fakeAuthorityLock{}, repo, roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow })
	cmd := func(msg string) command.UpdateUserProfileCommand {
		return command.UpdateUserProfileCommand{
			Actor:         actorAs(t, m.ID(), authority.RankUser),
			TenantID:      tenant.ID("33333333-3333-3333-3333-333333333333"),
			MembershipID:  m.ID(),
			Designation:   "Sales Manager",
			Department:    "North Zone",
			StatusMessage: msg,
		}
	}
	if err := h.Handle(t.Context(), cmd(strings.Repeat("a", 500))); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("500-byte status message: err = %v, want membership.ErrInvalid", err)
	}
	if err := h.Handle(t.Context(), cmd(strings.Repeat("a", 280))); err != nil {
		t.Fatalf("280-byte status message: %v", err)
	}
}

// ----- Switch off, mark as left (ADR 0079) ------------------------------------------------------

// switchOffer and markLefter are the two departures over the credential world, the email-change
// leavers of wf.
func (w *credWorld) switchOffer(wf workflowRig) command.SwitchOffUserHandler {
	return command.NewSwitchOffUserHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, wf.Leavers, awClock)
}

func (w *credWorld) markLefter(wf workflowRig) command.MarkMemberLeftHandler {
	return command.NewMarkMemberLeftHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, wf.Leavers, awClock)
}

// leaverWithCredentials is an Active executive whose person holds a temporary password their
// admin issued and a pending email-change request; it answers the request id and the admin actor.
func (w *credWorld) leaverWithCredentials(t *testing.T, wf workflowRig) (*membership.Membership, emailchange.ID, authority.Actor) {
	t.Helper()
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	adminActor := w.adminOf(t, admin)
	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor}); err != nil {
		t.Fatal(err)
	}
	id, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "leaving@example.com"), Reason: "reason", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	return exec, id, adminActor
}

// activeElsewhere gives m's person an Active membership in another company (ADR 0079: a person
// may be Active in several companies): an Inactive one there, then activated.
func (w *credWorld) activeElsewhere(t *testing.T, m *membership.Membership) *membership.Membership {
	t.Helper()
	other := w.elsewhere(t, m, membership.StatusInactive)
	err := w.members.UpdateByID(t.Context(), other.TenantID(), other.ID(), func(o *membership.Membership) (bool, error) {
		return true, o.Activate("", testNow)
	})
	if err != nil {
		t.Fatal(err)
	}
	return other
}

// leaveOutcome is what a departure left of the departing company's login, its request, and the
// person's login in another company.
type leaveOutcome struct{ passwordKept, requestPending, stampRotated, otherLoginKept bool }

// departureElsewhere are the places the departing person may stand in another company. ADR 0079
// amendment (a login is (company, email)): the departing company's login always ends its temporary
// password and rotates its stamp; the pending email change belongs to the departing company and is
// cancelled by every departure (pre-flight F1, as amended); a login in another company, with its
// own temporary password, is untouched.
var departureElsewhere = []struct {
	name  string
	setup func(t *testing.T, w *credWorld, m *membership.Membership) *membership.Membership
	want  leaveOutcome
}{
	{"active in another company", func(t *testing.T, w *credWorld, m *membership.Membership) *membership.Membership {
		return w.activeElsewhere(t, m)
	},
		leaveOutcome{stampRotated: true, otherLoginKept: true}},
	{"inactive in another company", func(t *testing.T, w *credWorld, m *membership.Membership) *membership.Membership {
		return w.elsewhere(t, m, membership.StatusInactive)
	}, leaveOutcome{stampRotated: true, otherLoginKept: true}},
	{"no other company", func(*testing.T, *credWorld, *membership.Membership) *membership.Membership { return nil },
		leaveOutcome{stampRotated: true, otherLoginKept: true}},
}

// runDeparture sets up a leaver with credentials, places them elsewhere (that login holding a
// temporary password of its own), runs leave and reads what became of the logins.
func runDeparture(t *testing.T, setup func(t *testing.T, w *credWorld, m *membership.Membership) *membership.Membership,
	leave func(w *credWorld, wf workflowRig, m *membership.Membership, a authority.Actor) error) leaveOutcome {
	t.Helper()
	w := newCredWorld(t)
	wf := w.workflow()
	exec, req, admin := w.leaverWithCredentials(t, wf)
	other := setup(t, w, exec)
	var otherBefore loginState
	if other != nil {
		seedTemporaryPassword(t, w.logins, other, "Other-Temp-Passw0rd", testNow.Add(time.Hour))
		otherBefore = w.loginOf(t, other.ID())
	}
	before := w.loginOf(t, exec.ID()).stamp
	if err := leave(w, wf, exec, admin); err != nil {
		t.Fatal(err)
	}
	l := loginOf(t, w.logins, exec.ID())
	r, err := w.requests.GetByID(t.Context(), awTenant, req)
	if err != nil {
		t.Fatal(err)
	}
	return leaveOutcome{passwordKept: !l.TemporaryPasswordExpired(testNow), requestPending: r.State() == emailchange.StatePending,
		stampRotated: !l.SecurityStamp().Equal(before), otherLoginKept: other == nil || w.loginOf(t, other.ID()) == otherBefore}
}

func TestSwitchOff_EndsOnlyThisCompanysLogin(t *testing.T) {
	t.Parallel()
	for _, c := range departureElsewhere {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := runDeparture(t, c.setup, func(w *credWorld, wf workflowRig, m *membership.Membership, a authority.Actor) error {
				return w.switchOffer(wf).Handle(t.Context(), command.SwitchOffUserCommand{TenantID: awTenant, MembershipID: m.ID(), Reason: "on leave", Actor: a})
			})
			if got != c.want {
				t.Errorf("after the switch-off: %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestMarkMemberLeft_EndsOnlyThisCompanysLogin(t *testing.T) {
	t.Parallel()
	for _, c := range departureElsewhere {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := runDeparture(t, c.setup, func(w *credWorld, wf workflowRig, m *membership.Membership, a authority.Actor) error {
				return w.markLefter(wf).Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: m.ID(), Reason: "resigned", Actor: a})
			})
			if got != c.want {
				t.Errorf("after marking as left: %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestSwitchOff_ActiveMember(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	wf := w.workflow()
	exec, _, admin := w.leaverWithCredentials(t, wf)
	before := w.loginOf(t, exec.ID()).stamp
	exec.PullEvents()
	if err := w.switchOffer(wf).Handle(t.Context(), command.SwitchOffUserCommand{TenantID: awTenant, MembershipID: exec.ID(), Reason: "on leave", Actor: admin}); err != nil {
		t.Fatal(err)
	}
	got, _ := w.members.GetByID(t.Context(), awTenant, exec.ID())
	if got.Status() != membership.StatusInactive {
		t.Fatalf("status %v, want Inactive", got.Status())
	}
	var switched int
	for _, e := range exec.PullEvents() {
		if _, ok := e.(membership.SwitchedOffEvent); ok {
			switched++
		} else {
			t.Errorf("unexpected event %T", e)
		}
	}
	if switched != 1 {
		t.Errorf("SwitchedOffEvent recorded %d times, want 1", switched)
	}
	l := loginOf(t, w.logins, exec.ID())
	if l.SecurityStamp().Equal(before) {
		t.Error("the stamp was not rotated")
	}
	if !l.TemporaryPasswordExpired(testNow) {
		t.Error("the temporary password still signs in")
	}
	// idempotent: switching off a switched-off member records nothing
	if err := w.switchOffer(wf).Handle(t.Context(), command.SwitchOffUserCommand{TenantID: awTenant, MembershipID: exec.ID(), Reason: "again", Actor: admin}); err != nil {
		t.Fatal(err)
	}
	if evs := exec.PullEvents(); len(evs) != 0 {
		t.Errorf("a second switch-off recorded %d events", len(evs))
	}
}

// Review Focus 5: the last Active owner cannot be switched off (an Inactive owner cannot sign in,
// so the company would have no owner able to act); a switched-off second owner does not count.
func TestSwitchOff_RefusesTheLastActiveOwner(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	owner1 := w.member(t, w.owner)
	h := command.NewSwitchOffUserHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, logintest.NewFakeRepository(), command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), awClock)
	off := func(id membership.ID, a authority.Actor) error {
		return h.Handle(t.Context(), command.SwitchOffUserCommand{TenantID: awTenant, MembershipID: id, Reason: "switch off test", Actor: a})
	}
	if err := off(owner1.ID(), superActor(t)); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("the only owner: %v, want ErrLastOwnerProtected", err)
	}
	owner2 := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.owner}), Status: membership.StatusInactive})
	if err := off(owner1.ID(), superActor(t)); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("the other owner is switched off: %v, want ErrLastOwnerProtected", err)
	}
	if owner1.Status() != membership.StatusActive {
		t.Fatal("the last active owner was switched off")
	}
	adminM := w.member(t, w.admin)
	if err := off(owner2.ID(), actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("an admin switches off an owner: %v, want ErrInsufficientRank", err)
	}
}

func TestSwitchOff_LeftMemberIsUserLeft(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	gone := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.exec}), Status: membership.StatusLeft})
	adminM := w.member(t, w.admin)
	h := command.NewSwitchOffUserHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, logintest.NewFakeRepository(), command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), awClock)
	err := h.Handle(t.Context(), command.SwitchOffUserCommand{TenantID: awTenant, MembershipID: gone.ID(), Reason: "switch off a leaver",
		Actor: actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)})
	if !errors.Is(err, membership.ErrLeft) {
		t.Fatalf("err = %v, want membership.ErrLeft", err)
	}
	if gone.Status() != membership.StatusLeft {
		t.Fatalf("status %v, want Left (unchanged)", gone.Status())
	}
}

// A switched-off member who then leaves is handed over like an Active one: the plan rides the
// LeftEvent and the hand-over row is written.
func TestMarkMemberLeft_FromInactiveRunsTheHandover(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	err := w.members.UpdateByID(t.Context(), awTenant, w.leaver.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.SwitchOff("on leave", testNow)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.leaver.PullEvents()
	if err := w.deactivate(t, &command.HandoverRequest{WorkTo: membership.HandoverToManager}); err != nil {
		t.Fatalf("mark as left: %v", err)
	}
	if w.leaver.Status() != membership.StatusLeft {
		t.Fatalf("status %v, want Left", w.leaver.Status())
	}
	if plan := planOf(t, w.leaver); plan.ID == "" || plan.To != membership.HandoverToManager {
		t.Fatalf("the LeftEvent carries no plan: %+v", plan)
	}
	if len(w.store.rows) != 1 {
		t.Fatalf("handover rows: %d, want 1", len(w.store.rows))
	}
}

func TestReactivate_InactiveIsNotLeft(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	off := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.exec}), Status: membership.StatusInactive})
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, off.PersonID())
	limiter := &budget{allow: 100}
	_, err := w.reactivatorWithin(limiter).WithArgonGate(saturatedGate(t)).Handle(t.Context(),
		command.ReactivateUserCommand{TenantID: awTenant, MembershipID: off.ID(), Actor: w.adminOf(t, admin)})
	if !errors.Is(err, command.ErrMemberNotLeft) || !errors.Is(err, membership.ErrNotLeft) {
		t.Fatalf("err = %v, want ErrMemberNotLeft wrapping membership.ErrNotLeft", err)
	}
	if len(limiter.keys) != 0 {
		t.Errorf("a refused reactivation spent %d attempts", len(limiter.keys))
	}
	if w.loginOf(t, off.ID()).mustChange {
		t.Error("a refused reactivation issued a password")
	}
	if got, _ := w.members.GetByID(t.Context(), awTenant, off.ID()); got.Status() != membership.StatusInactive {
		t.Errorf("status %v, want Inactive (unchanged)", got.Status())
	}
}
