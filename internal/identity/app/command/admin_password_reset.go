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

// DefaultTemporaryPasswordTTL is how long an admin-issued temporary password signs in when
// the configuration says nothing (ADR 0078, review ACR-C2; a default pending the owner).
const DefaultTemporaryPasswordTTL = 24 * time.Hour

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

// temporaryPasswords issues a temporary password: the acting person's attempt budget, the
// company's policy, the password and its Argon2id hash (made before any transaction is
// open: hashing holds no lock), and its lifetime.
type temporaryPasswords struct {
	tenants  tenant.Repository
	gate     *argon2.Gate
	attempts AttemptLimiter
	ttl      time.Duration
}

// spend takes one reset from the acting person's budget.
func (t temporaryPasswords) spend(actor authority.Actor) error {
	return spendAttempt(t.attempts, actingKey(actor))
}

// expiresAt is the end of a temporary password issued at now.
func (t temporaryPasswords) expiresAt(now time.Time) time.Time {
	if t.ttl <= 0 {
		return now.Add(DefaultTemporaryPasswordTTL)
	}
	return now.Add(t.ttl)
}

// policy is the tenant's effective password policy (the default when the row is gone).
func (t temporaryPasswords) policy(ctx context.Context, id tenant.ID) (tenant.PasswordPolicy, error) {
	tn, err := t.tenants.GetByID(ctx, id)
	switch {
	case err == nil:
		return tn.Settings().EffectivePasswordPolicy(), nil
	case errors.Is(err, tenant.ErrNotFound):
		return tenant.DefaultPasswordPolicy(), nil
	default:
		return tenant.PasswordPolicy{}, fmt.Errorf("admin_password_reset: load tenant: %w", err)
	}
}

// issue makes the temporary password for policy and its Argon2id hash.
func (t temporaryPasswords) issue(ctx context.Context, policy tenant.PasswordPolicy) (string, person.PasswordHash, error) {
	temp, err := newTemporaryPassword(policy.MinLength())
	if err != nil {
		return "", person.PasswordHash{}, err
	}
	if err := policy.Check(temp); err != nil {
		return "", person.PasswordHash{}, fmt.Errorf("admin_password_reset: temporary password refused by policy: %w", err)
	}
	encoded, err := t.gate.Hash(argon2.WithAuthenticated(ctx), temp)
	if err != nil {
		return "", person.PasswordHash{}, fmt.Errorf("admin_password_reset: hash: %w", err)
	}
	hash, err := person.NewPasswordHash(encoded)
	if err != nil {
		return "", person.PasswordHash{}, fmt.Errorf("admin_password_reset: wrap hash: %w", err)
	}
	return temp, hash, nil
}

// AdminResetPasswordHandler is forgot-password without email (ADR 0078): a company admin
// gets a temporary password, once, to hand over by call or chat. The person's password
// becomes it (stored only as its Argon2id hash), it signs in until its expiry, they must
// replace it at the next sign-in, the login lockout is cleared, their security stamp
// rotates and every refresh family ends, in ONE transaction. The person's
// PasswordResetByAdminEvent reaches the outbox (the audit: who, whom, when; never the
// value). The caller's authority is decided before an attempt is spent or a hash made
// (review ACR-M3).
type AdminResetPasswordHandler struct {
	guard PersonChangeGuard
	store credentialStore
	temp  temporaryPasswords
	now   func() time.Time
}

// NewAdminResetPasswordHandler wires the handler. `now` nil → time.Now.
func NewAdminResetPasswordHandler(guard PersonChangeGuard, persons person.Repository, families refreshtoken.Repository,
	tenants tenant.Repository, now func() time.Time,
) AdminResetPasswordHandler {
	if persons == nil || families == nil || tenants == nil {
		panic("command: NewAdminResetPasswordHandler persons, families and tenants required")
	}
	if now == nil {
		now = time.Now
	}
	return AdminResetPasswordHandler{guard: guard, store: newCredentialStore(persons, families, nil),
		temp: temporaryPasswords{tenants: tenants}, now: now}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h AdminResetPasswordHandler) WithArgonGate(g *argon2.Gate) AdminResetPasswordHandler {
	h.temp.gate = g
	return h
}

// WithAttemptLimiter bounds the resets per acting person (config admin_password_reset).
// Nil = unlimited (tests only).
func (h AdminResetPasswordHandler) WithAttemptLimiter(l AttemptLimiter) AdminResetPasswordHandler {
	h.temp.attempts = l
	return h
}

// WithTemporaryPasswordTTL sets how long the temporary password signs in (config
// identity.temporary_password_ttl); zero keeps [DefaultTemporaryPasswordTTL].
func (h AdminResetPasswordHandler) WithTemporaryPasswordTTL(d time.Duration) AdminResetPasswordHandler {
	h.temp.ttl = d
	return h
}

// Handle resets the member's password and answers the temporary password.
func (h AdminResetPasswordHandler) Handle(ctx context.Context, cmd AdminResetPasswordCommand) (string, error) {
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return "", ErrUserNotFound
	}
	if _, err := h.guard.PrecheckCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor); err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	if err := h.temp.spend(cmd.Actor); err != nil {
		return "", err
	}
	policy, err := h.temp.policy(ctx, cmd.TenantID)
	if err != nil {
		return "", err
	}
	temp, hash, err := h.temp.issue(ctx, policy)
	if err != nil {
		return "", err
	}
	now := h.now()
	err = h.guard.RunCredentialChange(ctx, cmd.TenantID, cmd.MembershipID, cmd.Actor,
		func(ctx context.Context, actor authority.Actor, id person.ID) error {
			return h.store.applyPassword(ctx, id, hash, actor.OperatorPersonID(), h.temp.expiresAt(now), now)
		})
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	return temp, nil
}

// PlatformResetPasswordHandler is the staff reset (ADR 0078): LeadKart staff reset any
// person's password through the platform surface; the temporary password meets the policy
// of every company the person is active in. Otherwise as [AdminResetPasswordHandler].
type PlatformResetPasswordHandler struct {
	staff staffScope
	store credentialStore
	temp  temporaryPasswords
	now   func() time.Time
}

// NewPlatformResetPasswordHandler wires the handler. `now` nil → time.Now.
func NewPlatformResetPasswordHandler(memberships membership.Repository, persons person.Repository, families refreshtoken.Repository,
	tenants tenant.Repository, uow pg.UnitOfWork, now func() time.Time,
) PlatformResetPasswordHandler {
	if memberships == nil || persons == nil || families == nil || tenants == nil || uow == nil {
		panic("command: NewPlatformResetPasswordHandler memberships, persons, families, tenants and uow required")
	}
	if now == nil {
		now = time.Now
	}
	return PlatformResetPasswordHandler{staff: staffScope{memberships: memberships, uow: uow},
		store: newCredentialStore(persons, families, nil), temp: temporaryPasswords{tenants: tenants}, now: now}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h PlatformResetPasswordHandler) WithArgonGate(g *argon2.Gate) PlatformResetPasswordHandler {
	h.temp.gate = g
	return h
}

// WithAttemptLimiter bounds the resets per acting person. Nil = unlimited (tests only).
func (h PlatformResetPasswordHandler) WithAttemptLimiter(l AttemptLimiter) PlatformResetPasswordHandler {
	h.temp.attempts = l
	return h
}

// WithTemporaryPasswordTTL sets how long the temporary password signs in; zero keeps
// [DefaultTemporaryPasswordTTL].
func (h PlatformResetPasswordHandler) WithTemporaryPasswordTTL(d time.Duration) PlatformResetPasswordHandler {
	h.temp.ttl = d
	return h
}

// Handle resets the person's password and answers the temporary password.
func (h PlatformResetPasswordHandler) Handle(ctx context.Context, cmd PlatformResetPasswordCommand) (string, error) {
	if cmd.PersonID.IsZero() {
		return "", ErrPersonNotFound
	}
	// Staff only, before any work (the route holds the platform gate; the policy decides again).
	if !cmd.Actor.IsPlatformOperator() && !cmd.Actor.IsSuperUser() {
		return "", authority.ErrNoAuthority
	}
	active, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID)
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	if err := h.temp.spend(cmd.Actor); err != nil {
		return "", err
	}
	policy := tenant.DefaultPasswordPolicy()
	for _, m := range active {
		p, err := h.temp.policy(ctx, m.TenantID())
		if err != nil {
			return "", err
		}
		if p.MinLength() > policy.MinLength() {
			policy = p
		}
	}
	temp, hash, err := h.temp.issue(ctx, policy)
	if err != nil {
		return "", err
	}
	now := h.now()
	err = h.staff.tx(ctx, func(ctx context.Context) error {
		return h.store.applyPassword(ctx, cmd.PersonID, hash, cmd.Actor.OperatorPersonID(), h.temp.expiresAt(now), now)
	})
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	return temp, nil
}
