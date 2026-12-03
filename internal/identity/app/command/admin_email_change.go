package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ChangeUserEmailCommand sets the sign-in email of member MembershipID of TenantID
// directly, decided by Actor from inside that company (ADR 0078).
type ChangeUserEmailCommand struct {
	TenantID     tenant.ID
	MembershipID membership.ID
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
// audited by the person's EmailChangedEvent in the outbox (old and new address, who). In
// ONE transaction: the address is checked free and set, the security stamp rotates, every
// refresh family of the person ends (they sign in again everywhere with the new address)
// and the person's pending email-change request, if any, is cancelled (email_changed). The
// member is told in their inbox. The caller's authority is decided before an attempt is
// spent or the address looked up; each acting person has an attempt budget (the
// email-change limit: `email_taken` is no unlimited oracle, review ACR-I1).
type ChangeUserEmailHandler struct {
	guard    PersonChangeGuard
	store    credentialStore
	attempts AttemptLimiter
	now      func() time.Time
}

// NewChangeUserEmailHandler wires the handler. `now` nil → time.Now.
func NewChangeUserEmailHandler(guard PersonChangeGuard, persons person.Repository, families refreshtoken.Repository,
	requests emailchange.Repository, now func() time.Time,
) ChangeUserEmailHandler {
	if persons == nil || families == nil || requests == nil {
		panic("command: NewChangeUserEmailHandler persons, families and requests required")
	}
	if now == nil {
		now = time.Now
	}
	return ChangeUserEmailHandler{guard: guard, store: newCredentialStore(persons, families, requests), now: now}
}

// WithAttemptLimiter bounds the edits per acting person (config email_change). Nil =
// unlimited (tests only).
func (h ChangeUserEmailHandler) WithAttemptLimiter(l AttemptLimiter) ChangeUserEmailHandler {
	h.attempts = l
	return h
}

// Handle changes the member's email.
func (h ChangeUserEmailHandler) Handle(ctx context.Context, cmd ChangeUserEmailCommand) error {
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return ErrUserNotFound
	}
	if _, err := h.guard.PrecheckCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor); err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	if err := spendAttempt(h.attempts, actingKey(cmd.Actor)); err != nil {
		return err
	}
	now := h.now()
	err := h.guard.RunCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor,
		func(ctx context.Context, actor authority.Actor, id person.ID) error {
			how := person.EmailChange{
				By: actor.OperatorPersonID(), NotifyTenantID: cmd.TenantID.String(), NotifyMembershipID: cmd.MembershipID.String(),
			}
			if err := h.store.applyEmail(ctx, id, cmd.Email, how, now); err != nil {
				return err
			}
			return h.store.cancelPending(ctx, cmd.TenantID, id, actor.MembershipID(), now)
		})
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	return nil
}

// ChangePersonEmailHandler is the staff email edit (ADR 0078), through the platform
// surface: the person's first active membership (by company) is told in its inbox; a
// pending request in any company is cancelled. The person row is written before the
// request row, the one lock order of every credential change (review ACR-M5).
type ChangePersonEmailHandler struct {
	staff    staffScope
	store    credentialStore
	attempts AttemptLimiter
	now      func() time.Time
}

// NewChangePersonEmailHandler wires the handler. `now` nil → time.Now.
func NewChangePersonEmailHandler(memberships membership.Repository, persons person.Repository, families refreshtoken.Repository,
	requests emailchange.Repository, uow pg.UnitOfWork, now func() time.Time,
) ChangePersonEmailHandler {
	if memberships == nil || persons == nil || families == nil || requests == nil || uow == nil {
		panic("command: NewChangePersonEmailHandler memberships, persons, families, requests and uow required")
	}
	if now == nil {
		now = time.Now
	}
	return ChangePersonEmailHandler{staff: staffScope{memberships: memberships, uow: uow},
		store: newCredentialStore(persons, families, requests), now: now}
}

// WithAttemptLimiter bounds the edits per acting person. Nil = unlimited (tests only).
func (h ChangePersonEmailHandler) WithAttemptLimiter(l AttemptLimiter) ChangePersonEmailHandler {
	h.attempts = l
	return h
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
	active, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID)
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	if err := spendAttempt(h.attempts, actingKey(cmd.Actor)); err != nil {
		return err
	}
	how := person.EmailChange{By: cmd.Actor.OperatorPersonID()}
	if len(active) > 0 {
		first := firstByTenant(active)
		how.NotifyTenantID, how.NotifyMembershipID = first.TenantID().String(), first.ID().String()
	}
	now := h.now()
	err = h.staff.tx(ctx, func(ctx context.Context) error {
		if err := h.store.applyEmail(ctx, cmd.PersonID, cmd.Email, how, now); err != nil {
			return err
		}
		return h.store.cancelPending(ctx, "", cmd.PersonID, "", now)
	})
	if err != nil {
		return fmt.Errorf("admin_email_change: %w", err)
	}
	return nil
}

// firstByTenant is the membership of the lowest tenant id: a stable pick. (A person is
// active in one company at most, uq_memberships_person_active, so it is that one.)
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
