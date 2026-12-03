package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LoginCommand carries email + plaintext password — the password fields
// must NEVER be logged. The HTTP port is responsible for stripping these
// from request-log bodies before they reach observability.
//
// Single-Active-Membership invariant per multi-tenancy.md: a Person
// has at most ONE Active Membership at any time, so login resolves
// tenant context implicitly. No tenant slug parameter.
type LoginCommand struct {
	Email       email.Address
	Password    string
	DeviceLabel string // user-agent-derived; surfaces in /sessions UI
}

// LoginResult carries the issued tokens. The HTTP port wraps these in
// the response DTO; the access-token jwt is returned in body, the
// refresh-token plaintext goes into an HttpOnly cookie (per security.md
// "BFF cookie" canon — Web is a BFF, mobile/integrations bear-token).
//
// MustChangePassword surfaces the Person's [person.MustChangePassword]
// flag so the HTTP port can include it in the response — frontend
// redirects to the change-password screen on first login per BRD line
// 241 (admin/operator-provisioned credentials). Login itself succeeds;
// strict middleware enforcement (block all other endpoints until the
// flag clears) is a v0.3 follow-up per ADR 0053.
type LoginResult struct {
	AccessToken          string // signed JWT
	RefreshTokenPlain    string // base64url; client stores opaquely
	AccessTokenExpiresAt time.Time
	PersonID             person.ID
	TenantID             tenant.ID
	MembershipID         membership.ID
	MustChangePassword   bool
}

// ----- Handler errors --------------------------------------------------------

// ErrInvalidCredentials is the SINGLE error returned for every
// authentication-failure path: unknown email, wrong password, no
// Active Membership. Identical shape defeats user
// enumeration per OWASP "Authentication Cheat Sheet" + RFC 6749 §5.2.
var ErrInvalidCredentials = errors.New("login: invalid credentials")

// ErrAccountSuspended is returned by login when the password was verified and the
// person is deactivated or globally suspended ([person.Person.MaySignIn] is false).
// Like [ErrTenantSuspended] it is only ever returned AFTER the password check, so it
// tells someone who does not know the password nothing: a wrong password for the same
// person still answers [ErrInvalidCredentials], and counts exactly like one for an
// unknown email (the phantom counter).
var ErrAccountSuspended = errors.New("login: account suspended")

// invalidCredentialsError is [ErrInvalidCredentials] together with how many more wrong
// passwords the address may try before the pause. Every refusal that carries one
// computes it from the counter row it just wrote (the person's own, or the phantom
// row of an address with no usable account), so the countdown is the same for every
// address. Callers branch with errors.Is(err, ErrInvalidCredentials).
type invalidCredentialsError struct{ attemptsLeft int }

func (e *invalidCredentialsError) Error() string        { return ErrInvalidCredentials.Error() }
func (e *invalidCredentialsError) Unwrap() error        { return ErrInvalidCredentials }
func (e *invalidCredentialsError) Is(target error) bool { return target == ErrInvalidCredentials }

// newInvalidCredentials is the refusal of an attempt that left failed consecutive
// failures on the counter. A 401 is never the attempt that locks, so the number left
// is at least one; the floor at zero only guards a counter that says otherwise.
func newInvalidCredentials(failed int) error {
	return &invalidCredentialsError{attemptsLeft: max(person.MaxFailedLogins-failed, 0)}
}

// AttemptsLeftFromError extracts the tries left before the pause from an
// [ErrInvalidCredentials] answer of [LoginHandler.Handle]. The second result is false
// when the error carries none (every refusal that is not a counted failed attempt).
func AttemptsLeftFromError(err error) (int, bool) {
	var ie *invalidCredentialsError
	if errors.As(err, &ie) {
		return ie.attemptsLeft, true
	}
	return 0, false
}

// ErrTenantSuspended is returned by login when the password was verified and the
// person's tenant is suspended: the members of a suspended company cannot sign in.
// It is only ever returned AFTER the password check, so it tells someone who does
// not know the password nothing (a wrong password or an unknown email still answers
// [ErrInvalidCredentials]). Refresh wraps it together with [ErrRefreshRejected].
var ErrTenantSuspended = errors.New("tenant suspended")

// ErrTenantNotActive is returned by login when the password was verified and the
// person's company is neither active nor suspended: it is pending. Owner ruling 2026-11-21: "If a Company is not Active no one
// can login from that org." Like [ErrTenantSuspended] it is only ever returned AFTER
// the password check. Refresh wraps it together with [ErrRefreshRejected].
var ErrTenantNotActive = errors.New("tenant not active")

// ErrTemporaryPasswordExpired is the answer to the right password when it is an
// admin-issued temporary one whose lifetime is over (ADR 0078): 403
// temporary_password_expired, like the other refusals after a verified password; the
// admin resets it again.
var ErrTemporaryPasswordExpired = errors.New("login: the temporary password has expired")

// ErrAccountLocked surfaces when the calling Person hit the
// [person.MaxFailedLogins] threshold within [person.LockoutWindow] and
// is currently inside the [person.LockoutDuration] cool-off. HTTP layer
// maps to 423 Locked (RFC 4918 §11.3) + Retry-After header per ADR
// 0053. Per OWASP Authentication Cheat Sheet 2025 §7.7: locked-account
// surface IS distinguishable from invalid_credentials — the user-
// facing UX needs to direct them to "wait + retry" instead of "try a
// different password". That is only safe because every attempt without a
// usable account runs a phantom lockout counter with the same thresholds
// (ADR 0068 D12): ten probes against an unknown email lock exactly like ten
// against a real one, so a 423 reveals nothing about which emails exist.
var ErrAccountLocked = errors.New("login: account locked")

// LockedUntilFromError extracts the lockout-expiry timestamp from an
// [ErrAccountLocked] error chain. Returns zero when the error is not
// a lockout. Used by the HTTP layer to compute the Retry-After header.
func LockedUntilFromError(err error) time.Time {
	var le *lockedError
	if errors.As(err, &le) {
		return le.lockedUntil
	}
	return time.Time{}
}

// lockedError wraps [ErrAccountLocked] with the LockedUntil timestamp
// so the HTTP layer can populate Retry-After without re-loading the
// Person. Internal — callers branch via errors.Is(err, ErrAccountLocked).
type lockedError struct {
	lockedUntil time.Time
}

func (e *lockedError) Error() string        { return ErrAccountLocked.Error() }
func (e *lockedError) Unwrap() error        { return ErrAccountLocked }
func (e *lockedError) Is(target error) bool { return target == ErrAccountLocked }
func newLockedError(lockedUntil time.Time) *lockedError {
	return &lockedError{lockedUntil: lockedUntil}
}

// ----- Handler ---------------------------------------------------------------

// AuthRouter resolves a Person + their at-most-one Active Membership
// in a single backend roundtrip. Consumer-defined per Cheney "accept
// interfaces, return structs"; the postgres-backed implementation
// lives in `internal/identity/adapters/auth_router_pg.go`.
//
// Why this is a separate concern (not a method on person.Repository
// or membership.Repository): the JOIN crosses two domain aggregates'
// query surfaces. Putting the method on either repository forces a
// cross-domain import the existing structure deliberately avoids.
//
// Returns:
//
//   - (*Person, *Membership, nil) — Person exists AND has Active Membership
//   - (*Person, nil, nil)         — Person exists but no Active Membership
//   - (nil, nil, person.ErrNotFound) — no Person matches the email
//
// The Membership returned is the row only: its role assignments and permission
// overrides are NOT loaded. Every branch of a login that fails must cost the same
// queries, so the two extra reads happen only once the password verified
// ([AuthRouter.LoadMembership]); the row is enough to know there is an active
// membership and which tenant it is in.
type AuthRouter interface {
	ResolveByEmail(ctx context.Context, e email.Address) (*person.Person, *membership.Membership, error)
	// LoadMembership returns the membership fully hydrated (role assignments and
	// permission overrides loaded) so the resolver can compute auth claims.
	LoadMembership(ctx context.Context, id membership.ID) (*membership.Membership, error)
	// CheckSessionTarget re-reads, in the ambient session transaction when there is
	// one, the facts a new session depends on (the membership's status, owner and
	// tenant, and the tenant's status) as they are NOW. A plain read: it takes no
	// row lock, so it adds no edge to the lock order. [membership.ErrNotFound] when
	// the membership is gone.
	CheckSessionTarget(ctx context.Context, id membership.ID) (SessionTarget, error)
}

// SessionTarget is what [AuthRouter.CheckSessionTarget] re-reads inside the session
// transaction: the facts a new session depends on, as they are NOW.
type SessionTarget struct {
	PersonID         person.ID
	TenantID         tenant.ID
	MembershipActive bool
	TenantStatus     tenant.Status
}

// PhantomFailureCounter mirrors the per-account lockout for login attempts that
// have no usable account (unknown email, deactivated) so 423 vs
// 401 carries no existence signal (ADR 0044 + ADR 0053; ADR 0068 D12).
//
// The implementation must keep the same thresholds and the same ATOMIC statement
// shape as person.Repository.UpdateAfterFailedLogin: one row write per attempt,
// decided in the database from the locked row, so that an unknown address and a
// real one do the same work and answer the same under concurrency. There is
// deliberately no separate read of the lock: the attempt is registered first and
// the answer comes from the row the same statement wrote. The Postgres
// implementation keys rows by an HMAC of the address; no address, plain or
// unsalted-hashed, is ever stored.
type PhantomFailureCounter interface {
	// RegisterFailure counts one attempt and returns the outcome read from the row
	// the same statement wrote.
	RegisterFailure(ctx context.Context, e email.Address, now time.Time) (person.LockoutOutcome, error)
}

// LoginHandler verifies credentials + issues a JWT + opens a refresh
// token family for the resolved (Person, Tenant) Membership. Per
// security.md "Login flow."
type LoginHandler struct {
	authRouter AuthRouter
	families   refreshtoken.Repository
	tenants    tenant.Repository
	persons    person.Repository
	uow        pg.UnitOfWork
	resolver   *permissions.Resolver
	jwt        *jwt.Issuer
	now        func() time.Time
	// refreshTTL is Refresh.AbsoluteTTL (the family's absolute lifetime).
	refreshTTL time.Duration
	// idleTTL is Refresh.SlidingTTL: the lifetime of ONE refresh token, so a session
	// not refreshed for that long ends. Never above refreshTTL ([sessionTTLs]).
	idleTTL time.Duration

	// newFamilyID mints the refresh-token family ID per the
	// `TestArch_HandlersInjectIDFactory` discipline. Production wires
	// `func() refreshtoken.FamilyID { return refreshtoken.FamilyID(ids.NewV7().String()) }`;
	// tests inject a deterministic counter so the family-id is pinnable.
	newFamilyID func() refreshtoken.FamilyID

	// dummyHash flattens timing on the unknown-email branch. Computed
	// once at handler construction — Argon2id verify takes ~50-200ms,
	// so without a parallel verify on the dummy path the unknown-email
	// branch returns ~3 orders-of-magnitude faster than wrong-password,
	// which would let an attacker enumerate registered emails.
	dummyHash string

	// phantom is the lockout counter for attempts with no usable account.
	phantom PhantomFailureCounter

	// gate bounds concurrent Argon2id work (nil = unbounded, tests only);
	// production wiring passes the configured gate via [LoginHandler.WithArgonGate].
	gate *argon2.Gate

	// verify overrides the gate's verify; nil in production. Tests swap it
	// (export_test.go) to count and inspect hash operations.
	verify func(ctx context.Context, password, encoded string) error

	// acquire overrides the gate's slot acquisition; nil in production. Tests swap
	// it (export_test.go) to refuse an attempt before it is registered.
	acquire func(ctx context.Context) (release func(), err error)
}

// WithArgonGate returns the handler with every password verification running
// under g, so a burst of logins queues (and then answers 503) instead of
// allocating ~19 MiB each until the process is killed.
func (h LoginHandler) WithArgonGate(g *argon2.Gate) LoginHandler {
	h.gate = g
	return h
}

// acquireSlot takes the attempt's gate slot. It is taken BEFORE the attempt is
// registered and held through its one verify: an attempt the gate refuses (busy,
// cancelled) never ran and writes nothing, so saturating the gate cannot be used
// to lock an account or to burn the phantom table, and the refusal is the same
// answer on every branch.
func (h LoginHandler) acquireSlot(ctx context.Context) (func(), error) {
	if h.acquire != nil {
		return h.acquire(ctx)
	}
	return h.gate.Acquire(ctx)
}

// verifyPassword is the one place the handler checks a password; the caller holds
// the attempt's gate slot.
func (h LoginHandler) verifyPassword(ctx context.Context, password, encoded string) error {
	if h.verify != nil {
		return h.verify(ctx, password, encoded)
	}
	return h.gate.VerifyHeld(password, encoded)
}

// dummyVerify spends one password verification against the throwaway hash so a
// branch with no real hash costs what a wrong password costs. Only a refusal to
// run it at all (the gate is saturated, the request is gone) is an error: every
// branch must answer that the same way, or the branch would be visible.
func (h LoginHandler) dummyVerify(ctx context.Context, password string) error {
	return verifyRefusal(ctx, h.verifyPassword(ctx, password, h.dummyHash))
}

// NewLoginHandler wires the handler. dummyHash MUST be a valid
// argon2id PHC string of any throwaway password — Login uses it on the
// unknown-email branch to flatten timing. Production wiring computes
// it once at startup; tests may pass a precomputed constant.
//
// authRouter is the single-roundtrip persons+memberships JOIN
// component (consumer-defined `AuthRouter` interface, postgres impl
// in `internal/identity/adapters/auth_router_pg.go`). Replaces the
// legacy two-call pair (persons.GetByEmail + memberships.GetActiveForPerson)
// per current canon (Brandur Leach / DHH "Postgres scales further than
// you think" — single JOIN over denormalised auth tables).
//
// persons is the [person.Repository] used by the lockout flow (the atomic
// register / clear statements) and, under uow, by the session insert's check that
// the verified credential is still the stored one.
func NewLoginHandler(
	authRouter AuthRouter,
	families refreshtoken.Repository,
	tenants tenant.Repository,
	persons person.Repository,
	resolver *permissions.Resolver,
	jwtIssuer *jwt.Issuer,
	now func() time.Time,
	refreshTTL time.Duration,
	idleTTL time.Duration,
	dummyHash string,
	newFamilyID func() refreshtoken.FamilyID,
	phantom PhantomFailureCounter,
	uow pg.UnitOfWork,
) LoginHandler {
	if newFamilyID == nil {
		panic("command: NewLoginHandler newFamilyID required")
	}
	if phantom == nil {
		panic("command: NewLoginHandler phantom lockout required")
	}
	if uow == nil {
		panic("command: NewLoginHandler unit of work required")
	}
	if now == nil {
		now = time.Now
	}
	return LoginHandler{
		authRouter:  authRouter,
		families:    families,
		tenants:     tenants,
		persons:     persons,
		uow:         uow,
		resolver:    resolver,
		jwt:         jwtIssuer,
		now:         now,
		refreshTTL:  refreshTTL,
		idleTTL:     idleTTL,
		dummyHash:   dummyHash,
		newFamilyID: newFamilyID,
		phantom:     phantom,
	}
}

// Handle executes the login flow per security.md "Login flow":
//
//  1. Single-roundtrip resolve: Person + Active Membership row by email.
//     - no Person:        register the attempt, dummy verify → ErrInvalidCredentials.
//     - no Active Member: register the attempt, real verify → ErrInvalidCredentials.
//  2. Register the attempt atomically BEFORE the verify; locked → dummy verify, 423.
//  3. Verify the password against the stored hash. A correct one with no active
//     membership answers exactly like a wrong one (count kept, 423 on the threshold).
//  4. Inactive or globally suspended Persons: the unknown-email attempt (phantom
//     counter), verified against their real hash; wrong → ErrInvalidCredentials,
//     right → ErrAccountSuspended.
//  5. Load the full membership + the Tenant (tenant_slug claim).
//  6. In ONE transaction: clear the attempt's own count (never a lock), re-read the
//     person under a SHARE lock, refuse when the credential is no longer the
//     verified one (a wrong password's answer, countdown included), the person
//     became terminal ([ErrAccountSuspended]) or the tenant's members may not sign
//     in (suspended: [ErrTenantSuspended]; pending: [ErrTenantNotActive]; an
//     unusable status: the wrong-password answer), insert the refresh family. A
//     refusal rolls the clear back with the rest.
//  7. Issue JWT with per-Membership claims and the stamp read under that lock.
//
// The failure branches take the same steps in the same order and cost the same
// queries; everything that differs between accounts (the membership hydration,
// the permission resolution, the tenant read) happens only after a successful
// verify.
func (h LoginHandler) Handle(ctx context.Context, cmd LoginCommand) (LoginResult, error) {
	v, err := h.resolveAndVerify(ctx, cmd)
	if err != nil {
		return LoginResult{}, err
	}
	p := v.person

	// 5. Hydrate the membership (roles + overrides) and resolve the tenant.
	m, err := h.authRouter.LoadMembership(ctx, v.membershipID)
	if err != nil {
		return LoginResult{}, fmt.Errorf("login: load membership: %w", err)
	}
	tn, err := h.tenants.GetByID(ctx, m.TenantID())
	if err != nil {
		return LoginResult{}, fmt.Errorf("login: resolve tenant: %w", err)
	}

	// 6. Mint refresh token + create family.
	mintPair, err := refreshmint.Mint()
	if err != nil {
		return LoginResult{}, fmt.Errorf("login: mint refresh: %w", err)
	}
	family, err := refreshtoken.NewFamily(
		h.newFamilyID(),
		p.ID(),
		tn.ID(),
		cmd.DeviceLabel,
		mintPair.Hash,
		idleLifetime(h.idleTTL, h.refreshTTL),
		h.now(),
	)
	if err != nil {
		return LoginResult{}, fmt.Errorf("login: construct family: %w", err)
	}
	stamp, mustChange, err := h.openSession(ctx, v, m.ID(), family)
	if err != nil {
		return LoginResult{}, err
	}

	// 7. Resolve effective permissions + SuperUser flag for the Membership.
	//
	//    IsPlatform stays false in v0.2 — Platform tenant ships with the
	//    v0.3 Platform module per CLAUDE.md roadmap. SuperUser doesn't
	//    require Platform-tenant membership (per multi-tenancy.md it's
	//    "Membership in Platform tenant + SuperAdmin role"); the role
	//    itself is the load-bearing flag, and IsSuperUser drives the
	//    runtime authorization short-circuit.
	//
	//    Tenant ctx binding is required: the resolver's downstream
	//    role-by-IDs query runs under TxScopeTenant, which expects
	//    `app.tenant_id` GUC set. Login is the entry point — no upstream
	//    middleware has bound it yet.
	ctx = tenancy.WithID(ctx, tenancy.ID(tn.ID().String()))
	authClaims, err := h.resolver.ResolveAuth(ctx, m)
	if err != nil {
		return LoginResult{}, fmt.Errorf("login: resolve permissions: %w", err)
	}

	// 8. Issue JWT — embed PersonId as `sub`, per-Membership claims.
	//
	// IsPlatform is anchored to the tenant slug — matches the
	// authn.PlatformTenantSlug constant (= "platform"). Defense-in-
	// depth: a tenant impersonating "platform" via a different slug
	// can never get is_platform=true minted into its JWT. Pairs with
	// the matching slug check in authn.RequirePlatform.
	//
	// The stamp and the must-change flag are the ones read under the session
	// insert's SHARE lock, so the token matches the credential the family belongs to.
	access, err := h.jwt.Issue(jwt.IssueArgs{
		PersonID:      p.ID().String(),
		TenantID:      tn.ID().String(),
		TenantSlug:    tn.Slug().String(),
		MembershipID:  m.ID().String(),
		SecurityStamp: stamp,
		IsPlatform:    tn.Slug().String() == tenant.PlatformSlug,
		IsSuperUser:   authClaims.IsSuperUser,
		Permissions:   claimPermissionNames(authClaims.Permissions, tn.Slug().String()),
		Rank:          rankClaim(authClaims.Rank),
		// The flag rides in the token (plan D8): authn answers 403
		// password_change_required on every non-allowlisted route until it clears.
		MustChangePassword: mustChange,
		FamilyID:           family.ID().String(),
	})
	if err != nil {
		return LoginResult{}, fmt.Errorf("login: issue jwt: %w", err)
	}

	return LoginResult{
		AccessToken:          access,
		RefreshTokenPlain:    mintPair.Plaintext,
		AccessTokenExpiresAt: h.now().Add(jwt.AccessTokenTTL),
		PersonID:             p.ID(),
		TenantID:             tn.ID(),
		MembershipID:         m.ID(),
		MustChangePassword:   mustChange,
	}, nil
}

// openSession inserts the family in a transaction that first re-reads the person
// under a SHARE lock (fix round 12, item 1). The login verified the password some
// milliseconds (and up to the gate's queue time) ago, in no transaction; a password
// change or reset that committed since has revoked the families it could see, and
// this one was not yet visible to it. Under the share lock the read waits for a
// change that is committing and sees its result: when the stored hash is no longer
// the one that was verified the login is refused exactly like a wrong password (a
// person no longer allowed to sign in: [ErrAccountSuspended]) and no family row
// exists. A change that
// starts after this read waits for this transaction to commit, then lists and
// revokes the family. Either way no session survives a credential change.
//
// After the person read, in the same transaction, the membership and the tenant are
// re-read ([AuthRouter.CheckSessionTarget]): a membership deactivated, moved to
// another tenant or removed, or a tenant suspended, since the login resolved them
// yields no session (the same 401 as a wrong password). That read takes NO lock (a
// plain SELECT), so the lock order is unchanged: authority commands take tenant
// advisory → membership → person; this transaction takes person (no key update for
// the clear, then share) then the
// NEW family row and only READS the membership, so there is no membership-after-
// person edge. A deactivation that commits after this read is caught by its own
// family revocation (it lists every family of the person once it commits) or, at
// the latest, by the next refresh, which re-checks the membership.
//
// The transaction opens with the success clear of the attempt's count (the person
// row, no key update), so the clear commits only together with a session; every
// refusal rolls it back and answers like a wrong password at the attempt's place in
// the countdown (a person who became terminal answers [ErrAccountSuspended], as at
// the front door).
//
// Lock order here: person (no key update, then share) → the NEW family row. See
// sql/persons.sql. Returns the security stamp and must-change flag read under that lock.
func (h LoginHandler) openSession(ctx context.Context, v verifiedLogin, membershipID membership.ID, family *refreshtoken.Family) (stamp string, mustChange bool, err error) {
	id := v.person.ID()
	// Every refusal below is answered like a wrong password at this attempt's place in
	// the countdown (review RG1-M1): a 401 without the tries left would say the
	// password was right.
	refused := refusedAttempt(v.attempt)
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := h.clearAttempt(ctx, v, refused); err != nil {
			return err
		}
		cur, err := h.persons.GetByIDForShare(ctx, id)
		if err != nil {
			if errors.Is(err, person.ErrNotFound) {
				return refused
			}
			return fmt.Errorf("login: re-read person: %w", err)
		}
		if cur.PasswordHash() != v.verifiedHash {
			return refused
		}
		if !cur.MaySignIn() {
			// The verified password is still the stored one: the same answer a terminal
			// person's right password gets at the front door (web contract A-2).
			return ErrAccountSuspended
		}
		if err := h.checkSessionTarget(ctx, id, membershipID, family.TenantID(), refused); err != nil {
			return err
		}
		if err := h.families.Add(ctx, family); err != nil {
			return fmt.Errorf("login: persist family: %w", err)
		}
		if err := h.replaceSession(ctx, id, family.ID()); err != nil {
			return err
		}
		stamp, mustChange = cur.SecurityStamp().String(), cur.MustChangePassword()
		return nil
	})
	if err != nil {
		// A refusal leaves the transaction as itself (countdown or lock end intact),
		// never wrapped, so it reads exactly like the front door's.
		var invalid *invalidCredentialsError
		var locked *lockedError
		switch {
		case errors.As(err, &invalid):
			return "", false, invalid
		case errors.As(err, &locked):
			return "", false, locked
		}
		return "", false, err
	}
	return stamp, mustChange, nil
}

// replaceSession makes the new family the person's one session and ends every other
// one (owner decision 2026-11-29: "1 person can login from 1 device at a time only. If
// he tries to sign in from other device sign out from other one."). In the session
// transaction, after the family insert: the person row (already locked by the clear,
// NO KEY UPDATE) records the session, which evicts the cached session guard after the
// commit, so every access token of the other sessions answers 401 session_replaced on
// its very next request; then their refresh families are revoked (reason
// session_replaced, one outbox event and audit row each). Lock order person → family
// rows, as the credential changes take them. Two sign-ins of one person serialise on
// the clear's person lock, so the one that commits last is the one session left: the
// last sign-in wins, deterministically.
func (h LoginHandler) replaceSession(ctx context.Context, id person.ID, session refreshtoken.FamilyID) error {
	now := h.now()
	if err := h.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		if err := p.StartSession(person.SessionID(session), now); err != nil {
			return false, err
		}
		return true, nil
	}); err != nil {
		return fmt.Errorf("login: start session: %w", err)
	}
	if err := revokeFamilies(ctx, h.families, id, session, refreshtoken.RevokeReasonSessionReplaced, now); err != nil {
		return fmt.Errorf("login: end the other sessions: %w", err)
	}
	return nil
}

// clearAttempt is the first step of the session transaction: the right password
// clears the attempt's own count there, so the clear commits only with the session
// it opens and rolls back with any refusal after it (review RG1-C1: no reset unless
// a session is issued). Taken first, its row lock (no key update) also orders two
// concurrent logins of one person instead of letting both hold the share lock of the
// re-read and then deadlock on an upgrade.
func (h LoginHandler) clearAttempt(ctx context.Context, v verifiedLogin, refused error) error {
	cleared, err := h.persons.UpdateAfterSuccessfulLogin(ctx, v.person.ID(), h.now(), v.ownLock())
	switch {
	case errors.Is(err, person.ErrNotFound):
		return refused
	case err != nil:
		return fmt.Errorf("login: clear attempt: %w", err)
	case !cleared.Cleared:
		// A concurrent failure locked the account while this attempt verified.
		return newLockedError(cleared.LockedUntil)
	}
	return nil
}

// checkSessionTarget re-reads the membership and its tenant inside the session
// transaction (no lock): refused when the membership is gone, inactive or moved;
// the tenant's status by name when its members may not sign in. The password was
// verified (and is still the stored one), so naming the status reveals nothing to
// someone who does not know it. An unknown (never persisted) status stays the
// ordinary refusal.
func (h LoginHandler) checkSessionTarget(ctx context.Context, id person.ID, membershipID membership.ID, tenantID tenant.ID, refused error) error {
	target, err := h.authRouter.CheckSessionTarget(ctx, membershipID)
	if err != nil {
		if errors.Is(err, membership.ErrNotFound) {
			return refused
		}
		return fmt.Errorf("login: re-read membership: %w", err)
	}
	if !target.MembershipActive || target.PersonID != id || target.TenantID != tenantID {
		return refused
	}
	if target.TenantStatus.MembersMaySignIn() {
		return nil
	}
	switch target.TenantStatus {
	case tenant.StatusSuspended:
		return ErrTenantSuspended
	case tenant.StatusPending:
		return ErrTenantNotActive
	default:
		return refused
	}
}

// permissionNames flattens a [permission.Permission] slice to wire-stable
// name strings for the JWT `permission` claim. Order is stabilised by
// sorting so two logins with the same effective set produce byte-
// identical claim arrays (cache-friendly + diff-friendly in audit logs).
func permissionNames(perms []*permission.Permission) []string {
	if len(perms) == 0 {
		return nil
	}
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if p == nil {
			continue
		}
		out = append(out, p.Name())
	}
	slices.Sort(out)
	return out
}

// claimPermissionNames is permissionNames for a token minted for a member of the tenant with slug: the
// three role-management names are LeadKart platform authority (ADR 0073 addendum), so a company
// member's claim (and /me.permissions) never lists them, whatever a role or an override carries. The
// platform tenant's own members keep what they hold.
func claimPermissionNames(perms []*permission.Permission, slug string) []string {
	if slug == tenant.PlatformSlug {
		return permissionNames(perms)
	}
	kept := make([]*permission.Permission, 0, len(perms))
	for _, p := range perms {
		if p != nil && !permission.IsPlatformManagedRole(p.Name()) {
			kept = append(kept, p)
		}
	}
	return permissionNames(kept)
}

// verifiedLogin is what a successful verify hands to the session step.
type verifiedLogin struct {
	person       *person.Person
	membershipID membership.ID
	// verifiedHash is the stored hash the password was checked against, captured
	// BEFORE the verify: the session insert refuses when the stored hash moved.
	verifiedHash person.PasswordHash
	// attempt is what the attempt's registration wrote. The session transaction
	// clears it (only the lock it set itself, never another's), and a refusal after
	// the verify answers with it, exactly like a wrong password.
	attempt person.LockoutOutcome
}

// ownLock is the lock this attempt's own registration set when it crossed the
// threshold (zero for every other attempt): the only lock a right password clears.
func (v verifiedLogin) ownLock() time.Time {
	if v.attempt.JustLocked {
		return v.attempt.LockedUntil
	}
	return time.Time{}
}

// boundedPassword returns the password to hash and whether it was over the size
// bound. Every password was bounded when it was set (tenant.MaxPasswordBytes), so an
// over-long one cannot be the stored one: it is never passed to the real hash, only
// its first MaxPasswordBytes bytes go to the dummy hash, and the attempt is
// answered as a wrong password on every branch.
func boundedPassword(password string) (string, bool) {
	if len(password) > tenant.MaxPasswordBytes {
		return password[:tenant.MaxPasswordBytes], true
	}
	return password, false
}

// resolveAndVerify covers the lookup, the lockout, the password check and the
// account-state gates.
//
// Every attempt is REGISTERED before its password is checked, by one atomic
// statement (ADR 0068 D12): the answer "locked" is read from the row that statement
// wrote, so concurrent attempts cannot all see "unlocked" and verify against the
// real hash (about 90 guesses per lock cycle instead of 10), and a correct guess
// that arrives inside the batch cannot log in while the account is locked. When the
// row says locked by an EARLIER attempt the real password is NEVER checked (NIST
// 800-63B §5.2.2 + ADR 0053) but one dummy verify still runs so the branch costs
// what a wrong password costs. A correct password that opens a session then clears
// the attempt's own count, in the session transaction, with a conditional
// statement that refuses to clear a lock (a concurrent failure may have set one
// meanwhile): zero rows cleared answers 423 and opens no session. The visible
// effect of increment-then-reset on a correct login is none; its cost is two row
// writes instead of one, which is no oracle because success is distinguishable
// anyway.
//
// Every failure branch does the same work: one atomic row write (the person's
// counter, or the phantom counter for an address with no usable account), then one
// password verify (the real hash for a wrong password, the dummy hash for an
// unknown email, a terminal Person, a locked account or an over-long password).
// The branches cannot be told apart by count, status, body, header or concurrency
// behaviour. The clock is read once, at the registration, on every branch, so
// Retry-After and the lock length match to the second. A window allows at most
// MaxFailedLogins real verifies: the attempts registered before the lock, the last
// of which is the one that locks.
func (h LoginHandler) resolveAndVerify(ctx context.Context, cmd LoginCommand) (verifiedLogin, error) {
	p, m, err := h.authRouter.ResolveByEmail(ctx, cmd.Email)
	unknown := errors.Is(err, person.ErrNotFound)
	if err != nil && !unknown {
		return verifiedLogin{}, fmt.Errorf("login: resolve auth routing: %w", err)
	}

	// The attempt's slot, before anything is written (see acquireSlot). The gate bounds
	// password work per person, never per address (owner decision 2026-11-29): the key is
	// the canonical email, the same derivation for every address, known or not.
	release, err := h.acquireSlot(argon2.WithPerson(ctx, SignInPersonKey(cmd.Email)))
	if err != nil {
		return verifiedLogin{}, verifyRefusalOrWrap(ctx, err)
	}
	defer release()

	if unknown {
		return verifiedLogin{}, h.failWithoutAccount(ctx, cmd, nil)
	}

	// Terminal Persons (deactivated, globally suspended) are "no account" for login:
	// they answer exactly like an unknown email, phantom counter included, and
	// this check runs BEFORE the real lockout gate so a Person who was locked
	// and then deactivated cannot answer 423 where an unknown email answers 401.
	// Their real counter is never bumped — these are admin-controlled states,
	// not credential attempts the user can recover from. The one difference: the
	// attempt's single verify runs against their real hash, and a CORRECT password
	// answers [ErrAccountSuspended] (see [LoginHandler.failWithoutAccount]).
	if !p.MaySignIn() {
		return verifiedLogin{}, h.failWithoutAccount(ctx, cmd, p)
	}

	return h.attemptRealAccount(ctx, cmd, p, m)
}

// attemptRealAccount is the attempt against a usable account: register, lock gate,
// the one verify, the success clear. See [LoginHandler.resolveAndVerify].
func (h LoginHandler) attemptRealAccount(ctx context.Context, cmd LoginCommand, p *person.Person, m *membership.Membership) (verifiedLogin, error) {
	password, oversize := boundedPassword(cmd.Password)

	// Register the attempt first; the lock decision is read from the row it wrote.
	now := h.now()
	out, err := h.persons.UpdateAfterFailedLogin(ctx, p.ID(), now)
	switch {
	case errors.Is(err, person.ErrNotFound):
		// Deleted between the resolve and now: the same answer as an unknown email.
		if err := h.dummyVerify(ctx, password); err != nil {
			return verifiedLogin{}, err
		}
		return verifiedLogin{}, newInvalidCredentials(1) // the first attempt of an address with no account
	case err != nil:
		return verifiedLogin{}, fmt.Errorf("login: register attempt: %w", err)
	}
	if out.LockedAt(now) && !out.JustLocked {
		// Locked by an earlier attempt: the real password is not checked.
		if err := h.dummyVerify(ctx, password); err != nil {
			return verifiedLogin{}, err
		}
		return verifiedLogin{}, newLockedError(out.LockedUntil)
	}
	// This attempt may be the one that crossed the threshold (out.JustLocked): its
	// password is still checked, as before, so ten wrong passwords lock and nine
	// wrong plus the right one signs in. It answers 423 when wrong, and when right
	// it clears only the lock it set itself (in the session transaction).

	verifiedHash := p.PasswordHash()
	var verifyErr error
	if oversize {
		// Never hash an over-long password against the real hash: one dummy verify
		// stands in, and the result is the mismatch a wrong password gives.
		if err := h.dummyVerify(ctx, password); err != nil {
			return verifiedLogin{}, err
		}
		verifyErr = argon2.ErrMismatch
	} else {
		verifyErr = h.verifyPassword(ctx, password, verifiedHash.String())
	}
	if verifyErr != nil {
		if errors.Is(verifyErr, argon2.ErrMismatch) || errors.Is(verifyErr, argon2.ErrFormat) {
			return verifiedLogin{}, refusedAttempt(out) // already counted by the registration
		}
		if refusal := verifyRefusal(ctx, verifyErr); refusal != nil {
			return verifiedLogin{}, refusal
		}
		return verifiedLogin{}, fmt.Errorf("login: verify password: %w", verifyErr)
	}

	if m == nil {
		// The password is right but no session can be issued (no active membership:
		// off-boarded, mid-re-onboarding). The attempt is answered EXACTLY like a wrong
		// password and its registration stands: the counter is not cleared, so neither
		// the next countdown nor the threshold attempt (423 here, as for a wrong one)
		// tells a guesser the password was right (review RG1-C1; OWASP Authentication
		// Cheat Sheet enumeration-safety). Only an attempt that opens a session clears
		// its count, inside the session transaction ([LoginHandler.openSession]).
		return verifiedLogin{}, refusedAttempt(out)
	}
	if p.TemporaryPasswordExpired(now) {
		// The right password, but an admin's temporary one whose lifetime is over (ADR 0078,
		// review ACR-C2): no session; the member asks their admin to reset it again. Only a
		// caller who knows the password learns this, so it is no account oracle; the
		// attempt's registration stands, as for any refused attempt.
		return verifiedLogin{}, ErrTemporaryPasswordExpired
	}
	return verifiedLogin{person: p, membershipID: m.ID(), verifiedHash: verifiedHash, attempt: out}, nil
}

// SignInPersonKey is the password-work gate's key of a sign-in ([argon2.WithPerson]): a
// SHA-256 of the canonical email, so the gate's in-memory map (held only while the
// attempt is in flight, never logged) never holds an address. Spellings of one address
// are one key; an unknown address gets one the same way.
func SignInPersonKey(e email.Address) string {
	sum := sha256.Sum256([]byte(e.String()))
	return "signin:" + hex.EncodeToString(sum[:])
}

// refusedAttempt is the answer of a registered attempt that opens no session: what a
// wrong password at that point of the countdown shows, 423 for the attempt that
// crossed the threshold, else 401 with the tries left. A right password that cannot
// become a session answers the same, so the answer never says which it was.
func refusedAttempt(out person.LockoutOutcome) error {
	if out.JustLocked {
		return newLockedError(out.LockedUntil)
	}
	return newInvalidCredentials(out.FailedCount)
}

// verifyRefusalOrWrap is the answer for a slot that could not be taken: the
// refusal itself (busy, cancelled), identically on every branch.
func verifyRefusalOrWrap(ctx context.Context, err error) error {
	if refusal := verifyRefusal(ctx, err); refusal != nil {
		return refusal
	}
	return fmt.Errorf("login: %w", err)
}

// verifyRefusal returns the error to answer when the verification could not run
// at all (gate saturated, request cancelled), nil when it ran (whatever its
// result).
func verifyRefusal(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, argon2.ErrBusy):
		return fmt.Errorf("login: %w", err)
	case ctx.Err() != nil && err != nil:
		return fmt.Errorf("login: %w", ctx.Err())
	}
	return nil
}

// passwordMatches is the one real-hash check of a refusal branch: true when password
// is the one encoded holds, false for a mismatch (or an unusable hash, which is no
// match). Only a refusal to run the verify at all, or an unexpected failure, is an
// error. The caller holds the attempt's gate slot.
func (h LoginHandler) passwordMatches(ctx context.Context, password, encoded string) (bool, error) {
	err := h.verifyPassword(ctx, password, encoded)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, argon2.ErrMismatch), errors.Is(err, argon2.ErrFormat):
		return false, nil
	}
	if refusal := verifyRefusal(ctx, err); refusal != nil {
		return false, refusal
	}
	return false, fmt.Errorf("login: verify password: %w", err)
}

// failWithoutAccount is the single failure surface for login attempts with no
// usable account: an address with no account (terminal nil) or a person who is
// deactivated or globally suspended (terminal set). It does exactly what
// a real account's wrong-password branch does, in the same order: register one
// attempt with the same atomic statement shape (the clock read once, here), then
// run one verify, then answer 423 where the row says locked and 401 otherwise,
// so the tenth attempt in the window answers 423 exactly where a real account would
// and 423 reveals nothing about whether the email exists.
//
// The verify is against the terminal person's real hash (an address with no account,
// a locked row and an over-long password use the dummy hash, as before): the cost
// is the same one Argon2id verify, and it is the only way to know the password is
// right, which is the one case that answers [ErrAccountSuspended] (web contract A-2):
// the caller proved they own the credential, so naming the state reveals nothing a
// stranger could use. A wrong password stays the ordinary refusal, countdown included.
func (h LoginHandler) failWithoutAccount(ctx context.Context, cmd LoginCommand, terminal *person.Person) error {
	password, oversize := boundedPassword(cmd.Password)
	now := h.now()
	out, err := h.phantom.RegisterFailure(ctx, cmd.Email, now)
	if err != nil {
		return fmt.Errorf("login: register attempt: %w", err)
	}
	locked := out.LockedAt(now)
	if terminal != nil && !locked && !oversize {
		matched, err := h.passwordMatches(ctx, password, terminal.PasswordHash().String())
		if err != nil {
			return err
		}
		if matched {
			return ErrAccountSuspended
		}
	} else if err := h.dummyVerify(ctx, password); err != nil {
		return err
	}
	if locked {
		return newLockedError(out.LockedUntil)
	}
	return newInvalidCredentials(out.FailedCount)
}
