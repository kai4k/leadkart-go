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

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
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
	TenantID      tenancy.ID
	MembershipID  memberid.ID
	Designation   string
	Department    string
	StatusMessage string
	// Mobile is the member's mobile as typed: nil leaves it as it is, "" clears it. Changing it is
	// the member's own or the Administrator tier's ([authority.Actor.MaySetMobile]).
	Mobile *string
	// Actor is built once by the port via query.AuthorityFrom; the zero value denies.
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
		// The profile first: the mobile folds into the one profile event it records.
		if err := m.UpdateProfile(cmd.Designation, cmd.Department, cmd.StatusMessage, now); err != nil {
			return err
		}
		return setMobile(actor, m, target, cmd.Mobile, now)
	})
	if errors.Is(err, membership.ErrNotFound) {
		return ErrUserNotFound
	}
	return translateAuthorityWrite("update_user_profile", err)
}

// ----- SetEmployment -------------------------------------------------------

// SetEmploymentCommand records a member's joining date (zero clears it) and employment type.
type SetEmploymentCommand struct {
	TenantID       tenancy.ID
	MembershipID   memberid.ID
	JoinedOn       time.Time
	EmploymentType membership.EmploymentType
	// Actor is built once by the port via query.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// SetEmploymentHandler writes the employment record.
type SetEmploymentHandler struct{ w authorityWriter }

// NewSetEmploymentHandler wires the handler.
func NewSetEmploymentHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) SetEmploymentHandler {
	return SetEmploymentHandler{w: newAuthorityWriter("NewSetEmploymentHandler", uow, lock, m, r, p, now)}
}

// Handle writes under the tenant lock. Another member's record needs rank over them, as their
// profile does; the route's identity.users.employment.manage gates everyone.
func (h SetEmploymentHandler) Handle(ctx context.Context, cmd SetEmploymentCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("set_employment: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return errors.New("set_employment: membership id required")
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
		return m.RecordEmployment(cmd.JoinedOn, cmd.EmploymentType, now)
	})
	if errors.Is(err, membership.ErrNotFound) {
		return ErrUserNotFound
	}
	return translateAuthorityWrite("set_employment", err)
}

// ----- Departures: switch off and mark as left (ADR 0079) ------------------

// departure is what the two ways out of a company share: the policy and the credential step.
type departure struct {
	w            authorityWriter
	emailChanges EmailChangeLeavers
}

// newDeparture builds the shared half of a departure handler. The leavers are required (a
// departure that skipped them would leave the person's email-change request pending, for staff to
// apply under a company they no longer act in): a zero value panics.
func newDeparture(name string, uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, l login.Repository, newStamp func() person.SecurityStamp, leavers EmailChangeLeavers, now func() time.Time) departure {
	if leavers.c.requests == nil {
		panic("command: " + name + " the email-change leavers required")
	}
	return departure{w: newAuthorityWriter(name, uow, lock, m, r, p, now).rotating(name, l, newStamp), emailChanges: leavers}
}

// mayDeactivate is the departure policy: rank over the member, and the last-owner guard (the owner
// set is loaded when the target is an owner, the only case the policy reads it). Only an Active
// owner whose person can act counts as another owner: an Inactive owner cannot sign in.
func (d departure) mayDeactivate(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, target authority.Member, now time.Time) error {
	var owners []authority.Member
	if target.IsOwner() {
		var err error
		if owners, err = d.w.facts.owners(ctx, tenantID, now); err != nil {
			return err
		}
	}
	return actor.MayDeactivate(target, owners)
}

// settle is the credential step of a departure that changed m (no event, nothing to settle), in
// its transaction (ADR 0079, pre-flight F1 as amended). The person's pending email-change request
// in this company always ends ([departure.cancelRequest]): it belongs to the company it was asked
// in, whose admins can no longer decide it once the person may sign in elsewhere, and the
// cancellation is tenant-scoped, so another company's request stays. The membership's login (ADR
// 0079 amendment: a login is (company, email)) ends its still-valid temporary password (ADR 0078,
// review ACR-C2: whoever was told it cannot sign in with it) and rotates its stamp, in one write;
// this company's refresh families end with the departure's event. The person's logins and
// sessions in other companies are untouched.
func (d departure) settle(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, m *membership.Membership, reason string, now time.Time) error {
	if !m.HasPendingEvents() {
		return nil
	}
	if err := d.cancelRequest(ctx, tenantID, actor, m.PersonID(), now); err != nil {
		return err
	}
	err := d.w.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
		l.ExpireTemporaryPassword(now)
		return true, l.RotateSecurityStamp(reason, d.w.newStamp(), now)
	})
	if err != nil {
		return fmt.Errorf("departure: settle the login: %w", err)
	}
	return nil
}

// cancelRequest cancels the departing person's pending email-change request in this company
// (requester_left), attributed to the acting member only when the actor acts as a member of the
// company (an impersonation session's membership is synthetic, review ACR-M12).
func (d departure) cancelRequest(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, personID person.ID, now time.Time) error {
	var by memberid.ID
	if actor.ActsAsMemberOf(tenantID) {
		by = actor.MembershipID()
	}
	return d.emailChanges.CancelForLeaver(ctx, tenantID, personID, by, now)
}

// ----- SwitchOffUser ---------------------------------------------------------

// SwitchOffUserCommand switches an Active member off (ADR 0079): still with the company (manager
// links, reports, leads, tasks and reminders stay), unable to sign in to it, no hand-over. Reason
// MUST be non-empty per `data-retention.md` audit canon.
type SwitchOffUserCommand struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Reason       string
	// Actor is built once by the port via query.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// SwitchOffUserHandler runs the switch-off.
type SwitchOffUserHandler struct{ departure }

// NewSwitchOffUserHandler wires the handler. `now` nil → time.Now. The leavers are required, as
// for [NewMarkMemberLeftHandler].
func NewSwitchOffUserHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, l login.Repository, newStamp func() person.SecurityStamp, leavers EmailChangeLeavers, now func() time.Time) SwitchOffUserHandler {
	return SwitchOffUserHandler{newDeparture("NewSwitchOffUserHandler", uow, lock, m, r, p, l, newStamp, leavers, now)}
}

// Handle decides [authority.Actor.MayDeactivate] under the tenant lock (rank, the ownership gate,
// the last Active owner), then dispatches to [membership.Membership.SwitchOff] and settles the
// person's credential ([departure.settle]). A switched-off member is the no-op it is in the
// domain; a member who has left is [membership.ErrLeft] (409 user_left: reactivate them).
func (h SwitchOffUserHandler) Handle(ctx context.Context, cmd SwitchOffUserCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("switch_off_user: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return errors.New("switch_off_user: membership id required")
	}
	if !cmd.Actor.Valid() {
		return authority.ErrNoAuthority
	}
	now := h.w.now()
	err := h.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
		if err := h.mayDeactivate(ctx, cmd.TenantID, actor, target, now); err != nil {
			return err
		}
		if err := m.SwitchOff(cmd.Reason, now); err != nil {
			return err
		}
		return h.settle(ctx, cmd.TenantID, actor, m, "switched_off", now)
	})
	return translateAuthorityWrite("switch_off_user", err)
}

// ----- MarkMemberLeft --------------------------------------------------------

// MarkMemberLeftCommand marks an Active or Inactive member as left (ADR 0077, 0079): an
// ex-employee whose work is handed over. Reason MUST be non-empty per `data-retention.md` audit
// canon.
type MarkMemberLeftCommand struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Reason       string
	// Actor is built once by the port via query.AuthorityFrom; the zero value denies.
	Actor authority.Actor
	// Handover is what the admin chose for the leaver's work and reports (ADR 0077). Nil, or a
	// handler built without [HandoverDeps], marks the member as left and moves nothing.
	Handover *HandoverRequest
	// LeadReach and TaskReach are the caller's write scope for leads and tasks (the port reads them
	// from the caller's permissions, as the member picker does): the work never goes outside them
	// (ADR 0076 W5). The zero value reaches only the caller themself.
	LeadReach membership.HandoverReach
	TaskReach membership.HandoverReach
}

// MarkMemberLeftHandler runs the departure with hand-over.
type MarkMemberLeftHandler struct {
	departure
	handover *HandoverDeps
}

// NewMarkMemberLeftHandler wires the handler. `now` is the explicit
// time source per the clock-injection refactor. Nil → time.Now. The leavers are required
// (a departure that skipped them would leave the leaver's email-change request pending, for
// staff to apply under a company they left): a zero value panics.
func NewMarkMemberLeftHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, l login.Repository, newStamp func() person.SecurityStamp, leavers EmailChangeLeavers, now func() time.Time) MarkMemberLeftHandler {
	return MarkMemberLeftHandler{departure: newDeparture("NewMarkMemberLeftHandler", uow, lock, m, r, p, l, newStamp, leavers, now)}
}

// decide is the policy and the state change of one departure, shared by the plain path and the
// handover path. The policy runs first (LVR-I1): a caller who may not mark the member as left, or
// the company's last owner, is answered as such before any plan is resolved. plan, when set, is
// resolved only then, for a member who is still with the company (Active or Inactive), and rides
// the event the departure records (ADR 0079).
func (h MarkMemberLeftHandler) decide(ctx context.Context, cmd MarkMemberLeftCommand, actor authority.Actor, m *membership.Membership, target authority.Member, now time.Time,
	plan func(ctx context.Context, actor authority.Actor, m *membership.Membership) (membership.HandoverPlan, error)) error {
	if err := h.mayDeactivate(ctx, cmd.TenantID, actor, target, now); err != nil {
		return err
	}
	var p membership.HandoverPlan
	if plan != nil && m.Status().IsCurrent() {
		var err error
		if p, err = plan(ctx, actor, m); err != nil {
			return err
		}
	}
	if err := m.MarkLeft(cmd.Reason, p, now); err != nil {
		return err
	}
	return h.settle(ctx, cmd.TenantID, actor, m, "deactivated", now)
}

// Handle decides [authority.Actor.MayDeactivate] under the tenant lock (the
// owner set is loaded when the target is an owner, the only case the policy
// reads it), then dispatches to [membership.Membership.MarkLeft].
func (h MarkMemberLeftHandler) Handle(ctx context.Context, cmd MarkMemberLeftCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("mark_member_left: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return errors.New("mark_member_left: membership id required")
	}
	if !cmd.Actor.Valid() {
		return authority.ErrNoAuthority
	}
	now := h.w.now()
	if cmd.Handover == nil || h.handover == nil {
		err := h.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
			return h.decide(ctx, cmd, actor, m, target, now, nil)
		})
		return translateAuthorityWrite("mark_member_left", err)
	}
	// The whole departure under the authority lock, in one transaction (ADR 0077): the policy
	// decides first (rank, the last owner), then the plan is resolved and validated on the member
	// the status change already holds (a refusal writes nothing), the status changes with the plan on
	// its event, the leaver's pending permission requests are cancelled, their reports move, and the
	// handover row is written. The leads and tasks move later, from the outbox. A member who has
	// left already is the no-op it always was and carries no handover.
	// The steps below each take the authority lock themselves (the status change through updateMember,
	// the reports through TransferReports); their units of work join this one, so the lock is taken
	// again in the same transaction and everything commits or rolls back together.
	joined := h
	joined.w.uow = joiningUnitOfWork{h.w.uow}
	return translateAuthorityWrite("mark_member_left", h.w.locked(ctx, cmd.TenantID, cmd.Actor, now, func(ctx context.Context, _ authority.Actor) error {
		var plan membership.HandoverPlan
		waiting := 0
		if err := joined.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
			return h.decide(ctx, cmd, actor, m, target, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership) (membership.HandoverPlan, error) {
				p, err := h.resolveHandover(ctx, cmd, actor, m, now)
				if err != nil {
					return membership.HandoverPlan{}, err
				}
				// counted before the reports move: the requests of the leaver's reports are the ones waiting on them
				asked, err := h.handover.Requests.ListOldestPending(ctx, cmd.TenantID, permissionrequest.PendingFilter{ReportsTo: cmd.MembershipID}, 0, permissionrequest.HandoverCountWindow)
				if err != nil {
					return membership.HandoverPlan{}, fmt.Errorf("count requests waiting: %w", err)
				}
				plan, waiting = p, asked.Waiting
				return p, nil
			})
		}); err != nil || plan.IsZero() {
			return err
		}
		pending, err := h.handover.Requests.GetPendingForMembership(ctx, cmd.TenantID, cmd.MembershipID)
		if err != nil {
			return fmt.Errorf("list pending requests: %w", err)
		}
		for _, r := range pending {
			if err := h.w.decideRequest(ctx, h.handover.Requests, cmd.TenantID, r.ID(), func(loaded *permissionrequest.Request) (bool, error) {
				return true, loaded.CancelRequesterLeft(plan.ID, plan.RequestedBy, now)
			}); err != nil {
				return fmt.Errorf("cancel request %s: %w", r.ID(), err)
			}
		}
		moved, reportsTo, err := h.moveReports(ctx, cmd, plan)
		if err != nil {
			return err
		}
		// the requests still under the leaver are those of the reports that could not move (they wait on
		// the team lead); the rest went with the moved reports to their new manager (LVR-I8)
		kept, err := h.handover.Requests.ListOldestPending(ctx, cmd.TenantID, permissionrequest.PendingFilter{ReportsTo: cmd.MembershipID}, 0, permissionrequest.HandoverCountWindow)
		if err != nil {
			return fmt.Errorf("count requests kept: %w", err)
		}
		return h.handover.Store.Insert(ctx, HandoverRecord{
			RequestsWaitingMoved: max(waiting-kept.Waiting, 0), ID: plan.ID, TenantID: cmd.TenantID, MembershipID: cmd.MembershipID, RequestedBy: plan.RequestedBy,
			Reason: plan.Reason, WorkTo: plan.To, WorkTarget: plan.Target, ReportsTo: reportsTo,
			ReportsMoved: len(moved.Moved), ReportsSkipped: len(moved.Skipped), RequestsCancelled: len(pending),
			Lead: plan.Lead, MovedReports: moved.Moved, RequestsWaiting: waiting, OperatorPersonID: plan.OperatorPersonID, Plan: plan, At: now,
		})
	}))
}

// ----- ReactivateUser ------------------------------------------------------

// ReactivateUserCommand brings a member who has left back: Left → Active (ADR 0079; a
// switched-off member is activated instead, [ErrMemberNotLeft]).
//
// A reactivation issues the membership's login a fresh temporary password, whoever the person is
// (ADR 0079 amendment: a login is (company, email); their login in another company is untouched).
// The handler takes the person row lock ([lockReturning]), which orders two racing reactivations
// of one person (ADR 0079 dropped the unique index that used to).
type ReactivateUserCommand struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	// Actor is built once by the port via query.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// ReactivateUserResult is what a reactivation answers: the temporary password, shown once.
type ReactivateUserResult struct {
	TemporaryPassword string
}

// ErrMemberAlreadyActive means the member to reactivate is active already: nothing is
// reactivated and no temporary password is issued (an admin resets one instead). Wire
// shape: 409 user_already_active.
var ErrMemberAlreadyActive = errors.New("reactivate_user: the member is already active")

// ErrMemberNotLeft means the member to reactivate is switched off (Inactive), not left: the way
// back is activation (ADR 0079). Nothing is reactivated, no attempt is spent and no temporary
// password is issued. Wraps [membership.ErrNotLeft]. Wire shape: 409 user_not_left.
var ErrMemberNotLeft = fmt.Errorf("reactivate_user: the member is switched off, not left: %w", membership.ErrNotLeft)

// ReactivateUserHandler runs the reactivate flow.
//
// A reactivation gives a person back a company, and accounts are admin-managed (ADR 0078,
// re-review 2 RR2-C1): whatever credential the person last held may have been chosen or seen
// under another company's authority while they were away (a reset redeemed by that company's
// admin, then a password of the admin's choosing at the forced change), so it never signs in
// again. The reactivating admin is handed a fresh temporary password, exactly as by a reset:
// shown once, stored only as its Argon2id hash, must be changed, living the temporary-password
// lifetime; the login's stamp rotates and the company's refresh families end, in the
// reactivation's transaction ([joiningCredentials], the one step of every return to a company).
// It is decided like a reset ([authority.Actor.MayReturnMember]) and spends the same
// per-acting-person budget.
type ReactivateUserHandler struct {
	w       authorityWriter
	temp    temporaryPasswords
	joining joiningCredentials
}

// NewReactivateUserHandler wires the handler. logins (the member's login), families (the
// company's sessions the new password ends) and
// tenants (the company's password policy) are required: without them no temporary password
// could be issued, so the handler is never built. attempts is the per-acting-person budget, the
// admin password reset's (config admin_password_reset, the same instance as the resets'), and is
// required too (re-review 3 N5): an unbudgeted reactivation would mint temporary passwords and
// probe without limit. `now` nil → time.Now.
func NewReactivateUserHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository,
	logins login.Repository, newStamp func() person.SecurityStamp, families refreshtoken.Repository, tenants tenant.Repository, attempts AttemptLimiter, now func() time.Time,
) ReactivateUserHandler {
	if logins == nil || families == nil || tenants == nil || attempts == nil || newStamp == nil {
		panic("command: NewReactivateUserHandler logins, families, tenants and the attempt budget required")
	}
	return ReactivateUserHandler{w: newAuthorityWriter("NewReactivateUserHandler", uow, lock, m, r, p, now),
		temp: temporaryPasswords{tenants: tenants, attempts: attempts}, joining: joiningCredentials{logins: logins, families: families, newStamp: newStamp}}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h ReactivateUserHandler) WithArgonGate(g *argon2.Gate) ReactivateUserHandler {
	h.temp.gate = g
	return h
}

// WithTemporaryPasswordTTL sets how long the temporary password signs in (config
// identity.temporary_password_ttl); zero keeps [DefaultTemporaryPasswordTTL].
func (h ReactivateUserHandler) WithTemporaryPasswordTTL(d time.Duration) ReactivateUserHandler {
	h.temp.ttl = d
	return h
}

// Handle decides [authority.Actor.MayReturnMember] on the token's actor before an attempt is
// spent or a password hashed (the target-free half before the member is even read), then, under
// the tenant lock, on the fresh actor and the member as committed, and dispatches to
// [Membership.Reactivate] and [joiningCredentials.issue]. Answers the temporary password. An
// active member is [ErrMemberAlreadyActive] and a switched-off one [ErrMemberNotLeft]: no password is issued.
func (h ReactivateUserHandler) Handle(ctx context.Context, cmd ReactivateUserCommand) (ReactivateUserResult, error) {
	if cmd.TenantID.IsZero() {
		return ReactivateUserResult{}, errors.New("reactivate_user: tenant id required")
	}
	if cmd.MembershipID.IsZero() {
		return ReactivateUserResult{}, errors.New("reactivate_user: membership id required")
	}
	if !cmd.Actor.Valid() {
		return ReactivateUserResult{}, authority.ErrNoAuthority
	}
	if err := cmd.Actor.MayReturnMembersIn(cmd.TenantID); err != nil {
		return ReactivateUserResult{}, fmt.Errorf("reactivate_user: %w", err)
	}
	now := h.w.now()
	if err := h.precheck(ctx, cmd, now); err != nil {
		return ReactivateUserResult{}, err
	}
	if err := h.temp.spend(cmd.Actor); err != nil {
		return ReactivateUserResult{}, err
	}
	policy, err := h.temp.policy(ctx, cmd.TenantID)
	if err != nil {
		return ReactivateUserResult{}, err
	}
	temp, hash, err := h.temp.issue(ctx, policy)
	if err != nil {
		return ReactivateUserResult{}, err
	}
	joining := h.joining
	joining.ttl = h.temp.ttl
	err = h.w.updateMember(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
		if err := mayReturn(actor, m, target); err != nil {
			return err
		}
		if err := m.Reactivate(now); err != nil {
			return err
		}
		// The credential step takes the person row (FOR NO KEY UPDATE) before the status is
		// written and before this transaction can commit: the row a person-level change holds
		// from its membership check to its write (PersonChangeGuard), and the one lock order
		// of every return to a company (person row, then the membership; re-review 2 RR2-M4),
		// so a reactivation neither commits inside a guarded change nor deadlocks with a join
		// (TestHTTP_PersonChangeGuard_ReactivationCannotCommit...).
		if _, err := lockReturning(ctx, h.w.facts.persons, h.w.facts.memberships, m.PersonID(), email.Address{}); err != nil {
			return err
		}
		return joining.issue(ctx, m, hash, actor.OperatorPersonID(), now)
	})
	if err != nil {
		return ReactivateUserResult{}, translateAuthorityWrite("reactivate_user", err)
	}
	return ReactivateUserResult{TemporaryPassword: temp}, nil
}

// precheck decides the reactivation on the token's actor and the member as read now, before
// any attempt is spent or password hashed: a caller learns that the member is active only once
// they could reactivate them.
func (h ReactivateUserHandler) precheck(ctx context.Context, cmd ReactivateUserCommand, now time.Time) error {
	m, target, err := h.w.facts.memberByID(ctx, cmd.TenantID, cmd.MembershipID, now)
	if err != nil {
		return translateAuthorityWrite("reactivate_user", err)
	}
	return translateAuthorityWrite("reactivate_user", mayReturn(cmd.Actor, m, target))
}

// mayReturn is the reactivation decision on actor and member m: [authority.Actor.MayReturnMember],
// then the member's state: only a member who has left returns ([ErrMemberAlreadyActive] for an
// Active one, [ErrMemberNotLeft] for a switched-off one). The precheck runs it before any attempt
// is spent or password hashed.
func mayReturn(actor authority.Actor, m *membership.Membership, target authority.Member) error {
	if err := actor.MayReturnMember(target, m.PersonID()); err != nil {
		return err
	}
	switch m.Status() {
	case membership.StatusActive:
		return ErrMemberAlreadyActive
	case membership.StatusInactive:
		return ErrMemberNotLeft
	}
	return nil
}

// setMobile applies a profile write's mobile: nil changes nothing and asks no authority. Who sets the
// number decides whether it is admin-set (lane OW round 1, review I-2: [authority.Actor.MaySetMobile]
// answers it from the actor's tier). The number the member already holds asks the authority only to see
// whether an admin re-saving it endorses it; a refusal there is a resend that changes nothing, so a form
// that resends the whole profile stays the editor's to send.
func setMobile(actor authority.Actor, m *membership.Membership, target authority.Member, raw *string, now time.Time) error {
	if raw == nil {
		return nil
	}
	mobile, err := membership.ParseMobile(*raw)
	if err != nil {
		return err
	}
	byAdmin, err := actor.MaySetMobile(target)
	if mobile == m.Mobile() {
		if err != nil || !byAdmin {
			return nil
		}
		return m.ChangeMobile(mobile, now)
	}
	if err != nil {
		return err
	}
	if byAdmin {
		return m.ChangeMobile(mobile, now)
	}
	return m.ChangeOwnMobile(mobile, now)
}
