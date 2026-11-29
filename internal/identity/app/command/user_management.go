// User management = per-tenant Membership lifecycle.
//
// Naming note: in LeadKart's HTTP vocabulary "user" maps to a
// [membership.Membership] (per-tenant context), not [person.Person]
// (global identity). The split mirrors Auth0 Organizations + Microsoft
// Entra ID per `multi-tenancy.md` "Identity model".
//
// Per ADR 0062 every command here carries the TenantID explicitly —
// the HTTP layer projects it from the JWT before constructing the
// command. Repository methods bind it onto the SQL adapter's
// app.tenant_id GUC for RLS; the fake filters by it.

package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- Sentinel ------------------------------------------------------------

// ErrUserNotFound surfaces when the membership ID has no row in the
// caller's tenant — collapses "wrong tenant" + "doesn't exist" into
// one error to defeat membership-id enumeration across tenants.
var ErrUserNotFound = errors.New("user: not found")

// ----- UpdateUserProfile ---------------------------------------------------

// UpdateUserProfileCommand updates the per-Membership profile fields
// (designation, department, free-text status message). Person-level
// fields (FirstName, LastName) move via a separate endpoint per the
// `messaging.md` Person/Membership event split.
type UpdateUserProfileCommand struct {
	TenantID      tenant.ID
	MembershipID  membership.ID
	Designation   string
	Department    string
	StatusMessage string
	// Actor is built once by the port via authn.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// UpdateUserProfileHandler runs the profile update.
type UpdateUserProfileHandler struct{ w authorityWriter }

// NewUpdateUserProfileHandler wires the handler. `now` is the explicit
// time source per the clock-injection refactor. Nil → time.Now.
func NewUpdateUserProfileHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) UpdateUserProfileHandler {
	return UpdateUserProfileHandler{w: newAuthorityWriter("NewUpdateUserProfileHandler", uow, lock, m, r, p, now)}
}

// Handle dispatches to [Membership.UpdateProfile] under the tenant lock. A
// member editing their OWN profile is unchanged; editing ANOTHER member's
// profile is an authority decision ([authority.Actor.MayActOn]: the caller must
// strictly outrank them, owners may act on owners), so identity.users.update
// alone no longer lets an HR manager rewrite an owner's profile. No stamp is
// rotated: a profile edit changes no authority.
func (h UpdateUserProfileHandler) Handle(ctx context.Context, cmd UpdateUserProfileCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("update_user_profile: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return errors.New("update_user_profile: membership id required")
	}
	if !cmd.Actor.Valid() {
		return authority.ErrNoAuthority
	}
	now := h.w.now()
	err := h.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(_ context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
		if target.ID() != actor.MembershipID() {
			if err := actor.MayActOn(target); err != nil {
				return err
			}
		}
		return m.UpdateProfile(cmd.Designation, cmd.Department, cmd.StatusMessage, now)
	})
	if errors.Is(err, membership.ErrNotFound) {
		return ErrUserNotFound
	}
	return translateAuthorityWrite("update_user_profile", err)
}

// ----- DeactivateUser ------------------------------------------------------

// DeactivateUserCommand transitions an Active Membership to Inactive.
// Reason MUST be non-empty per `data-retention.md` audit canon.
//
// DB-enforced single-Active-Membership invariant: deactivating frees
// the Person to be Active in another tenant (sequential job change).
type DeactivateUserCommand struct {
	TenantID     tenant.ID
	MembershipID membership.ID
	Reason       string
	// Actor is built once by the port via authn.AuthorityFrom; the zero value denies.
	Actor authority.Actor
	// Handover is what the admin chose for the leaver's work and reports (ADR 0077). Nil, or a
	// handler built without [HandoverDeps], deactivates and moves nothing.
	Handover *HandoverRequest
}

// DeactivateUserHandler runs the deactivate flow.
type DeactivateUserHandler struct {
	w        authorityWriter
	handover *HandoverDeps
}

// NewDeactivateUserHandler wires the handler. `now` is the explicit
// time source per the clock-injection refactor. Nil → time.Now.
func NewDeactivateUserHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) DeactivateUserHandler {
	return DeactivateUserHandler{w: newAuthorityWriter("NewDeactivateUserHandler", uow, lock, m, r, p, now)}
}

// decide is the policy and the state change of one deactivation, shared by the plain path and the
// handover path (which carries plan on the event it records).
func (h DeactivateUserHandler) decide(ctx context.Context, cmd DeactivateUserCommand, actor authority.Actor, m *membership.Membership, target authority.Member, plan membership.HandoverPlan, now time.Time) error {
	var owners []authority.Member
	if target.IsOwner() {
		var err error
		if owners, err = h.w.facts.owners(ctx, cmd.TenantID, now); err != nil {
			return err
		}
	}
	if err := actor.MayDeactivate(target, owners); err != nil {
		return err
	}
	if err := m.DeactivateWithHandover(cmd.Reason, plan, now); err != nil {
		return err
	}
	return h.w.rotateStampIfChanged(ctx, m, "deactivated", now)
}

// Handle decides [authority.Actor.MayDeactivate] under the tenant lock (the
// owner set is loaded when the target is an owner, the only case the policy
// reads it), then dispatches to [Membership.Deactivate].
func (h DeactivateUserHandler) Handle(ctx context.Context, cmd DeactivateUserCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("deactivate_user: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return errors.New("deactivate_user: membership id required")
	}
	if !cmd.Actor.Valid() {
		return authority.ErrNoAuthority
	}
	now := h.w.now()
	if cmd.Handover == nil || h.handover == nil {
		err := h.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
			return h.decide(ctx, cmd, actor, m, target, membership.HandoverPlan{}, now)
		})
		return translateAuthorityWrite("deactivate_user", err)
	}
	// The whole deactivation under the authority lock, in one transaction (ADR 0077): the plan is
	// resolved and validated first (a refusal writes nothing), then the status changes with the
	// plan on its event, the leaver's pending permission requests are cancelled, their reports
	// move, and the handover row is written. The leads and tasks move later, from the outbox. A
	// member already inactive deactivates as the no-op it always was and carries no handover.
	// The steps below each take the authority lock themselves (the status change through updateMember,
	// the reports through TransferReports); their units of work join this one, so the lock is taken
	// again in the same transaction and everything commits or rolls back together.
	joined := h
	joined.w.uow = joiningUnitOfWork{h.w.uow}
	return translateAuthorityWrite("deactivate_user", h.w.locked(ctx, cmd.TenantID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor) error {
		leaverM, leaver, err := h.w.facts.memberByID(ctx, cmd.TenantID, cmd.MembershipID, now)
		if err != nil {
			return err
		}
		var plan membership.HandoverPlan
		waiting := 0
		if leaver.IsActive() {
			if plan, err = h.resolveHandover(ctx, cmd, actor, leaverM, now); err != nil {
				return err
			}
			// counted before the reports move: the requests of the leaver's reports are the ones waiting on them
			asked, err := h.handover.Requests.ListOldestPending(ctx, cmd.TenantID, permissionrequest.PendingFilter{ReportsTo: cmd.MembershipID}, 0, 500)
			if err != nil {
				return fmt.Errorf("count requests waiting: %w", err)
			}
			waiting = asked.Waiting
		}
		if err := joined.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
			return h.decide(ctx, cmd, actor, m, target, plan, now)
		}); err != nil || plan.IsZero() {
			return err
		}
		reason := handoverReason(cmd.Reason)
		pending, err := h.handover.Requests.GetPendingForMembership(ctx, cmd.TenantID, cmd.MembershipID)
		if err != nil {
			return fmt.Errorf("list pending requests: %w", err)
		}
		for _, r := range pending {
			if err := h.w.decideRequest(ctx, h.handover.Requests, cmd.TenantID, r.ID(), func(loaded *permissionrequest.Request) (bool, error) {
				return true, loaded.CancelRequesterLeft(now)
			}); err != nil {
				return fmt.Errorf("cancel request %s: %w", r.ID(), err)
			}
		}
		moved, reportsTo, err := h.moveReports(ctx, cmd, plan, reason)
		if err != nil {
			return err
		}
		return h.handover.Store.Insert(ctx, HandoverRecord{
			ID: plan.ID, TenantID: cmd.TenantID, MembershipID: cmd.MembershipID, RequestedBy: plan.RequestedBy,
			Reason: reason, WorkTo: plan.To, WorkTarget: plan.Target, ReportsTo: reportsTo,
			ReportsMoved: len(moved.Moved), ReportsSkipped: len(moved.Skipped), RequestsCancelled: len(pending),
			Lead: plan.Lead, MovedReports: moved.Moved, RequestsWaiting: waiting, OperatorPersonID: plan.OperatorPersonID, At: now,
		})
	}))
}

// ----- ReactivateUser ------------------------------------------------------

// ReactivateUserCommand transitions Inactive → Active.
//
// Caller-side invariant: the underlying Person MUST NOT have an
// Active Membership in another tenant (single-Active-Membership rule
// per `multi-tenancy.md` "Identity model"). Aggregate enforces basic
// state-machine; partial unique index enforces global invariant; this
// handler surfaces the partial-index race as a generic 422 via
// ErrInvalid.
type ReactivateUserCommand struct {
	TenantID     tenant.ID
	MembershipID membership.ID
	// Actor is built once by the port via authn.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// ErrPersonActiveElsewhere surfaces when reactivating a membership would give
// its person a second ACTIVE membership (the uq_memberships_person_active
// invariant: a person is active in at most one company). Wire shape: 409
// person_active_elsewhere.
var ErrPersonActiveElsewhere = errors.New("reactivate_user: the person already has an active membership in another company")

// ReactivateUserHandler runs the reactivate flow.
type ReactivateUserHandler struct{ w authorityWriter }

// NewReactivateUserHandler wires the handler. `now` is the explicit
// time source per the clock-injection refactor. Nil → time.Now.
func NewReactivateUserHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) ReactivateUserHandler {
	return ReactivateUserHandler{w: newAuthorityWriter("NewReactivateUserHandler", uow, lock, m, r, p, now)}
}

// Handle decides [authority.Actor.MayReactivate] (MayActOn, plus the ownership
// gate when the target is an owner) under the tenant lock and dispatches to
// [Membership.Reactivate]. Idempotent — already-Active
// returns nil without an event.
func (h ReactivateUserHandler) Handle(ctx context.Context, cmd ReactivateUserCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("reactivate_user: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return errors.New("reactivate_user: membership id required")
	}
	if !cmd.Actor.Valid() {
		return authority.ErrNoAuthority
	}
	now := h.w.now()
	err := h.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
		if err := actor.MayReactivate(target); err != nil {
			return err
		}
		if err := m.Reactivate(now); err != nil {
			return err
		}
		// The stamp rotation takes the person row (FOR NO KEY UPDATE) before this
		// transaction can commit: the same row a person-level change holds from its
		// membership check to its write (PersonChangeGuard), so a reactivation
		// cannot commit in between. Removing the rotation reopens that race
		// (TestE2E_PersonChangeGuard_ReactivationCannotCommit...).
		return h.w.rotateStampIfChanged(ctx, m, "reactivated", now)
	})
	if errors.Is(err, membership.ErrAlreadyActive) {
		return ErrPersonActiveElsewhere
	}
	return translateAuthorityWrite("reactivate_user", err)
}
