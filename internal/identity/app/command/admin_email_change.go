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

// ChangeUserEmailHandler is an admin's direct email edit (ADR 0078): no request, audited
// by the person's EmailChangedEvent in the outbox (old and new address, who). In ONE
// transaction: the address is checked free and set, the security stamp rotates, every
// refresh family of the person ends (they sign in again everywhere with the new address)
// and the person's pending email-change request, if any, is cancelled (email_changed).
// The person's membership in the company is told in its inbox.
type ChangeUserEmailHandler struct {
	guard PersonChangeGuard
	staff staffScope
	store credentialStore
	now   func() time.Time
}

// NewChangeUserEmailHandler wires the handler. `now` nil → time.Now.
func NewChangeUserEmailHandler(guard PersonChangeGuard, memberships membership.Repository, persons person.Repository,
	families refreshtoken.Repository, requests emailchange.Repository, uow pg.UnitOfWork, now func() time.Time,
) ChangeUserEmailHandler {
	if memberships == nil || persons == nil || families == nil || requests == nil || uow == nil {
		panic("command: NewChangeUserEmailHandler memberships, persons, families, requests and uow required")
	}
	if now == nil {
		now = time.Now
	}
	return ChangeUserEmailHandler{
		guard: guard, staff: staffScope{memberships: memberships, uow: uow},
		store: credentialStore{persons: persons, families: families, requests: requests}, now: now,
	}
}

// Handle changes the member's email.
func (h ChangeUserEmailHandler) Handle(ctx context.Context, cmd ChangeUserEmailCommand) error {
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return ErrUserNotFound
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

// HandlePlatform changes the person's email by LeadKart staff. The person's first active
// membership (by company) is told in its inbox; a pending request in any company is
// cancelled.
func (h ChangeUserEmailHandler) HandlePlatform(ctx context.Context, cmd ChangePersonEmailCommand) error {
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

// firstByTenant is the membership of the lowest tenant id: a stable pick.
func firstByTenant(ms []*membership.Membership) *membership.Membership {
	first := ms[0]
	for _, m := range ms[1:] {
		if m.TenantID().String() < first.TenantID().String() {
			first = m
		}
	}
	return first
}
