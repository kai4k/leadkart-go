package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// ChangeUserEmailCommand sets the sign-in email of member MembershipID of TenantID
// directly, decided by Actor from inside that company (ADR 0078).
type ChangeUserEmailCommand struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Email        email.Address
	Actor        authority.Actor
}

// ChangePersonEmailCommand sets the sign-in email of person PersonID, by LeadKart staff.
type ChangePersonEmailCommand struct {
	PersonID person.ID
	Email    email.Address
	Actor    authority.Actor
}

// ChangeUserEmailHandler is a company admin's direct email edit (ADR 0078): no request,
// audited by the membership's MovedToPersonEvent in the outbox (old and new address, who). A
// login is (company, email) (ADR 0079 amendment, goal 5): in ONE transaction the membership
// moves to the person with the new address (created when there is none; [ErrEmailTaken] when
// that person is already a member of the company, [ErrStaffEmail] for LeadKart staff's), its
// login moves with it and its stamp rotates, the old person's sessions in the company end and
// their pending email-change request there, if any, is cancelled (email_changed). Their other
// companies keep the old address. The member is told in their inbox. The caller's authority is decided before an attempt is
// spent or the address looked up; each acting person has an attempt budget (the
// email-change limit: `email_taken` is no unlimited oracle, review ACR-I1).
type ChangeUserEmailHandler struct {
	guard    PersonChangeGuard
	store    credentialStore
	attempts AttemptLimiter
	now      func() time.Time
}

// NewChangeUserEmailHandler wires the handler. attempts bounds the edits per acting person
// (config email_change) and is required (re-review 4 R4): without it `email_taken` would be an
// unlimited address oracle, so the handler is never built.
// newPersonID mints the person the membership moves to when the new address has none.
func NewChangeUserEmailHandler(guard PersonChangeGuard, memberships membership.Repository, persons person.Repository, logins login.Repository, newStamp func() person.SecurityStamp,
	families refreshtoken.Repository, requests emailchange.Repository, attempts AttemptLimiter, now func() time.Time, newPersonID func() person.ID,
) ChangeUserEmailHandler {
	if memberships == nil || persons == nil || logins == nil || families == nil || requests == nil || attempts == nil || newPersonID == nil {
		panic("command: NewChangeUserEmailHandler memberships, persons, logins, families, requests, the attempt budget and newPersonID required")
	}
	if now == nil {
		panic("command: NewChangeUserEmailHandler now required")
	}
	w := newAuthorityWriter("NewChangeUserEmailHandler", guard.w.uow, guard.w.lock, memberships, guard.w.facts.roles, persons, now)
	return ChangeUserEmailHandler{guard: guard, store: newCredentialStore(persons, logins, families, requests, newStamp).moving(w, newPersonID),
		attempts: attempts, now: now}
}

// Handle changes the member's email.
func (h ChangeUserEmailHandler) Handle(ctx context.Context, cmd ChangeUserEmailCommand) error {
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return ErrUserNotFound
	}
	self, err := h.guard.PrecheckCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor)
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	if err := spendAttempt(h.attempts, actingKey(cmd.Actor)); err != nil {
		return err
	}
	if err := h.store.precheckMove(ctx, cmd.TenantID, self, cmd.Email, staffTenantOf(cmd.Actor)); err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	now := h.now()
	err = h.guard.RunCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor,
		func(ctx context.Context, actor authority.Actor, m *membership.Membership) error {
			// The pending request is the old person's, cancelled before the move.
			if err := h.store.cancelPending(ctx, cmd.TenantID, m.PersonID(), actor.MembershipID(), now); err != nil {
				return err
			}
			return h.store.moveEmail(ctx, m, cmd.Email, membership.EmailMove{By: actor.OperatorPersonID()}, staffTenantOf(actor), now)
		})
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	return nil
}

// ChangePersonEmailHandler is the staff email edit (ADR 0078), through the platform
// surface: the person's address changes in every company (a rename: every login of theirs
// rotates its stamp and every session ends); the person's first active membership (by company)
// is told in its inbox; a pending request in any company is cancelled. The person row is written before the
// request row, the one lock order of every credential change (review ACR-M5).
type ChangePersonEmailHandler struct {
	staff    staffScope
	store    credentialStore
	attempts AttemptLimiter
	now      func() time.Time
}

// NewChangePersonEmailHandler wires the handler. attempts bounds the edits per acting person and
// is required (re-review 4 R4), as for [NewChangeUserEmailHandler].
func NewChangePersonEmailHandler(guard PersonChangeGuard, memberships membership.Repository, persons person.Repository, logins login.Repository, newStamp func() person.SecurityStamp,
	families refreshtoken.Repository, requests emailchange.Repository, attempts AttemptLimiter, now func() time.Time,
) ChangePersonEmailHandler {
	if memberships == nil || persons == nil || logins == nil || families == nil || requests == nil || attempts == nil {
		panic("command: NewChangePersonEmailHandler memberships, persons, logins, families, requests and the attempt budget required")
	}
	if now == nil {
		panic("command: NewChangePersonEmailHandler now required")
	}
	return ChangePersonEmailHandler{staff: staffScope{memberships: memberships, guard: guard},
		store: newCredentialStore(persons, logins, families, requests, newStamp), attempts: attempts, now: now}
}

// Handle changes the person's email.
func (h ChangePersonEmailHandler) Handle(ctx context.Context, cmd ChangePersonEmailCommand) error {
	if cmd.PersonID.IsZero() {
		return ErrPersonNotFound
	}
	// Staff only (the route holds the platform gate; the policy decides again).
	if !cmd.Actor.IsPlatformOperator() && !cmd.Actor.IsSuperUser() {
		return authority.ErrNoAuthority
	}
	current, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID)
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	if err := spendAttempt(h.attempts, actingKey(cmd.Actor)); err != nil {
		return err
	}
	how := person.EmailChange{By: cmd.Actor.OperatorPersonID()}
	if active := activeOf(current); len(active) > 0 {
		first := firstByTenant(active)
		how.NotifyTenantID, how.NotifyMembershipID = first.TenantID().String(), first.ID().String()
	}
	now := h.now()
	err = h.staff.run(ctx, cmd.Actor, cmd.PersonID, func(ctx context.Context, held []*membership.Membership) error {
		if err := h.store.renameEmail(ctx, cmd.PersonID, cmd.Email, how, held, now); err != nil {
			return err
		}
		return h.store.cancelPending(ctx, "", cmd.PersonID, "", now)
	})
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	return nil
}

// firstByTenant is the membership of the lowest tenant id: a stable pick of the company
// notified when the person is Active in several (ADR 0079).
func firstByTenant(ms []*membership.Membership) *membership.Membership {
	first := ms[0]
	for _, m := range ms[1:] {
		if m.TenantID().String() < first.TenantID().String() {
			first = m
		}
	}
	return first
}

// actingKey is the attempt-budget key of an acting caller: the person behind the call, or
// their membership when it is unknown.
func actingKey(actor authority.Actor) string {
	if key := actor.OperatorPersonID().String(); key != "" {
		return key
	}
	return actor.MembershipID().String()
}
