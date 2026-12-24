package permissionrequest_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"strings"
	"testing"
	"time"
)

// fixedClock returns a stable wall-clock for deterministic tests.
func fixedClock() time.Time {
	return time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
}

// validNew constructs a baseline valid request — every test starts from this.
func validNew(t *testing.T) *permissionrequest.Request {
	t.Helper()
	r, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		7,
		"need to onboard 5 users for monthly sales drive",
		fixedClock(),
	)
	if err != nil {
		t.Fatalf("permissionrequest.New baseline: %v", err)
	}
	return r
}

func TestNew_RejectsShortReason(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		7,
		"short",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestNew_RejectsLongReason(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		7,
		strings.Repeat("x", permissionrequest.MaxReasonLength+1),
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestNew_RejectsZeroDuration(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		0,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidDuration) {
		t.Fatalf("err = %v, want ErrInvalidDuration", err)
	}
}

func TestNew_RejectsExcessiveDuration(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		permissionrequest.MaxDurationDays+1,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidDuration) {
		t.Fatalf("err = %v, want ErrInvalidDuration", err)
	}
}

func TestNew_RecordsRequestedEvent(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev, ok := events[0].(permissionrequest.RequestedEvent)
	if !ok {
		t.Fatalf("event type = %T, want RequestedEvent", events[0])
	}
	if ev.RequestID != r.ID() {
		t.Errorf("event RequestID = %v want %v", ev.RequestID, r.ID())
	}
	if ev.Permission != permission.IdentityPermissions.Users.Create {
		t.Errorf("event Permission = %q want %q", ev.Permission, permission.IdentityPermissions.Users.Create)
	}
}

// ----- New: invariant boundaries --------------------------------------------

func TestNew_RejectsZeroID(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(""),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		7,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestNew_RejectsZeroTenantID(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(""),
		memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		7,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestNew_RejectsZeroRequesterMembershipID(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(""),
		permission.FromConstant(permission.IdentityPermissions.Users.Create),
		7,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestNew_RejectsNilPermission(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		nil,
		7,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestNew_RejectsPermissionNotInCatalogue(t *testing.T) {
	t.Parallel()
	// permission.Create succeeds for charset-valid input even when the
	// name isn't in the closed-set catalogue — gives us a synthetic
	// Permission whose IsKnown returns false.
	rogue, err := permission.Create("rogue.synthetic.permission")
	if err != nil {
		t.Fatalf("synthesise rogue permission: %v", err)
	}
	if permission.IsKnown(rogue.Name()) {
		t.Fatalf("setup assumption violated: %q in catalogue", rogue.Name())
	}
	_, err = permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String()),
		rogue,
		7,
		"need elevated access for the rollout this week",
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrPermissionNotRequestable) {
		t.Fatalf("err = %v, want ErrPermissionNotRequestable", err)
	}
}

func TestNew_DurationBoundaries(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		days int
	}{
		{"min boundary", permissionrequest.MinDurationDays},
		{"max boundary", permissionrequest.MaxDurationDays},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := permissionrequest.New(
				permissionrequest.ID(ids.NewV7().String()),
				tenancy.ID(ids.NewV7().String()),
				memberid.ID(ids.NewV7().String()),
				permission.FromConstant(permission.IdentityPermissions.Users.Create),
				tc.days,
				"need elevated access for the rollout this week",
				fixedClock(),
			)
			if err != nil {
				t.Fatalf("New(%d days): %v", tc.days, err)
			}
			if got := r.DurationDays(); got != tc.days {
				t.Errorf("DurationDays = %d, want %d", got, tc.days)
			}
		})
	}
}

// ----- Approve: invariant boundaries ----------------------------------------

func TestApprove_RejectsZeroApproverID(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	err := r.Approve(memberid.ID(""), "", uuid.New(), fixedClock(), fixedClock())
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestApprove_RejectsLongDecisionReason(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	err := r.Approve(
		memberid.ID(ids.NewV7().String()),
		strings.Repeat("x", permissionrequest.MaxDecisionReasonLength+1),
		uuid.New(),
		fixedClock(),
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestApprove_HappyPath_ApprovedEventCarriesExpiresAtAndAt(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	expiresAt := fixedClock().Add(7 * 24 * time.Hour)
	at := fixedClock().Add(time.Minute)
	if err := r.Approve(approver, "looks fine", uuid.New(), expiresAt, at); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev, ok := events[0].(permissionrequest.ApprovedEvent)
	if !ok {
		t.Fatalf("event type = %T, want ApprovedEvent", events[0])
	}
	if !ev.ExpiresAt.Equal(expiresAt.UTC()) {
		t.Errorf("ev.ExpiresAt = %v, want %v", ev.ExpiresAt, expiresAt.UTC())
	}
	if !ev.At.Equal(at.UTC()) {
		t.Errorf("ev.At = %v, want %v", ev.At, at.UTC())
	}
}

// ----- Deny: invariant boundaries -------------------------------------------

func TestDeny_RejectsZeroApproverID(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	err := r.Deny(memberid.ID(""), "scope too broad", fixedClock())
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestDeny_RejectsSelfDeny(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	err := r.Deny(r.RequesterMembershipID(), "withdrawing", fixedClock())
	if !errors.Is(err, permissionrequest.ErrSelfApproval) {
		t.Fatalf("err = %v, want ErrSelfApproval", err)
	}
}

func TestDeny_RejectsLongDecisionReason(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	err := r.Deny(
		memberid.ID(ids.NewV7().String()),
		strings.Repeat("x", permissionrequest.MaxDecisionReasonLength+1),
		fixedClock(),
	)
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

// ----- State matrix: 6 missing cells ----------------------------------------

// transitionStateMachine drives a fresh request to the given terminal
// state. Centralised so the table-driven matrix test below is concise.
func driveToState(t *testing.T, target permissionrequest.State) *permissionrequest.Request {
	t.Helper()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	switch target {
	case permissionrequest.StateApproved:
		if err := r.Approve(approver, "ok", uuid.New(), fixedClock(), fixedClock()); err != nil {
			t.Fatalf("drive Approve: %v", err)
		}
	case permissionrequest.StateDenied:
		if err := r.Deny(approver, "scope too broad", fixedClock()); err != nil {
			t.Fatalf("drive Deny: %v", err)
		}
	case permissionrequest.StateCancelled:
		if err := r.Cancel(fixedClock()); err != nil {
			t.Fatalf("drive Cancel: %v", err)
		}
	}
	_ = r.PullEvents()
	return r
}

func TestStateMatrix_NonPendingTransitionsRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		from permissionrequest.State
		act  func(*testing.T, *permissionrequest.Request) error
	}{
		{
			"Approved → Deny",
			permissionrequest.StateApproved,
			func(t *testing.T, r *permissionrequest.Request) error {
				t.Helper()
				return r.Deny(memberid.ID(ids.NewV7().String()), "scope too broad", fixedClock())
			},
		},
		{
			"Approved → Cancel",
			permissionrequest.StateApproved,
			func(_ *testing.T, r *permissionrequest.Request) error {
				return r.Cancel(fixedClock())
			},
		},
		{
			"Denied → Approve",
			permissionrequest.StateDenied,
			func(t *testing.T, r *permissionrequest.Request) error {
				t.Helper()
				return r.Approve(
					memberid.ID(ids.NewV7().String()),
					"reversing", uuid.New(), fixedClock(), fixedClock(),
				)
			},
		},
		{
			"Denied → Deny",
			permissionrequest.StateDenied,
			func(t *testing.T, r *permissionrequest.Request) error {
				t.Helper()
				return r.Deny(memberid.ID(ids.NewV7().String()), "double-deny", fixedClock())
			},
		},
		{
			"Denied → Cancel",
			permissionrequest.StateDenied,
			func(_ *testing.T, r *permissionrequest.Request) error {
				return r.Cancel(fixedClock())
			},
		},
		{
			"Cancelled → Approve",
			permissionrequest.StateCancelled,
			func(t *testing.T, r *permissionrequest.Request) error {
				t.Helper()
				return r.Approve(
					memberid.ID(ids.NewV7().String()),
					"reversing", uuid.New(), fixedClock(), fixedClock(),
				)
			},
		},
		{
			"Cancelled → Deny",
			permissionrequest.StateCancelled,
			func(t *testing.T, r *permissionrequest.Request) error {
				t.Helper()
				return r.Deny(memberid.ID(ids.NewV7().String()), "scope too broad", fixedClock())
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := driveToState(t, tc.from)
			err := tc.act(t, r)
			if !errors.Is(err, permissionrequest.ErrNotPending) {
				t.Fatalf("err = %v, want ErrNotPending", err)
			}
		})
	}
}

// ----- Misc round-trip + drain ----------------------------------------------

func TestUnmarshalFromDB_RoundTripsEveryField(t *testing.T) {
	t.Parallel()
	overrideID := uuid.New()
	approver := memberid.ID(ids.NewV7().String())
	requester := memberid.ID(ids.NewV7().String())
	tID := tenancy.ID(ids.NewV7().String())
	rID := permissionrequest.ID(ids.NewV7().String())
	createdAt := fixedClock()
	updatedAt := fixedClock().Add(2 * time.Minute)
	decidedAt := fixedClock().Add(time.Minute)
	expiresAt := fixedClock().Add(7 * 24 * time.Hour)

	snap := permissionrequest.Snapshot{
		ID:                    rID,
		TenantID:              tID,
		RequesterMembershipID: requester,
		Permission:            permission.FromConstant(permission.IdentityPermissions.Users.Create),
		DurationDays:          7,
		Reason:                "audit reason that meets the floor length",
		State:                 permissionrequest.StateApproved,
		ApproverMembershipID:  approver,
		DecidedAt:             decidedAt,
		DecisionReason:        "looks fine",
		GrantedOverrideID:     overrideID,
		ExpiresAt:             expiresAt,
		CreatedAt:             createdAt,
		UpdatedAt:             updatedAt,
	}
	r := permissionrequest.UnmarshalFromDB(snap)
	if r.ID() != rID {
		t.Errorf("ID = %v, want %v", r.ID(), rID)
	}
	if r.TenantID() != tID {
		t.Errorf("TenantID = %v", r.TenantID())
	}
	if r.RequesterMembershipID() != requester {
		t.Errorf("RequesterMembershipID = %v", r.RequesterMembershipID())
	}
	if r.Permission().Name() != permission.IdentityPermissions.Users.Create {
		t.Errorf("Permission = %q", r.Permission().Name())
	}
	if r.DurationDays() != 7 {
		t.Errorf("DurationDays = %d", r.DurationDays())
	}
	if r.Reason() != "audit reason that meets the floor length" {
		t.Errorf("Reason = %q", r.Reason())
	}
	if r.State() != permissionrequest.StateApproved {
		t.Errorf("State = %s", r.State())
	}
	if r.ApproverMembershipID() != approver {
		t.Errorf("ApproverMembershipID = %v", r.ApproverMembershipID())
	}
	if !r.DecidedAt().Equal(decidedAt) {
		t.Errorf("DecidedAt = %v, want %v", r.DecidedAt(), decidedAt)
	}
	if r.DecisionReason() != "looks fine" {
		t.Errorf("DecisionReason = %q", r.DecisionReason())
	}
	if r.GrantedOverrideID() != overrideID {
		t.Errorf("GrantedOverrideID = %v", r.GrantedOverrideID())
	}
	if !r.ExpiresAt().Equal(expiresAt) {
		t.Errorf("ExpiresAt = %v, want %v", r.ExpiresAt(), expiresAt)
	}
	if !r.CreatedAt().Equal(createdAt) {
		t.Errorf("CreatedAt = %v, want %v", r.CreatedAt(), createdAt)
	}
	if !r.UpdatedAt().Equal(updatedAt) {
		t.Errorf("UpdatedAt = %v, want %v", r.UpdatedAt(), updatedAt)
	}
	// Unmarshal MUST NOT replay events.
	if evs := r.PullEvents(); len(evs) != 0 {
		t.Errorf("PullEvents after Unmarshal = %d, want 0", len(evs))
	}
}

func TestPullEvents_DrainsAndClears(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	first := r.PullEvents()
	if len(first) != 1 {
		t.Fatalf("first PullEvents = %d, want 1", len(first))
	}
	second := r.PullEvents()
	if second != nil {
		t.Errorf("second PullEvents = %v, want nil", second)
	}
}

func TestApprove_TransitionsToApproved(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	expiresAt := fixedClock().Add(7 * 24 * time.Hour)

	if err := r.Approve(approver, "looks fine", uuid.New(), expiresAt, fixedClock()); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if r.State() != permissionrequest.StateApproved {
		t.Errorf("State = %s, want approved", r.State())
	}
	if !r.IsTerminal() {
		t.Error("IsTerminal should be true after Approve")
	}
	if r.ApproverMembershipID() != approver {
		t.Errorf("ApproverMembershipID = %v, want %v", r.ApproverMembershipID(), approver)
	}
	if !r.ExpiresAt().Equal(expiresAt.UTC()) {
		t.Errorf("ExpiresAt = %v, want %v", r.ExpiresAt(), expiresAt.UTC())
	}
}

func TestApprove_RejectsSelfApproval(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	// approverID == requesterID
	err := r.Approve(r.RequesterMembershipID(), "", uuid.New(), fixedClock(), fixedClock())
	if !errors.Is(err, permissionrequest.ErrSelfApproval) {
		t.Fatalf("err = %v, want ErrSelfApproval", err)
	}
}

func TestApprove_RejectsNonPending(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	// First approval — succeeds.
	if err := r.Approve(approver, "", uuid.New(), fixedClock(), fixedClock()); err != nil {
		t.Fatalf("first Approve: %v", err)
	}
	// Second approval on already-Approved row.
	err := r.Approve(approver, "", uuid.New(), fixedClock(), fixedClock())
	if !errors.Is(err, permissionrequest.ErrNotPending) {
		t.Fatalf("err = %v, want ErrNotPending", err)
	}
}

func TestApprove_RecordsApprovedEvent(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	expiresAt := fixedClock().Add(7 * 24 * time.Hour)
	_ = r.Approve(approver, "ok", uuid.New(), expiresAt, fixedClock()) // arch-test:ignore-err - test fixture setup
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev, ok := events[0].(permissionrequest.ApprovedEvent)
	if !ok {
		t.Fatalf("event type = %T, want ApprovedEvent", events[0])
	}
	if ev.ApproverMembershipID != approver {
		t.Errorf("event ApproverMembershipID = %v, want %v", ev.ApproverMembershipID, approver)
	}
}

func TestDeny_RejectsEmptyReason(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	err := r.Deny(approver, "", fixedClock())
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestDeny_TransitionsToDenied(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	approver := memberid.ID(ids.NewV7().String())
	if err := r.Deny(approver, "scope too broad", fixedClock()); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	if r.State() != permissionrequest.StateDenied {
		t.Errorf("State = %s, want denied", r.State())
	}
	if !r.IsTerminal() {
		t.Error("IsTerminal should be true after Deny")
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if _, ok := events[0].(permissionrequest.DeniedEvent); !ok {
		t.Fatalf("event type = %T, want DeniedEvent", events[0])
	}
}

func TestCancel_OnlyAllowedOnPending(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	if err := r.Cancel(fixedClock()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if r.State() != permissionrequest.StateCancelled {
		t.Errorf("State = %s, want cancelled", r.State())
	}
	// Second Cancel should fail-loud per ADR 0055.
	err := r.Cancel(fixedClock())
	if !errors.Is(err, permissionrequest.ErrNotPending) {
		t.Fatalf("err = %v, want ErrNotPending", err)
	}
}

// LVR-M8: a request cancelled by its requester's deactivation carries a typed cause, and its event names
// the hand-over and the admin who deactivated (the audit trail's link); a withdrawn request has neither.
func TestCancelRequesterLeft_TypedCauseAndTheHandoverOnTheEvent(t *testing.T) {
	t.Parallel()
	r := validNew(t)
	_ = r.PullEvents()
	admin, handover := memberid.ID(ids.NewV7().String()), ids.NewV7().String()
	if err := r.CancelRequesterLeft(handover, admin, fixedClock()); err != nil {
		t.Fatalf("CancelRequesterLeft: %v", err)
	}
	if r.CancelCause() != permissionrequest.CancelCauseRequesterLeft || r.State() != permissionrequest.StateCancelled {
		t.Fatalf("cause %q state %s", r.CancelCause(), r.State())
	}
	evs := r.PullEvents()
	ev, ok := evs[0].(permissionrequest.CancelledEvent)
	if len(evs) != 1 || !ok || ev.Cause != permissionrequest.CancelCauseRequesterLeft || ev.HandoverID != handover || ev.CancelledBy != admin {
		t.Fatalf("event %+v", evs)
	}
	withdrawn := validNew(t)
	_ = withdrawn.PullEvents()
	if err := withdrawn.Cancel(fixedClock()); err != nil {
		t.Fatal(err)
	}
	if withdrawn.CancelCause() != "" || withdrawn.PullEvents()[0].(permissionrequest.CancelledEvent).Cause != "" {
		t.Fatal("a withdrawn request has no cause")
	}
}

func TestIsTerminal_TrueForApprovedDeniedCancelled(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		state permissionrequest.State
		want  bool
	}{
		{"pending", permissionrequest.StatePending, false},
		{"approved", permissionrequest.StateApproved, true},
		{"denied", permissionrequest.StateDenied, true},
		{"cancelled", permissionrequest.StateCancelled, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.state.IsTerminal(); got != tc.want {
				t.Errorf("State(%q).IsTerminal() = %v, want %v", tc.state, got, tc.want)
			}
		})
	}
}

// TestNew_RefusesEveryNonRequestableName: tenant.admin and every
// platform-reserved name are conferred by role only; New is the single door
// every request goes through, so the refusal lives here.
func TestNew_RefusesEveryNonRequestableName(t *testing.T) {
	t.Parallel()
	refused := 0
	accepted := 0
	for _, p := range permission.All() {
		_, err := permissionrequest.New(
			permissionrequest.ID(ids.NewV7().String()),
			tenancy.ID(ids.NewV7().String()),
			memberid.ID(ids.NewV7().String()),
			p, 7, "need elevated access for the rollout this week", fixedClock(),
		)
		if permission.IsRequestable(p.Name()) {
			accepted++
			if err != nil {
				t.Errorf("%s: requestable but refused: %v", p.Name(), err)
			}
			continue
		}
		refused++
		if !errors.Is(err, permissionrequest.ErrPermissionNotRequestable) {
			t.Errorf("%s: err = %v, want ErrPermissionNotRequestable", p.Name(), err)
		}
	}
	if refused == 0 || accepted == 0 {
		t.Fatalf("catalogue split is degenerate: refused=%d accepted=%d", refused, accepted)
	}
	for _, name := range []string{
		permission.IdentityPermissions.Meta.TenantAdmin,
		permission.IdentityPermissions.Platform.ImpersonationManage,
	} {
		_, err := permissionrequest.New(
			permissionrequest.ID(ids.NewV7().String()),
			tenancy.ID(ids.NewV7().String()),
			memberid.ID(ids.NewV7().String()),
			permission.FromConstant(name), 7, "need elevated access for the rollout this week", fixedClock(),
		)
		if !errors.Is(err, permissionrequest.ErrPermissionNotRequestable) {
			t.Errorf("%s: err = %v, want ErrPermissionNotRequestable", name, err)
		}
	}
}

// The reason is measured and stored after trimming (the same rule as the
// impersonation audit reason): padding never counts toward the minimum.
func TestNew_ReasonIsMeasuredAndStoredAfterTrimming(t *testing.T) {
	t.Parallel()
	mk := func(reason string) (*permissionrequest.Request, error) {
		return permissionrequest.New(
			permissionrequest.ID(ids.NewV7().String()),
			tenancy.ID(ids.NewV7().String()),
			memberid.ID(ids.NewV7().String()),
			permission.FromConstant(permission.IdentityPermissions.Users.View),
			7, reason, fixedClock())
	}
	for _, padded := range []string{"   abcd      ", strings.Repeat(" ", 12), "  abcdefghi  "} {
		if _, err := mk(padded); !errors.Is(err, permissionrequest.ErrInvalidRequest) {
			t.Errorf("reason %q: err = %v, want ErrInvalidRequest", padded, err)
		}
	}
	r, err := mk("   need access for the audit   ")
	if err != nil {
		t.Fatal(err)
	}
	if r.Reason() != "need access for the audit" {
		t.Errorf("stored reason = %q, want it trimmed", r.Reason())
	}
	// the floor counts characters, not bytes: these are 3 bytes each
	if _, err := mk(strings.Repeat("क", 9)); !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Errorf("9 characters: err = %v, want ErrInvalidRequest", err)
	}
	if _, err := mk(strings.Repeat("क", 10)); err != nil {
		t.Errorf("10 characters: %v", err)
	}
}

func newWithReason(reason string) (*permissionrequest.Request, error) {
	return permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create), 7, reason, fixedClock())
}

// The column checks length(reason) between 10 and 1024 characters. A 10-character
// Hindi reason is 30 bytes; a 7-character one is 21 bytes and must be a domain
// refusal, not a CHECK violation (a 500).
func TestReason_IsCountedInCharacters(t *testing.T) {
	t.Parallel()
	if _, err := newWithReason(strings.Repeat("अ", permissionrequest.MinReasonLength)); err != nil {
		t.Errorf("a %d-character reason refused: %v", permissionrequest.MinReasonLength, err)
	}
	if _, err := newWithReason(strings.Repeat("अ", permissionrequest.MinReasonLength-1)); !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Errorf("a %d-character reason: err = %v, want ErrInvalidRequest", permissionrequest.MinReasonLength-1, err)
	}
	if _, err := newWithReason(strings.Repeat("अ", permissionrequest.MaxReasonLength)); err != nil {
		t.Errorf("a %d-character reason refused: %v", permissionrequest.MaxReasonLength, err)
	}
	if _, err := newWithReason(strings.Repeat("अ", permissionrequest.MaxReasonLength+1)); !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Errorf("a %d-character reason: err = %v, want ErrInvalidRequest", permissionrequest.MaxReasonLength+1, err)
	}
}

func TestDecisionReason_IsCountedInCharacters(t *testing.T) {
	t.Parallel()
	ok, over := strings.Repeat("अ", permissionrequest.MaxDecisionReasonLength), strings.Repeat("अ", permissionrequest.MaxDecisionReasonLength+1)
	approver := memberid.ID(ids.NewV7().String())
	r := validNew(t)
	if err := r.Approve(approver, over, uuid.New(), fixedClock(), fixedClock()); !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Errorf("approve with an over-long decision reason: err = %v", err)
	}
	if err := r.Approve(approver, ok, uuid.New(), fixedClock(), fixedClock()); err != nil {
		t.Errorf("approve with a %d-character decision reason: %v", permissionrequest.MaxDecisionReasonLength, err)
	}
	d := validNew(t)
	if err := d.Deny(approver, over, fixedClock()); !errors.Is(err, permissionrequest.ErrInvalidRequest) {
		t.Errorf("deny with an over-long decision reason: err = %v", err)
	}
	d = validNew(t)
	if err := d.Deny(approver, ok, fixedClock()); err != nil {
		t.Errorf("deny with a %d-character decision reason: %v", permissionrequest.MaxDecisionReasonLength, err)
	}
}

var rlo = string(rune(0x202e))

func requireInvalid(t *testing.T, err error, field string) {
	t.Helper()
	var he *humantext.Error
	if !errors.Is(err, permissionrequest.ErrInvalidRequest) || !errors.As(err, &he) || he.Field != field {
		t.Fatalf("err = %v, want ErrInvalidRequest + humantext.Error for %q", err, field)
	}
}

func TestNew_RefusesAReasonWithDirectionOverride(t *testing.T) {
	t.Parallel()
	_, err := permissionrequest.New(
		permissionrequest.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String()),
		permission.FromConstant(permission.IdentityPermissions.Users.Create), 7,
		"need to onboard "+rlo+"5 users for the sales drive", fixedClock())
	requireInvalid(t, err, "reason")
}

func TestApproveAndDeny_RefuseADecisionReasonWithControlCharacters(t *testing.T) {
	t.Parallel()
	approver := memberid.ID(ids.NewV7().String())
	requireInvalid(t, validNew(t).Approve(approver, "ok"+rlo+"fine", uuid.New(), fixedClock(), fixedClock()), "decision_reason")
	requireInvalid(t, validNew(t).Deny(approver, "scope\ntoo broad", fixedClock()), "decision_reason")
}
