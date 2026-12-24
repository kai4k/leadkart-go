package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest/permissionrequesttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// newFakePermissionRequestRepo aliases the co-located permissionrequesttest fake.
func newFakePermissionRequestRepo() *permissionrequesttest.FakeRepository {
	return permissionrequesttest.NewFakeRepository()
}

// newFakeMembershipRepoForPermReq aliases the co-located membershiptest fake.
func newFakeMembershipRepoForPermReq() *membershiptest.FakeRepository {
	return membershiptest.NewFakeRepository()
}

func freshMembershipForPermReq(t *testing.T) *membership.Membership {
	t.Helper()
	m, err := membership.New(
		memberid.ID(ids.NewV7().String()),
		person.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(""),
		testNow,
	)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	_ = m.PullEvents()
	return m
}

func fixedTimeFn() func() time.Time {
	t := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return t }
}

// ----- RequestPermissionElevation -----------------------------------------

func TestRequestPermissionElevation_HappyPath(t *testing.T) {
	t.Parallel()

	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	managerID := memberid.ID(ids.NewV7().String())
	_ = requester.AssignManager(managerID, testNow) // arch-test:ignore-err - test fixture setup
	_ = requester.PullEvents()
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup

	h := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(), func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
	out, err := h.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              requester.TenantID(),
		RequesterMembershipID: requester.ID(),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:                "need to onboard 5 users for monthly sales drive",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.RequestID.IsZero() {
		t.Fatal("expected non-empty RequestID")
	}
	if out.ApproverMembershipID != managerID {
		t.Errorf("ApproverMembershipID = %v, want %v", out.ApproverMembershipID, managerID)
	}
}

func TestRequestPermissionElevation_NonExistentMembership(t *testing.T) {
	t.Parallel()
	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	h := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(), func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })

	_, err := h.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              tenancy.ID(ids.NewV7().String()),
		RequesterMembershipID: memberid.ID(ids.NewV7().String()),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:                "need to onboard 5 users for monthly sales drive",
	})
	if !errors.Is(err, command.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
}

func TestRequestPermissionElevation_RejectsDuplicatePending(t *testing.T) {
	t.Parallel()

	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup
	h := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(), func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })

	cmd := command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              requester.TenantID(),
		RequesterMembershipID: requester.ID(),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:                "need to onboard 5 users for monthly sales drive",
	}
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("first Handle: %v", err)
	}
	_, err := h.Handle(t.Context(), cmd)
	if !errors.Is(err, command.ErrPermissionRequestPendingExists) {
		t.Fatalf("second Handle err = %v, want ErrPermissionRequestPendingExists", err)
	}
}

// ----- ApprovePermissionRequest -------------------------------------------

// ----- DenyPermissionRequest ----------------------------------------------

// ----- CancelPermissionRequest --------------------------------------------

func TestCancelPermissionRequest_OnlyRequesterCanCancel(t *testing.T) {
	t.Parallel()

	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup

	submitH := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(), func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
	out, _ := submitH.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              requester.TenantID(),
		RequesterMembershipID: requester.ID(),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:                "need to onboard 5 users for monthly sales drive",
	})

	cancelH := command.NewCancelPermissionRequestHandler(fakeUoW{}, &fakeAuthorityLock{}, reqs, fixedTimeFn())
	// Different caller → 404 (enumeration-safe).
	err := cancelH.Handle(t.Context(), command.CancelPermissionRequestCommand{
		TenantID:              requester.TenantID(),
		RequestID:             out.RequestID,
		RequesterMembershipID: memberid.ID(ids.NewV7().String()),
	})
	if !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Fatalf("cross-caller err = %v, want ErrPermissionRequestNotFound", err)
	}

	// The true requester can cancel.
	if err := cancelH.Handle(t.Context(), command.CancelPermissionRequestCommand{
		TenantID:              requester.TenantID(),
		RequestID:             out.RequestID,
		RequesterMembershipID: requester.ID(),
	}); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	req, _ := reqs.GetByID(t.Context(), requester.TenantID(), out.RequestID)
	if req.State() != permissionrequest.StateCancelled {
		t.Errorf("State = %v, want cancelled", req.State())
	}
}

// Additional branch coverage (ADR 0062 §6): input validation, non-NotFound
// error wrapping, aggregate-invariant + non-Pending translations, authz
// Forbidden, the compensating-state path when the Step-2 grant fails, cancel
// enumeration safety, and the default-duration fallback. b2* wrappers add the

// ----- RequestPermissionElevation — additional branches -------------------

func TestRequestPermissionElevation_InputValidation(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	mid := memberid.ID(ids.NewV7().String())
	perm := permission.FromConstant(permission.IdentityPermissions.Users.Update)

	cases := []struct {
		name string
		cmd  command.RequestPermissionElevationCommand
	}{
		{
			name: "tenant id required",
			cmd: command.RequestPermissionElevationCommand{
				Actor:                 submitterActor(t),
				TenantID:              tenancy.ID(""),
				RequesterMembershipID: mid,
				Permission:            perm,
				Reason:                "need to onboard 5 users for monthly sales drive",
			},
		},
		{
			name: "requester membership id required",
			cmd: command.RequestPermissionElevationCommand{
				Actor:                 submitterActor(t),
				TenantID:              tid,
				RequesterMembershipID: memberid.ID(""),
				Permission:            perm,
				Reason:                "need to onboard 5 users for monthly sales drive",
			},
		},
		{
			name: "permission required",
			cmd: command.RequestPermissionElevationCommand{
				Actor:                 submitterActor(t),
				TenantID:              tid,
				RequesterMembershipID: mid,
				Permission:            nil,
				Reason:                "need to onboard 5 users for monthly sales drive",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := command.NewRequestPermissionElevationHandler(
				newFakePermissionRequestRepo(),
				newFakeMembershipRepoForPermReq(),
				fixedTimeFn(),
				func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) },
			)
			_, err := h.Handle(t.Context(), tc.cmd)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestRequestPermissionElevation_DefaultDurationApplied(t *testing.T) {
	t.Parallel()

	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup

	h := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(),
		func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
	out, err := h.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              requester.TenantID(),
		RequesterMembershipID: requester.ID(),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		// DurationDays omitted → handler MUST apply DefaultDurationDays.
		Reason: "need to onboard 5 users for monthly sales drive",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	req, err := reqs.GetByID(t.Context(), requester.TenantID(), out.RequestID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if req.DurationDays() != permissionrequest.DefaultDurationDays {
		t.Errorf("DurationDays = %d, want default %d",
			req.DurationDays(), permissionrequest.DefaultDurationDays)
	}
}

func TestRequestPermissionElevation_AggregateInvariantPropagated(t *testing.T) {
	// A too-short reason trips permissionrequest.New; the handler propagates
	// the error unchanged.
	t.Parallel()

	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup

	h := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(),
		func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
	_, err := h.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              requester.TenantID(),
		RequesterMembershipID: requester.ID(),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:                "short", // < MinReasonLength=10
	})
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want permissionrequest.ErrInvalidRequest", err)
	}
}

// ----- ApprovePermissionRequest — additional branches ---------------------

// ----- DenyPermissionRequest — additional branches ------------------------

// ----- CancelPermissionRequest — additional branches ----------------------

func TestCancelPermissionRequest_InputValidation(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	rid := permissionrequest.ID(ids.NewV7().String())
	mid := memberid.ID(ids.NewV7().String())

	cases := []struct {
		name string
		cmd  command.CancelPermissionRequestCommand
	}{
		{
			name: "tenant id required",
			cmd: command.CancelPermissionRequestCommand{
				TenantID:              tenancy.ID(""),
				RequestID:             rid,
				RequesterMembershipID: mid,
			},
		},
		{
			name: "request id required",
			cmd: command.CancelPermissionRequestCommand{
				TenantID:              tid,
				RequestID:             permissionrequest.ID(""),
				RequesterMembershipID: mid,
			},
		},
		{
			name: "requester membership id required",
			cmd: command.CancelPermissionRequestCommand{
				TenantID:              tid,
				RequestID:             rid,
				RequesterMembershipID: memberid.ID(""),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := command.NewCancelPermissionRequestHandler(
				fakeUoW{}, &fakeAuthorityLock{},
				newFakePermissionRequestRepo(),
				fixedTimeFn(),
			)
			if err := h.Handle(t.Context(), tc.cmd); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestCancelPermissionRequest_NonPending(t *testing.T) {
	// Re-cancel by the requester surfaces NotPending (not NotFound).
	t.Parallel()

	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup

	submitH := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(),
		func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
	out, _ := submitH.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor:                 submitterActor(t),
		TenantID:              requester.TenantID(),
		RequesterMembershipID: requester.ID(),
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:                "need to onboard 5 users for monthly sales drive",
	})

	cancelH := command.NewCancelPermissionRequestHandler(fakeUoW{}, &fakeAuthorityLock{}, reqs, fixedTimeFn())
	if err := cancelH.Handle(t.Context(), command.CancelPermissionRequestCommand{
		TenantID:              requester.TenantID(),
		RequestID:             out.RequestID,
		RequesterMembershipID: requester.ID(),
	}); err != nil {
		t.Fatalf("first Cancel: %v", err)
	}

	err := cancelH.Handle(t.Context(), command.CancelPermissionRequestCommand{
		TenantID:              requester.TenantID(),
		RequestID:             out.RequestID,
		RequesterMembershipID: requester.ID(),
	})
	if !errors.Is(err, command.ErrPermissionRequestNotPending) {
		t.Fatalf("err = %v, want ErrPermissionRequestNotPending", err)
	}
}

// A cancel decides how a request ended, so it takes the same tenant authority
// lock as approve and deny (hierarchy round 6, I2); a refused cancel (someone
// else's request) took it too and changed nothing.
func TestCancelPermissionRequest_TakesTheTenantAuthorityLock(t *testing.T) {
	t.Parallel()
	reqs := newFakePermissionRequestRepo()
	mems := newFakeMembershipRepoForPermReq()
	requester := freshMembershipForPermReq(t)
	_ = mems.Add(t.Context(), requester) // arch-test:ignore-err - test fixture setup
	submitH := command.NewRequestPermissionElevationHandler(reqs, mems, fixedTimeFn(), func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) })
	out, _ := submitH.Handle(t.Context(), command.RequestPermissionElevationCommand{
		Actor: submitterActor(t), TenantID: requester.TenantID(), RequesterMembershipID: requester.ID(),
		Permission: permission.FromConstant(permission.IdentityPermissions.Users.Update),
		Reason:     "need to onboard 5 users for monthly sales drive",
	})
	lock := &fakeAuthorityLock{}
	cancelH := command.NewCancelPermissionRequestHandler(fakeUoW{}, lock, reqs, fixedTimeFn())
	if err := cancelH.Handle(t.Context(), command.CancelPermissionRequestCommand{
		TenantID: requester.TenantID(), RequestID: out.RequestID, RequesterMembershipID: memberid.ID(ids.NewV7().String()),
	}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Fatalf("cross-caller err = %v, want not found", err)
	}
	if err := cancelH.Handle(t.Context(), command.CancelPermissionRequestCommand{
		TenantID: requester.TenantID(), RequestID: out.RequestID, RequesterMembershipID: requester.ID(),
	}); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if lock.calls != 2 {
		t.Fatalf("tenant authority lock taken %d times for two cancels, want 2", lock.calls)
	}
}
