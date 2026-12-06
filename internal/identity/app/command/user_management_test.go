package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// newDeactivateUser builds the handler over a fake request store: a test about something else
// than a leaver's email-change request has no use for the leavers, which the constructor requires.
func newDeactivateUser(uow pg.UnitOfWork, lock command.AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) command.DeactivateUserHandler {
	return command.NewDeactivateUserHandler(uow, lock, m, r, p, command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), now)
}

// The leavers are a required constructor argument (re-review 5 M2): a deactivation built
// without them would leave the leaver's email-change request pending.
func TestNewDeactivateUserHandler_PanicsWithoutLeavers(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewDeactivateUserHandler accepted a zero EmailChangeLeavers")
		}
	}()
	_ = command.NewDeactivateUserHandler(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, command.EmailChangeLeavers{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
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

func TestDeactivateUser_RequiresReason(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err - test fixture setup
	h := newDeactivateUser(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	err := h.Handle(t.Context(), command.DeactivateUserCommand{Actor: seedAdmin(t, repo, roles),
		TenantID: tenant.ID("33333333-3333-3333-3333-333333333333"), MembershipID: m.ID()})
	if !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("err = %v, want wraps membership.ErrInvalid (empty reason)", err)
	}
}

func TestDeactivateUser_Succeeds(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err - test fixture setup
	h := newDeactivateUser(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	if err := h.Handle(t.Context(), command.DeactivateUserCommand{Actor: seedAdmin(t, repo, roles),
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
		{"DeactivateUser", func() {
			_ = newDeactivateUser(fakeUoW{}, &fakeAuthorityLock{}, nil, roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
		}},
		{"ReactivateUser", func() {
			_ = command.NewReactivateUserHandler(fakeUoW{}, &fakeAuthorityLock{}, nil, roletest.NewFakeRepository(), anyPersons{}, refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), unlimitedAttempts{}, func() time.Time { return testNow }) // arch-test:ignore-err - constructor panics, return unused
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
		{"DeactivateUser zero tenant", func() error {
			return newDeactivateUser(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }).Handle(
				t.Context(), command.DeactivateUserCommand{Actor: testAdminActor(t), TenantID: zeroTID, MembershipID: someMID, Reason: "x"})
		}},
		{"DeactivateUser zero membership", func() error {
			return newDeactivateUser(fakeUoW{}, &fakeAuthorityLock{}, newFakeMembershipRepo(), roletest.NewFakeRepository(), anyPersons{}, func() time.Time { return testNow }).Handle(
				t.Context(), command.DeactivateUserCommand{Actor: testAdminActor(t), TenantID: someTID, MembershipID: zeroMID, Reason: "x"})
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

// TestDeactivateUser_AlreadyInactive_Idempotent — Deactivate on an already-
// Inactive Membership returns nil and emits no event.
func TestDeactivateUser_AlreadyInactive_Idempotent(t *testing.T) {
	t.Parallel()
	repo := newFakeMembershipRepo()
	roles := roletest.NewFakeRepository()
	m := newMembership(t)
	if err := m.MarkLeft("initial-leave", membership.HandoverPlan{}, testNow); err != nil {
		t.Fatalf("setup Deactivate: %v", err)
	}
	_ = m.PullEvents()
	_ = repo.Add(t.Context(), m) // arch-test:ignore-err

	h := newDeactivateUser(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, func() time.Time { return testNow })
	if err := h.Handle(t.Context(), command.DeactivateUserCommand{Actor: seedAdmin(t, repo, roles),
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
	return command.NewReactivateUserHandler(fakeUoW{}, &fakeAuthorityLock{}, repo, roles, anyPersons{}, refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(),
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
