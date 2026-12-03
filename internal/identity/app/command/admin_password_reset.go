package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AdminResetPasswordCommand resets the password of member MembershipID of TenantID, decided
// by Actor from inside that company (ADR 0078).
type AdminResetPasswordCommand struct {
	TenantID     tenant.ID
	MembershipID membership.ID
	Actor        authority.Actor
}

// PlatformResetPasswordCommand resets the password of person PersonID, by LeadKart staff.
type PlatformResetPasswordCommand struct {
	PersonID person.ID
	Actor    authority.Actor
}

// AdminResetPasswordHandler is forgot-password without email (ADR 0078): an admin (or
// LeadKart staff) gets a temporary password, once, to hand over by call or chat. The
// person's password becomes it (stored only as its Argon2id hash), they must replace it
// at the next sign-in, their security stamp rotates and every refresh family ends, in ONE
// transaction. The person's PasswordResetByAdminEvent reaches the outbox (the audit: who,
// whom, when; never the value). Each actor has an attempt budget ([AttemptLimiter]).
type AdminResetPasswordHandler struct {
	guard    PersonChangeGuard
	staff    staffScope
	store    credentialStore
	tenants  tenant.Repository
	gate     *argon2.Gate
	attempts AttemptLimiter
	now      func() time.Time
}

// NewAdminResetPasswordHandler wires the handler. `now` nil → time.Now.
func NewAdminResetPasswordHandler(guard PersonChangeGuard, memberships membership.Repository, persons person.Repository,
	families refreshtoken.Repository, tenants tenant.Repository, uow pg.UnitOfWork, now func() time.Time,
) AdminResetPasswordHandler {
	if memberships == nil || persons == nil || families == nil || tenants == nil || uow == nil {
		panic("command: NewAdminResetPasswordHandler memberships, persons, families, tenants and uow required")
	}
	if now == nil {
		now = time.Now
	}
	return AdminResetPasswordHandler{
		guard: guard, staff: staffScope{memberships: memberships, uow: uow},
		store: credentialStore{persons: persons, families: families}, tenants: tenants, now: now,
	}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h AdminResetPasswordHandler) WithArgonGate(g *argon2.Gate) AdminResetPasswordHandler {
	h.gate = g
	return h
}

// WithAttemptLimiter bounds the resets per acting admin (config admin_password_reset).
// Nil = unlimited (tests only).
func (h AdminResetPasswordHandler) WithAttemptLimiter(l AttemptLimiter) AdminResetPasswordHandler {
	h.attempts = l
	return h
}

// Handle resets the member's password and answers the temporary password.
func (h AdminResetPasswordHandler) Handle(ctx context.Context, cmd AdminResetPasswordCommand) (string, error) {
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return "", ErrUserNotFound
	}
	if err := h.spend(cmd.Actor); err != nil {
		return "", err
	}
	policy, err := h.policy(ctx, cmd.TenantID)
	if err != nil {
		return "", err
	}
	temp, hash, err := h.temporary(ctx, policy)
	if err != nil {
		return "", err
	}
	now := h.now()
	err = h.guard.RunCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor,
		func(ctx context.Context, actor authority.Actor, id person.ID) error {
			return h.store.applyPassword(ctx, id, hash, actor.OperatorPersonID(), now)
		})
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	return temp, nil
}

// HandlePlatform resets the person's password by LeadKart staff and answers the temporary
// password; it meets the policy of every company the person is active in.
func (h AdminResetPasswordHandler) HandlePlatform(ctx context.Context, cmd PlatformResetPasswordCommand) (string, error) {
	if cmd.PersonID.IsZero() {
		return "", ErrPersonNotFound
	}
	// Staff only, before any work (the route holds the platform gate; the policy decides again).
	if !cmd.Actor.IsPlatformOperator() && !cmd.Actor.IsSuperUser() {
		return "", authority.ErrNoAuthority
	}
	if err := h.spend(cmd.Actor); err != nil {
		return "", err
	}
	active, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID)
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	policy := tenant.DefaultPasswordPolicy()
	for _, m := range active {
		p, err := h.policy(ctx, m.TenantID())
		if err != nil {
			return "", err
		}
		if p.MinLength() > policy.MinLength() {
			policy = p
		}
	}
	temp, hash, err := h.temporary(ctx, policy)
	if err != nil {
		return "", err
	}
	now := h.now()
	err = h.staff.tx(ctx, func(ctx context.Context) error {
		return h.store.applyPassword(ctx, cmd.PersonID, hash, cmd.Actor.OperatorPersonID(), now)
	})
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	return temp, nil
}

// spend takes one reset from the acting admin's budget.
func (h AdminResetPasswordHandler) spend(actor authority.Actor) error {
	key := actor.OperatorPersonID().String()
	if key == "" {
		key = actor.MembershipID().String()
	}
	return spendAttempt(h.attempts, key)
}

// policy is the tenant's effective password policy (the default when the row is gone).
func (h AdminResetPasswordHandler) policy(ctx context.Context, id tenant.ID) (tenant.PasswordPolicy, error) {
	tn, err := h.tenants.GetByID(ctx, id)
	switch {
	case err == nil:
		return tn.Settings().EffectivePasswordPolicy(), nil
	case errors.Is(err, tenant.ErrNotFound):
		return tenant.DefaultPasswordPolicy(), nil
	default:
		return tenant.PasswordPolicy{}, fmt.Errorf("admin_password_reset: load tenant: %w", err)
	}
}

// temporary makes the temporary password for policy and its Argon2id hash, before any
// transaction is open (hashing holds no lock).
func (h AdminResetPasswordHandler) temporary(ctx context.Context, policy tenant.PasswordPolicy) (string, person.PasswordHash, error) {
	temp, err := newTemporaryPassword(policy.MinLength())
	if err != nil {
		return "", person.PasswordHash{}, err
	}
	if err := policy.Check(temp); err != nil {
		return "", person.PasswordHash{}, fmt.Errorf("admin_password_reset: temporary password refused by policy: %w", err)
	}
	encoded, err := h.gate.Hash(argon2.WithAuthenticated(ctx), temp)
	if err != nil {
		return "", person.PasswordHash{}, fmt.Errorf("admin_password_reset: hash: %w", err)
	}
	hash, err := person.NewPasswordHash(encoded)
	if err != nil {
		return "", person.PasswordHash{}, fmt.Errorf("admin_password_reset: wrap hash: %w", err)
	}
	return temp, hash, nil
}
