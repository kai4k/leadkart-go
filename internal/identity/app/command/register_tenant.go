// Package command holds Identity CQRS command handlers.
//
// Per TDL Wild Workouts canonical layout (verified Nov 2025): each
// handler is a concrete struct with a single Handle method. Handlers
// are aggregated as fields on the Application facade in
// `internal/identity/app/app.go`; HTTP ports call
// `app.Commands.X.Handle(...)` directly.
//
// Handler IS the orchestrator. Multi-aggregate atomic writes happen
// inside the handler's `tx.WithinTx` closure — no service abstraction
// underneath. Per TDL "Introducing Clean Architecture": *"CQRS
// replaces service interfaces with concrete handler structs."* Wild
// Workouts handlers run 30-100 lines comfortably; that IS the canon.
package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/seed"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RegisterTenantCommand carries the validated input for the
// register-tenant use case — a brand-new pharma company onboarding
// to LeadKart.
type RegisterTenantCommand struct {
	Slug           slug.Slug
	LegalName      string
	DisplayName    string
	AdminEmail     email.Address
	AdminPassword  string
	AdminFirstName string
	AdminLastName  string
	// IssuedBy is the person behind the call (the operator registering the company), named on
	// the audit event when a returning owner's credential is replaced (re-review 2 RR2-M2).
	IssuedBy person.ID
}

// RegisterTenantResult carries the IDs of the three aggregates created
// during onboarding: Tenant, the admin Person, and the admin
// Membership that wires them together.
type RegisterTenantResult struct {
	TenantID     tenant.ID
	PersonID     person.ID
	MembershipID membership.ID
}

// ErrEmailHasActiveMembership — admin email already belongs to a
// Person who has an Active Membership in some tenant. The single-
// Active-Membership invariant per `multi-tenancy.md` blocks the
// onboard; the existing tenant must deactivate the Membership first
// (e.g. job change), then this Person can re-onboard to a new tenant.
var ErrEmailHasActiveMembership = errors.New(
	"register tenant: admin email already has an active membership elsewhere",
)

// RegisterTenantHandler orchestrates the three-aggregate registration
// flow: hashes the admin password, finds-or-creates the global Person
// aggregate, constructs Tenant + admin Membership, persists ALL THREE
// in ONE transaction, then seeds default roles + assigns CompanyOwner.
//
// No saga. The three writes live in one Identity bounded context +
// one DB; per TDL "if you feel you need a saga between three services,
// maybe merge them" (plan §G.H.4). Same-tx atomicity is the handler's
// job per TDL strict.
//
// Boundary discipline (ADR 0047): handler depends on the domain
// repository INTERFACES + [pg.UnitOfWork] only. No pgx, no pgxpool,
// no concrete adapter struct. The UnitOfWork stashes the active
// pgx.Tx in ctx; repository .Add automatically joins the surrounding
// tx via [pg.TxFromContext] — multi-aggregate atomicity preserved
// without leaking the driver into the handler.
type RegisterTenantHandler struct {
	uow             pg.UnitOfWork
	tenants         tenant.Repository
	persons         person.Repository
	memberships     membership.Repository
	roles           role.Repository
	now             func() time.Time
	newTenantID     func() tenant.ID
	newPersonID     func() person.ID
	newMembershipID func() membership.ID
	gate            *argon2.Gate
	breachChecker   passwordpolicy.Checker
	joining         joiningCredentials
}

// WithTemporaryPasswordTTL sets the lifetime of the owner's onboarding password, a brand-new
// person's and a returning person's (re-review 2 RR2-M6; config
// identity.temporary_password_ttl; zero keeps [DefaultTemporaryPasswordTTL]).
func (h RegisterTenantHandler) WithTemporaryPasswordTTL(ttl time.Duration) RegisterTenantHandler {
	h.joining.ttl = ttl
	return h
}

// WithBreachChecker returns the handler refusing a first-admin temporary password that
// is a breached or common one (NIST SP 800-63B §5.1.1.2; ADR 0068 D13 addendum).
// Required: without it the handler sets no password (fail closed).
func (h RegisterTenantHandler) WithBreachChecker(c passwordpolicy.Checker) RegisterTenantHandler {
	h.breachChecker = c
	return h
}

// NewRegisterTenantHandler wires the handler against domain
// repository interfaces + a UnitOfWork. Cheney "accept interfaces,
// return structs" — adapters implement the interfaces; this handler
// has no compile-time knowledge of pgx / sqlc.
//
// `now` is the explicit time source per the clock-injection refactor —
// composition root wires `time.Now`. Nil → time.Now.
//
// newTenantID / newPersonID / newMembershipID are the aggregate-ID
// factories per the `TestArch_HandlersInjectIDFactory` discipline.
// Production passes
// `func() <T>.ID { return <T>.ID(ids.NewV7().String()) }`; tests
// inject deterministic counters so the minted IDs are pinnable.
//
// families are the refresh families a returning owner's sessions end in (re-review 2 RR2-M3:
// a constructor dependency, so a build that could not end them never starts).
func NewRegisterTenantHandler(
	uow pg.UnitOfWork,
	tenants tenant.Repository,
	persons person.Repository,
	memberships membership.Repository,
	roles role.Repository,
	families refreshtoken.Repository,
	now func() time.Time,
	newTenantID func() tenant.ID,
	newPersonID func() person.ID,
	newMembershipID func() membership.ID,
) RegisterTenantHandler {
	if families == nil {
		panic("command: NewRegisterTenantHandler families required")
	}
	if newTenantID == nil {
		panic("command: NewRegisterTenantHandler newTenantID required")
	}
	if newPersonID == nil {
		panic("command: NewRegisterTenantHandler newPersonID required")
	}
	if newMembershipID == nil {
		panic("command: NewRegisterTenantHandler newMembershipID required")
	}
	if now == nil {
		now = time.Now
	}
	return RegisterTenantHandler{
		uow:             uow,
		tenants:         tenants,
		persons:         persons,
		memberships:     memberships,
		roles:           roles,
		now:             now,
		newTenantID:     newTenantID,
		newPersonID:     newPersonID,
		newMembershipID: newMembershipID,
		joining:         joiningCredentials{families: families},
	}
}

// Handle executes the multi-aggregate registration flow as a thin
// narrative — each numbered step delegates to a private method that
// owns the per-step concern + error translation.
//
// Steps:
//
//  1. Check the admin password against the default password policy, then
//     Argon2id-hash it OUTSIDE the tx (CPU-bound; no reason to hold a
//     connection).
//  2. Pre-tx existence check: same-email Person already has an Active
//     Membership? Surfaces ErrEmailHasActiveMembership early. The
//     authoritative gate is the re-check under the person row lock inside
//     the tx ([lockReturning]; ADR 0079 dropped the unique index).
//  3. Single-tx persist of Tenant + Person (find-or-create) +
//     Membership. All three integration events fire from one outbox
//     batch — subscribers see a consistent post-onboarding state.
//  4. Post-commit: idempotent default-role seeding + CompanyOwner
//     assignment. Split from main tx because role.Repository.Add
//     opens its own TxScopeTenant tx; each step is independently
//     idempotent so partial failure is operator-recoverable per
//     `messaging.md` "outbox pattern over distributed transactions".
func (h RegisterTenantHandler) Handle(
	ctx context.Context,
	cmd RegisterTenantCommand,
) (RegisterTenantResult, error) {
	// The first admin's temporary password is held to the default policy (the new
	// tenant has no stored one yet; ADR 0068 D13). Checked, size bound first,
	// BEFORE anything is hashed.
	if err := tenant.DefaultPasswordPolicy().Check(cmd.AdminPassword); err != nil {
		return RegisterTenantResult{}, err
	}
	if err := refuseBreached(ctx, h.breachChecker, cmd.AdminPassword, cmd.AdminEmail.String(), cmd.AdminFirstName, cmd.AdminLastName); err != nil {
		return RegisterTenantResult{}, fmt.Errorf("register tenant: %w", err)
	}
	pwd, err := h.hashAdminPassword(ctx, cmd.AdminPassword)
	if err != nil {
		return RegisterTenantResult{}, err
	}
	now := h.now()
	result, err := joinRetrying(func() (RegisterTenantResult, error) { return h.register(ctx, cmd, pwd, now) })
	if err != nil {
		return RegisterTenantResult{}, err
	}
	if err := h.seedRolesAndAssignOwner(ctx, result, now); err != nil {
		return RegisterTenantResult{}, err
	}
	return result, nil
}

// register looks the owner's address up and persists the company, its owner and the owner's
// membership in one transaction; an owner who moved away from the address under their row lock
// restarts it ([joinRetrying]).
func (h RegisterTenantHandler) register(ctx context.Context, cmd RegisterTenantCommand, pwd person.PasswordHash, now time.Time) (RegisterTenantResult, error) {
	// Pre-tx existence check: lookup Person by email, then refuse an owner
	// Active in a company already (ErrEmailHasActiveMembership, re-checked
	// under the person row lock, [lockReturning]). nil-existing = create-fresh
	// path inside the tx.
	existing, err := h.persons.GetByEmail(ctx, cmd.AdminEmail)
	switch {
	case errors.Is(err, person.ErrNotFound):
		existing = nil
	case err != nil:
		return RegisterTenantResult{}, fmt.Errorf("register tenant: lookup person: %w", err)
	}
	if existing != nil {
		if err := h.assertNoActiveMembership(ctx, existing.ID()); err != nil {
			return RegisterTenantResult{}, err
		}
	}

	return h.persistAggregatesInTx(ctx, cmd, existing, pwd, now)
}

// hashAdminPassword runs Argon2id outside the DB tx — pure CPU +
// crypto/rand, no reason to hold a connection. Wraps the raw PHC
// string in the [person.PasswordHash] VO so domain validators have
// already passed by the time we hit the persist step.
func (h RegisterTenantHandler) hashAdminPassword(ctx context.Context, plain string) (person.PasswordHash, error) {
	rawHash, err := h.gate.Hash(ctx, plain)
	if err != nil {
		return person.PasswordHash{}, fmt.Errorf("register tenant: hash password: %w", err)
	}
	pwd, err := person.NewPasswordHash(rawHash)
	if err != nil {
		return person.PasswordHash{}, fmt.Errorf("register tenant: wrap hash: %w", err)
	}
	return pwd, nil
}

// assertNoActiveMembership refuses, before any password work, an admin whose person is
// Active in a company already ([ErrEmailHasActiveMembership]). A person may be Active in
// several companies (ADR 0079), but registering a company for one who is Active elsewhere
// stays refused until the join keeps their credential; the authoritative re-check runs under
// the person row lock in the onboarding transaction ([lockReturning]).
func (h RegisterTenantHandler) assertNoActiveMembership(
	ctx context.Context,
	personID person.ID,
) error {
	active, err := h.memberships.ListActiveForPerson(ctx, personID)
	if err != nil {
		return fmt.Errorf("register tenant: check active membership: %w", err)
	}
	if len(active) > 0 {
		return ErrEmailHasActiveMembership
	}
	return nil
}

// persistAggregatesInTx is the load-bearing single-tx step: Tenant +
// Person (find-or-create) + Membership inserted atomically under
// TxScopePlatform (the new tenant has no current_tenant context yet).
// All three aggregates' integration events drain to the outbox same-tx
// per ADR 0008.
func (h RegisterTenantHandler) persistAggregatesInTx(
	ctx context.Context,
	cmd RegisterTenantCommand,
	existing *person.Person,
	pwd person.PasswordHash,
	now time.Time,
) (RegisterTenantResult, error) {
	var result RegisterTenantResult
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		tid := h.newTenantID()
		if existing != nil {
			// Re-review 2 RR2-M4: the returning owner's person row first (one lock order for
			// every return to a company), read again under it.
			back, lerr := lockReturning(ctx, h.persons, h.memberships, existing.ID(), cmd.AdminEmail, tid)
			if lerr != nil {
				return lerr
			}
			existing = back.person
		}
		t, terr := tenant.New(
			tid,
			cmd.Slug, cmd.LegalName, cmd.DisplayName, cmd.AdminEmail,
			now,
		)
		if terr != nil {
			return fmt.Errorf("construct tenant: %w", terr)
		}
		// Owner ruling 2026-11-21: only an ACTIVE company's members sign in. A company
		// an operator registers (the only registration route, platform.tenants.create)
		// is approved by that very act, so it is created active: the first admin signs
		// in. This is the controller's default, pending the owner's confirmation (ADR
		// 0069). Activate records the activation time and the tenant_activated event
		// next to tenant_registered; pending stays in the domain for a future
		// self-signup flow and is produced by no current route.
		if terr := t.Activate(now); terr != nil {
			return fmt.Errorf("activate tenant: %w", terr)
		}
		// ctx carries the active tx — repository .Add joins it via
		// pg.TxFromContext. Boundary stays clean of pgx.
		if terr := h.tenants.Add(ctx, t); terr != nil {
			return fmt.Errorf("persist tenant: %w", terr)
		}
		p, perr := h.findOrCreatePerson(ctx, cmd, existing, pwd, now)
		if perr != nil {
			return perr
		}
		m, merr := h.createMembership(ctx, p.ID(), t.ID(), now)
		if merr != nil {
			return merr
		}
		if existing != nil {
			// A returning person owns the new company with ITS onboarding password, never
			// with a credential last set under another company's authority (ADR 0078,
			// re-review OOS-1), issued by the operator registering the company (RR2-M2).
			issue := person.InitialPasswordIssue{TenantID: t.ID().String(), MembershipID: m.ID().String(), By: cmd.IssuedBy}
			if err := h.joining.issue(ctx, h.persons, p.ID(), pwd, issue, now); err != nil {
				return fmt.Errorf("register tenant: %w", err)
			}
		}
		result = RegisterTenantResult{
			TenantID:     t.ID(),
			PersonID:     p.ID(),
			MembershipID: m.ID(),
		}
		return nil
	})
	if err != nil {
		return RegisterTenantResult{}, err
	}
	return result, nil
}

// findOrCreatePerson returns the existing aggregate when the pre-tx
// check found one, otherwise constructs + persists a fresh Person on
// the surrounding UnitOfWork tx. Translates the race-loss SQLSTATE-
// 23505 path on duplicate email into ErrEmailHasActiveMembership —
// concurrent onboarding races resolve to the same observable error
// shape.
func (h RegisterTenantHandler) findOrCreatePerson(
	ctx context.Context,
	cmd RegisterTenantCommand,
	existing *person.Person,
	pwd person.PasswordHash,
	now time.Time,
) (*person.Person, error) {
	if existing != nil {
		return existing, nil
	}
	// BRD line 241 + ADR 0053 — admin/operator-provisioned credential.
	// The admin chose this initial password during tenant onboarding;
	// force the new admin Person through the change-password flow on
	// first login. Cleared on self-change / self-reset paths.
	// Re-review 2 RR2-M6: it lives the temporary-password lifetime.
	p, err := person.NewWithMustChangePassword(
		h.newPersonID(),
		cmd.AdminEmail, cmd.AdminFirstName, cmd.AdminLastName, pwd,
		temporaryPasswordExpiry(h.joining.ttl, now), now,
	)
	if err != nil {
		return nil, fmt.Errorf("construct person: %w", err)
	}
	if err := h.persons.Add(ctx, p); err != nil {
		if errors.Is(err, person.ErrEmailTaken) {
			return nil, ErrEmailHasActiveMembership
		}
		return nil, fmt.Errorf("persist person: %w", err)
	}
	return p, nil
}

// createMembership constructs the admin Membership (Active by
// construction per the [membership.New] factory) + persists it on the
// surrounding UnitOfWork tx. The tenant is new, so no membership of the
// person can be there; an existing person Active elsewhere was refused under
// their row lock before this ([lockReturning]).
func (h RegisterTenantHandler) createMembership(
	ctx context.Context,
	personID person.ID,
	tenantID tenant.ID,
	now time.Time,
) (*membership.Membership, error) {
	// createdBy = zero — RegisterTenant's first admin is self-bootstrapped
	// (no pre-existing Membership invited them). Distinguishes
	// onboarding-time admin from later-invited users in audit queries.
	m, err := membership.New(h.newMembershipID(), personID, tenantID, membership.ID(""), now)
	if err != nil {
		return nil, fmt.Errorf("construct membership: %w", err)
	}
	if err := h.memberships.Add(ctx, m); err != nil {
		return nil, fmt.Errorf("persist membership: %w", err)
	}
	return m, nil
}

// seedRolesAndAssignOwner is the post-commit step: idempotent default-
// role seeding (each role.Repository.Add opens its own TxScopeTenant)
// + assignment of CompanyOwner to the admin Membership. Per
// `messaging.md` "outbox pattern over distributed transactions" —
// partial failure is operator-recoverable: re-run onboarding with the
// same TenantID, idempotent seed completes the work.
//
// Catalog drift surfaces as a 500-class error (CompanyOwner missing
// from the seeded list); operationally this means
// [seed.DefaultRoleCatalog] was edited without leaving CompanyOwner
// in place — caught at unit-test time by
// `seed.TestDefaultRoleCatalog_CompanyOwnerCarriesTenantAdmin`.
func (h RegisterTenantHandler) seedRolesAndAssignOwner(
	ctx context.Context,
	result RegisterTenantResult,
	now time.Time,
) error {
	tenantCtx := tenancy.WithID(ctx, tenancy.ID(result.TenantID.String()))
	seededRoles, err := seed.ApplyDefaultRoles(tenantCtx, h.roles, result.TenantID, now)
	if err != nil {
		return fmt.Errorf("register tenant: seed default roles: %w", err)
	}
	owner, ok := findCompanyOwner(seededRoles)
	if !ok {
		return errors.New("register tenant: CompanyOwner not in seeded catalog (catalog drift)")
	}
	err = h.memberships.UpdateByID(tenantCtx, result.TenantID, result.MembershipID,
		func(m *membership.Membership) (bool, error) {
			return true, m.AssignRole(owner.ID(), now)
		})
	if err != nil {
		return fmt.Errorf("register tenant: assign CompanyOwner to admin membership: %w", err)
	}
	return nil
}

// findCompanyOwner picks the CompanyOwner role from a seeded catalog.
// Catalog ordering is wire-stable but we look up by name rather than
// index so a future spec reorder doesn't silently misassign authority.
func findCompanyOwner(roles []*role.Role) (*role.Role, bool) {
	for _, r := range roles {
		if r.Name() == role.SystemRoles.Tenant.CompanyOwner {
			return r, true
		}
	}
	return nil, false
}

// WithArgonGate returns the handler with its password hashing running under
// g (see [argon2.Gate]); a saturated gate refuses with [argon2.ErrBusy], which the
// HTTP layer answers 503. Without it the work is unbounded (tests only).
func (h RegisterTenantHandler) WithArgonGate(g *argon2.Gate) RegisterTenantHandler {
	h.gate = g
	return h
}
