package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CreateUserCommand carries the validated input for adding a user to
// the caller's tenant. TenantID arrives from the verified JWT claim;
// the HTTP layer populates it before dispatch.
//
// Per Auth0 / Microsoft Entra ID canon: "create user" is ALWAYS
// find-or-create-by-email server-side. The admin enters an email; the
// server decides whether to attach to an existing global Person or
// mint a new one. No UI choice required.
type CreateUserCommand struct {
	TenantID  tenant.ID
	Email     email.Address
	Password  string
	FirstName string
	LastName  string

	// CreatedByMembershipID is the calling user's Membership in the
	// same tenant — populated by the HTTP handler from the JWT
	// principal. Stored on the new Membership as the audit chain
	// "who invited this user" per migration 20260507000008. Zero
	// means the call came from a system path with no human caller
	// (currently only the bootstrap CLI; HTTP routes always have
	// an authenticated caller, so HTTP callers always supply this).
	CreatedByMembershipID membership.ID

	// ManagerID is the optional manager the new member reports to (ADR 0076 4.1): judged by the
	// same rules as PUT /users/{id}/manager, and refused as a whole (nobody is created) when
	// the manager is not eligible. Zero means no manager.
	ManagerID membership.ID
	// ManagerReason is the optional why, kept with the first reporting-line history row.
	ManagerReason string

	// Actor is the caller, built once by the port (authn.AuthorityFrom); the zero
	// value denies. Owner ruling 2026-11-21: only the Administrator tier or above,
	// and platform operators, add users.
	Actor authority.Actor
}

// CreateUserResult carries the IDs of the (Person, Membership) pair resulting from the flow, and
// PersonExisted: the person exists already and is Active in another company, so they joined with
// the login they have there and the typed initial password was not set (ADR 0079, pre-flight F7).
// A brand-new person, or an existing one Active nowhere, signs in with the typed password
// (PersonExisted false).
type CreateUserResult struct {
	PersonID      person.ID
	MembershipID  membership.ID
	PersonExisted bool
}

// CreateUserHandler orchestrates the find-or-create-Person +
// create-Membership flow for adding a user to an existing tenant. The
// handler IS the orchestrator per TDL strict — same shape as
// [RegisterTenantHandler] but smaller (Tenant already exists; only
// Person + Membership writes).
//
// Boundary discipline (ADR 0047): depends on domain repository
// INTERFACES + [pg.UnitOfWork] only. No pgx, no pgxpool, no concrete
// adapter struct. The UnitOfWork stashes the tx in ctx; repository
// .Add joins automatically via pg.TxFromContext.
type CreateUserHandler struct {
	uow             pg.UnitOfWork
	persons         person.Repository
	memberships     membership.Repository
	tenants         tenant.Repository
	now             func() time.Time
	newPersonID     func() person.ID
	newMembershipID func() membership.ID
	gate            *argon2.Gate
	lock            AuthorityLocker
	roles           role.Repository
	history         membership.ReportingHistory
	breachChecker   passwordpolicy.Checker
	joining         joiningCredentials
	attempts        AttemptLimiter
}

// ErrUserAlreadyMember means the person already has a membership in the company, an inactive
// one (re-review 2 OOS-A): the way back is a reactivation, never a second membership.
var ErrUserAlreadyMember = errors.New("create user: the person is already a member of this company; reactivate them")

// WithTemporaryPasswordTTL sets the lifetime of every initial password the handler issues, a
// brand-new person's and a returning person's (re-review 2 RR2-M6; config
// identity.temporary_password_ttl; zero keeps [DefaultTemporaryPasswordTTL]).
func (h CreateUserHandler) WithTemporaryPasswordTTL(ttl time.Duration) CreateUserHandler {
	h.joining.ttl = ttl
	return h
}

// WithBreachChecker returns the handler refusing a temporary password that is a
// breached or common one (NIST SP 800-63B §5.1.1.2; ADR 0068 D13 addendum). Required:
// without it the handler sets no password (fail closed).
func (h CreateUserHandler) WithBreachChecker(c passwordpolicy.Checker) CreateUserHandler {
	h.breachChecker = c
	return h
}

// NewCreateUserHandler wires the handler against interfaces only. `now`
// is the explicit time source per the clock-injection refactor. Nil →
// time.Now.
//
// newPersonID / newMembershipID are the aggregate-ID factories per the
// Pure Domain refactor (ADR 0047 + Khorikov §8 — handlers are pure
// transforms over (ctx, cmd, deps) → (event, err); random sources are
// HIDDEN INPUTS unless injected). Production wiring passes
// `func() <T>.ID { return <T>.ID(ids.NewV7().String()) }`; tests pin
// deterministic values.
//
// families are the refresh families a returning person's sessions end in (re-review 2 RR2-M3:
// a constructor dependency, so a build that could not end them never starts).
func NewCreateUserHandler(
	uow pg.UnitOfWork,
	persons person.Repository,
	memberships membership.Repository,
	tenants tenant.Repository,
	families refreshtoken.Repository,
	attempts AttemptLimiter,
	now func() time.Time,
	newPersonID func() person.ID,
	newMembershipID func() membership.ID,
) CreateUserHandler {
	if uow == nil || persons == nil || memberships == nil || tenants == nil || families == nil || attempts == nil {
		panic("command: NewCreateUserHandler all dependencies required, the attempt budget included")
	}
	if newPersonID == nil {
		panic("command: NewCreateUserHandler newPersonID required")
	}
	if newMembershipID == nil {
		panic("command: NewCreateUserHandler newMembershipID required")
	}
	if now == nil {
		now = time.Now
	}
	return CreateUserHandler{
		uow:             uow,
		persons:         persons,
		memberships:     memberships,
		tenants:         tenants,
		now:             now,
		newPersonID:     newPersonID,
		newMembershipID: newMembershipID,
		joining:         joiningCredentials{families: families},
		attempts:        attempts,
	}
}

// Handle runs the flow:
//
//  1. Check the supplied temporary password against the TARGET tenant's
//     password policy (size bound first), then Argon2id-hash it OUTSIDE the tx.
//  2. Pre-tx: lookup Person by email globally.
//  3. Single-tx: find-or-create Person + create Membership in the
//     supplied tenant. An existing person is locked and read again first:
//     one Active in another company keeps their login (ADR 0079); one
//     Active nowhere gets the typed password as this company's initial
//     password (ADR 0078). Every write's integration events drain to the
//     outbox same-tx per ADR 0008.
func (h CreateUserHandler) Handle(
	ctx context.Context,
	cmd CreateUserCommand,
) (CreateUserResult, error) {
	if cmd.TenantID.IsZero() {
		return CreateUserResult{}, errors.New("create user: tenant id required")
	}
	if cmd.Email.IsZero() {
		return CreateUserResult{}, errors.New("create user: email required")
	}

	if cmd.Password == "" {
		return CreateUserResult{}, errors.New("create user: password required")
	}
	if err := checkReason("manager_reason", cmd.ManagerReason); err != nil {
		return CreateUserResult{}, err
	}
	// Owner ruling 2026-11-21: only the Administrator tier or above (and platform
	// operators) add users. The token's actor is asked first, before the tenant is
	// read, the password hashed or the email looked up, so a caller below the tier
	// learns nothing, not even that the email is active in another company; the
	// FRESH actor is asked again inside the transaction (below).
	if err := cmd.Actor.MayCreateMembers(cmd.TenantID); err != nil {
		return CreateUserResult{}, err
	}
	if h.lock == nil || h.roles == nil {
		return CreateUserResult{}, errors.New("create user: authority dependencies not wired")
	}
	// Re-review 2 OOS-C: the acting person's budget, spent once they may add members and
	// before the tenant is read, the password hashed or the address looked up.
	if err := spendAttempt(h.attempts, actingKey(cmd.Actor)); err != nil {
		return CreateUserResult{}, err
	}
	tn, err := h.tenants.GetByID(ctx, cmd.TenantID)
	if err != nil {
		return CreateUserResult{}, fmt.Errorf("create user: load tenant: %w", err)
	}
	if err := tn.Settings().EffectivePasswordPolicy().Check(cmd.Password); err != nil {
		return CreateUserResult{}, err
	}
	if err := refuseBreached(ctx, h.breachChecker, cmd.Password, cmd.Email.String(), cmd.FirstName, cmd.LastName); err != nil {
		return CreateUserResult{}, fmt.Errorf("create user: %w", err)
	}
	pwd, err := h.hashPassword(ctx, cmd.Password)
	if err != nil {
		return CreateUserResult{}, err
	}
	return joinRetrying(func() (CreateUserResult, error) { return h.create(ctx, cmd, pwd) })
}

// create looks the address up and adds the member in one transaction; a person who moved away
// from the address under their row lock restarts it ([joinRetrying]).
func (h CreateUserHandler) create(ctx context.Context, cmd CreateUserCommand, pwd person.PasswordHash) (CreateUserResult, error) {
	existing, err := h.persons.GetByEmail(ctx, cmd.Email)
	switch {
	case errors.Is(err, person.ErrNotFound):
		existing = nil
	case err != nil:
		return CreateUserResult{}, fmt.Errorf("create user: lookup person: %w", err)
	}
	var staff tenant.ID
	if existing != nil {
		if staff, err = staffTenantFor(ctx, h.tenants, cmd.Actor); err != nil {
			return CreateUserResult{}, fmt.Errorf("create user: %w", err)
		}
	}
	now := h.now()
	var result CreateUserResult
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var err error
		result, err = h.createInTx(ctx, cmd, existing, staff, pwd, now)
		return err
	})
	if err != nil {
		return CreateUserResult{}, err
	}
	return result, nil
}

// createInTx is the transactional body of [CreateUserHandler.Handle]: authorise under the tenant
// lock, lock and re-read a returning person, decide everything (including the optional manager),
// then write the person, the membership and the first reporting-line history row.
//
// staff is LeadKart's own tenant: an existing person current in it is never attached
// ([ErrStaffEmail]), decided under their row lock.
func (h CreateUserHandler) createInTx(ctx context.Context, cmd CreateUserCommand, existing *person.Person, staff tenant.ID, pwd person.PasswordHash, now time.Time) (CreateUserResult, error) {
	actor, err := h.authorise(ctx, cmd, now)
	if err != nil {
		return CreateUserResult{}, err
	}
	// keepsLogin: an existing person still with another company (Active or switched off there)
	// joins with the login they share with it ([keepsSharedLogin]; ADR 0079, owner decision
	// 2026-12-08), decided under their row lock.
	keepsLogin := false
	if existing != nil {
		back, err := lockReturning(ctx, h.persons, h.memberships, existing.ID(), cmd.Email, cmd.TenantID)
		if err != nil {
			return CreateUserResult{}, err
		}
		if err := refuseStaff(cmd.TenantID, staff, back.current); err != nil {
			return CreateUserResult{}, err
		}
		existing, keepsLogin = back.person, back.keepsLogin
		// Re-review 2 RR2-M1: a returning person's credential is never replaced in an
		// impersonation session (one who keeps their login is given none).
		if !keepsLogin {
			if err := cmd.Actor.MayGiveCredentialOnJoin(); err != nil {
				return CreateUserResult{}, err
			}
		}
	}
	p, err := h.buildPerson(cmd, existing, pwd, now)
	if err != nil {
		return CreateUserResult{}, err
	}
	m, err := h.newMembership(p.ID(), cmd.TenantID, cmd.CreatedByMembershipID, now)
	if err != nil {
		return CreateUserResult{}, err
	}
	// Every decision is made before the first write: a refused manager creates nobody.
	change, placed, err := h.placeUnderManager(ctx, cmd, actor, m, p, now)
	if err != nil {
		return CreateUserResult{}, err
	}
	if existing == nil {
		if err := h.addPerson(ctx, p); err != nil {
			return CreateUserResult{}, err
		}
	}
	if err := h.addMembership(ctx, m); err != nil {
		return CreateUserResult{}, err
	}
	if existing != nil && !keepsLogin {
		// A returning person signs in with THIS company's initial password, never with a
		// credential last set under another company's authority (ADR 0078, re-review RR-C1).
		issue := person.InitialPasswordIssue{TenantID: cmd.TenantID.String(), MembershipID: m.ID().String(), By: cmd.Actor.OperatorPersonID()}
		if err := h.joining.issue(ctx, h.persons, p.ID(), pwd, issue, now); err != nil {
			return CreateUserResult{}, fmt.Errorf("create user: %w", err)
		}
	}
	if placed {
		if err := newReportingLog("CreateUserHandler", h.history).record(ctx, change); err != nil {
			return CreateUserResult{}, err
		}
	}
	return CreateUserResult{PersonID: p.ID(), MembershipID: m.ID(), PersonExisted: keepsLogin}, nil
}

// authorise is the decision the caller's authority is asked inside the
// transaction: the tenant authority lock FIRST (the one lock order), then the
// acting member re-read, so a stale grant, a demotion or a deactivation since the
// token was minted cannot be used. Operators admitted by the platform rule and
// impersonation sessions are not re-read (their authority is not a membership of
// this tenant; see [authority.Actor.NeedsFreshFactsToCreate]).
func (h CreateUserHandler) authorise(ctx context.Context, cmd CreateUserCommand, now time.Time) (authority.Actor, error) {
	return lockedAdder(ctx, h.lock, h.facts(), cmd.TenantID, cmd.Actor, now, authority.Actor.MayCreateMembers)
}

// lockedAdder is the decision of a door that adds members (one member, a bulk import), asked
// inside its transaction: the tenant authority lock FIRST (the one lock order), then the acting
// member re-read ([authority.Actor.NeedsFreshFactsToCreate]), then may on that fresh actor.
func lockedAdder(ctx context.Context, lock AuthorityLocker, facts authorityFacts, tenantID tenant.ID, token authority.Actor, now time.Time,
	may func(authority.Actor, tenant.ID) error,
) (authority.Actor, error) {
	if err := lock.LockTenantAuthority(ctx, tenantID); err != nil {
		return authority.Actor{}, fmt.Errorf("authority lock: %w", err)
	}
	actor := token
	if actor.NeedsFreshFactsToCreate(tenantID) {
		var err error
		if actor, err = facts.freshActor(ctx, tenantID, token, now); err != nil {
			return authority.Actor{}, err
		}
	}
	if err := may(actor, tenantID); err != nil {
		return authority.Actor{}, err
	}
	return actor, nil
}

func (h CreateUserHandler) facts() authorityFacts {
	return authorityFacts{memberships: h.memberships, roles: h.roles, persons: h.persons}
}

// placeUnderManager decides the optional manager of the new member with the rules of a single
// manager change (the actor's authority over the member, an active and eligible manager the actor
// may appoint, no cycle, a tree no deeper than the cap) and sets it on the member. It writes
// nothing; the returned history row (placed false when no manager was asked for) is written with
// the member.
func (h CreateUserHandler) placeUnderManager(ctx context.Context, cmd CreateUserCommand, actor authority.Actor, m *membership.Membership, p *person.Person, now time.Time) (change membership.ReportingChange, placed bool, err error) {
	if cmd.ManagerID.IsZero() {
		return membership.ReportingChange{}, false, nil
	}
	if h.history == nil {
		return membership.ReportingChange{}, false, errors.New("create user: reporting history not wired")
	}
	mgrID, err := membership.ParseID(string(cmd.ManagerID))
	if err != nil {
		return membership.ReportingChange{}, false, err
	}
	facts := h.facts()
	mgrM, mgr, err := facts.memberByID(ctx, cmd.TenantID, mgrID, now)
	if errors.Is(err, membership.ErrNotFound) {
		return membership.ReportingChange{}, false, fmt.Errorf("%w: manager not found in tenant", authority.ErrManagerNotEligible)
	}
	if err != nil {
		return membership.ReportingChange{}, false, err
	}
	sub, _, err := memberFrom(m, nil, p, now)
	if err != nil {
		return membership.ReportingChange{}, false, err
	}
	if err := facts.rejectManagerCycle(ctx, cmd.TenantID, mgrM, m.ID()); err != nil {
		return membership.ReportingChange{}, false, err
	}
	if err := actor.MayReplaceManager(sub, mgr, nil); err != nil {
		return membership.ReportingChange{}, false, err
	}
	if err := m.AssignManager(mgrID, now); err != nil {
		return membership.ReportingChange{}, false, err
	}
	return reportingChange(actor, cmd.TenantID, m.ID(), "", mgrID, cmd.ManagerReason, "", now), true, nil
}

func (h CreateUserHandler) hashPassword(ctx context.Context, plain string) (person.PasswordHash, error) {
	if plain == "" {
		return person.PasswordHash{}, errors.New("create user: password required")
	}
	// A signed-in member with the create-user permission asks for this: authenticated
	// work, which keeps a share of the gate that anonymous load cannot take.
	raw, err := h.gate.Hash(argon2.WithAuthenticated(ctx), plain)
	if err != nil {
		return person.PasswordHash{}, fmt.Errorf("create user: hash password: %w", err)
	}
	pwd, err := person.NewPasswordHash(raw)
	if err != nil {
		return person.PasswordHash{}, fmt.Errorf("create user: wrap hash: %w", err)
	}
	return pwd, nil
}

// buildPerson returns the existing aggregate, or constructs (without persisting) the new one.
func (h CreateUserHandler) buildPerson(
	cmd CreateUserCommand,
	existing *person.Person,
	pwd person.PasswordHash,
	now time.Time,
) (*person.Person, error) {
	if existing != nil {
		return existing, nil
	}
	// BRD line 241 + ADR 0053 — admin-provisioned credential. The
	// inviting admin chose this initial password; force the new
	// Person through the change-password flow on first login.
	// Re-review 2 RR2-M6: it lives the temporary-password lifetime, like every password an
	// admin types for someone else.
	p, err := person.NewWithMustChangePassword(h.newPersonID(),
		cmd.Email, cmd.FirstName, cmd.LastName, pwd, temporaryPasswordExpiry(h.joining.ttl, now), now)
	if err != nil {
		return nil, fmt.Errorf("create user: construct person: %w", err)
	}
	return p, nil
}

func (h CreateUserHandler) addPerson(ctx context.Context, p *person.Person) error {
	if err := h.persons.Add(ctx, p); err != nil {
		// Race-loss: a concurrent join created a person with the address after the lookup
		// found none; the join looks the address up again and attaches that person.
		if errors.Is(err, person.ErrEmailTaken) {
			return errJoiningPersonChanged
		}
		return fmt.Errorf("create user: persist person: %w", err)
	}
	return nil
}

func (h CreateUserHandler) newMembership(
	personID person.ID,
	tenantID tenant.ID,
	createdBy membership.ID,
	now time.Time,
) (*membership.Membership, error) {
	m, err := membership.New(h.newMembershipID(), personID, tenantID, createdBy, now)
	if err != nil {
		return nil, fmt.Errorf("create user: construct membership: %w", err)
	}
	return m, nil
}

func (h CreateUserHandler) addMembership(ctx context.Context, m *membership.Membership) error {
	if err := h.memberships.Add(ctx, m); err != nil {
		if errors.Is(err, membership.ErrAlreadyMember) {
			return ErrUserAlreadyMember
		}
		return fmt.Errorf("create user: persist membership: %w", err)
	}
	return nil
}

// WithAuthority wires what the fresh-actor decision needs: the tenant authority
// lock and the roles of the acting member.
func (h CreateUserHandler) WithAuthority(lock AuthorityLocker, roles role.Repository) CreateUserHandler {
	h.lock, h.roles = lock, roles
	return h
}

// WithReportingHistory wires the reporting-line history the optional manager of a new member is
// recorded in (ADR 0076 L12). A request that names a manager without it is an error.
func (h CreateUserHandler) WithReportingHistory(history membership.ReportingHistory) CreateUserHandler {
	h.history = history
	return h
}

// WithArgonGate returns the handler with its password hashing running under
// g (see [argon2.Gate]); a saturated gate refuses with [argon2.ErrBusy], which the
// HTTP layer answers 503. Without it the work is unbounded (tests only).
func (h CreateUserHandler) WithArgonGate(g *argon2.Gate) CreateUserHandler {
	h.gate = g
	return h
}
