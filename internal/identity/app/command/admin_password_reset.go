package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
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
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Actor        authority.Actor
}

// PlatformResetPasswordCommand resets the password of person PersonID, by LeadKart staff, on
// the logins of MembershipIDs (ADR 0079 amendment: a login is (company, email); the reset page
// lists the person's current companies, all ticked by default). Empty means every current
// membership of the person; an id that is not one is [ErrUserNotFound].
type PlatformResetPasswordCommand struct {
	PersonID      person.ID
	MembershipIDs []memberid.ID
	Actor         authority.Actor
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
	return temporaryPasswordExpiry(t.ttl, now)
}

// policy is the tenant's effective password policy (the default when the row is gone).
func (t temporaryPasswords) policy(ctx context.Context, id tenancy.ID) (tenant.PasswordPolicy, error) {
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
// gets a temporary password, once, to hand over by call or chat. The member's login in the
// company (ADR 0079 amendment: a login is (company, email)) becomes it (stored only as its
// Argon2id hash), it signs in until its expiry, they must replace it at the next sign-in, the
// email's sign-in lockout is cleared, the login's stamp rotates and the person's refresh families
// in the company end, in ONE transaction. Their logins and sessions in other companies are
// untouched, so the reset is never refused for them. The login's PasswordResetByAdminEvent
// reaches the outbox (the audit: who, whom, when; never the value). The caller's authority is
// decided before an attempt is spent or a hash made (review ACR-M3).
type AdminResetPasswordHandler struct {
	guard PersonChangeGuard
	store credentialStore
	temp  temporaryPasswords
	now   func() time.Time
}

// NewAdminResetPasswordHandler wires the handler.
func NewAdminResetPasswordHandler(guard PersonChangeGuard, persons person.Repository, logins login.Repository, newStamp func() person.SecurityStamp, families refreshtoken.Repository,
	tenants tenant.Repository, attempts AttemptLimiter, now func() time.Time,
) AdminResetPasswordHandler {
	if persons == nil || logins == nil || families == nil || tenants == nil || attempts == nil {
		panic("command: NewAdminResetPasswordHandler persons, logins, families, tenants and the attempt budget required")
	}
	if now == nil {
		panic("command: NewAdminResetPasswordHandler now required")
	}
	return AdminResetPasswordHandler{guard: guard, store: newCredentialStore(persons, logins, families, nil, newStamp),
		temp: temporaryPasswords{tenants: tenants, attempts: attempts}, now: now}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h AdminResetPasswordHandler) WithArgonGate(g *argon2.Gate) AdminResetPasswordHandler {
	h.temp.gate = g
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
		func(ctx context.Context, actor authority.Actor, m *membership.Membership) error {
			return h.store.applyPassword(ctx, m, hash, actor.OperatorPersonID(), h.temp.expiresAt(now), now)
		})
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	return temp, nil
}

// PlatformResetPasswordHandler is the staff reset (ADR 0078): LeadKart staff reset any
// person's password through the platform surface, on the logins of the companies chosen (every
// current one by default; ADR 0079 amendment), all to one temporary password that meets the
// policy of each of those companies. Otherwise as [AdminResetPasswordHandler].
type PlatformResetPasswordHandler struct {
	staff staffScope
	store credentialStore
	temp  temporaryPasswords
	now   func() time.Time
}

// NewPlatformResetPasswordHandler wires the handler. attempts bounds the resets per acting person
// (config admin_password_reset, shared with the company admin's) and is required (re-review 4
// R4): an unbudgeted reset would mint temporary passwords without limit.
func NewPlatformResetPasswordHandler(guard PersonChangeGuard, memberships membership.Repository, persons person.Repository, logins login.Repository, newStamp func() person.SecurityStamp,
	families refreshtoken.Repository, tenants tenant.Repository, attempts AttemptLimiter, now func() time.Time,
) PlatformResetPasswordHandler {
	if memberships == nil || persons == nil || logins == nil || families == nil || tenants == nil || attempts == nil {
		panic("command: NewPlatformResetPasswordHandler memberships, persons, logins, families, tenants and the attempt budget required")
	}
	if now == nil {
		panic("command: NewPlatformResetPasswordHandler now required")
	}
	return PlatformResetPasswordHandler{staff: staffScope{memberships: memberships, guard: guard},
		store: newCredentialStore(persons, logins, families, nil, newStamp), temp: temporaryPasswords{tenants: tenants, attempts: attempts}, now: now}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h PlatformResetPasswordHandler) WithArgonGate(g *argon2.Gate) PlatformResetPasswordHandler {
	h.temp.gate = g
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
	current, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID)
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	chosen, err := chosenMemberships(current, cmd.MembershipIDs)
	if err != nil {
		return "", err
	}
	if err := h.temp.spend(cmd.Actor); err != nil {
		return "", err
	}
	policy := tenant.DefaultPasswordPolicy()
	for _, m := range chosen {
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
	err = h.staff.run(ctx, cmd.Actor, cmd.PersonID, func(ctx context.Context, held []*membership.Membership) error {
		reset, err := chosenMemberships(held, cmd.MembershipIDs)
		if err != nil {
			return err
		}
		// The password was made under the policies of the companies chosen from the first read.
		if !sameMemberships(chosen, reset) {
			return ErrPersonMembershipsChanging
		}
		for _, m := range reset {
			if err := h.store.applyPassword(ctx, m, hash, cmd.Actor.OperatorPersonID(), h.temp.expiresAt(now), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("admin_password_reset: %w", err)
	}
	return temp, nil
}

// sameMemberships reports whether a and b (no repeats) name the same memberships.
func sameMemberships(a, b []*membership.Membership) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(x *membership.Membership) bool {
		return !slices.ContainsFunc(b, func(y *membership.Membership) bool { return x.ID() == y.ID() })
	})
}

// chosenMemberships is the memberships of current named by ids, in current's order; every one of
// current when ids is empty. An id not in current is [ErrUserNotFound]; a person with no current
// membership has no login to reset ([ErrUserNotFound]).
func chosenMemberships(current []*membership.Membership, ids []memberid.ID) ([]*membership.Membership, error) {
	if len(current) == 0 {
		return nil, ErrUserNotFound
	}
	if len(ids) == 0 {
		return current, nil
	}
	var out []*membership.Membership
	for _, m := range current {
		if slices.Contains(ids, m.ID()) {
			out = append(out, m)
		}
	}
	for _, id := range ids {
		if !slices.ContainsFunc(out, func(m *membership.Membership) bool { return m.ID() == id }) {
			return nil, ErrUserNotFound
		}
	}
	return out, nil
}
