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
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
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
// No tenant slug parameter (ADR 0079 amendment, 2026-12-09: a login is (company, email)): the
// password is checked against the login of each of the person's current memberships; one whose
// password matched in one company gets a session there, one whose password matched in several
// chooses among those only ([CompanyChoiceRequiredError]).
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
// MustChangePassword surfaces the session's login's [login.Login.MustChangePassword]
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

// ErrMembershipSwitchedOff is returned by login when the password matched no Active membership's
// login but matched a switched-off (Inactive) one's (review M7; ADR 0079 amendment): they are told
// so, instead of a wrong-password countdown they would retry into a lockout, and the attempt does
// not count. Like [ErrAccountSuspended] it is only ever returned AFTER the password check, so it
// tells someone who does not know the password nothing. A membership that has left is never
// checked: its password keeps the ordinary refusal.
var ErrMembershipSwitchedOff = errors.New("login: switched off in every company")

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

// AuthRouter resolves a Person and the login of each of their current memberships, in a single
// backend roundtrip. Consumer-defined per Cheney "accept interfaces, return structs"; the
// postgres-backed implementation lives in `internal/identity/adapters/auth_router_pg.go`.
//
// Why this is a separate concern (not a method on person.Repository or login.Repository): the
// JOIN crosses three aggregates' query surfaces.
//
// ResolveByEmail returns:
//
//   - (*Person, candidates, nil)       — Person exists; candidates are their CURRENT (Active or
//     Inactive) memberships with each one's login (ADR 0079 amendment: a login is a
//     membership's), ordered by the company's name, empty when none
//   - (nil, nil, person.ErrNotFound) — no Person matches the email
//
// The candidates name memberships only: their role assignments and permission overrides are NOT
// loaded. Every branch of a login that fails must cost the same queries, so the two extra reads
// happen only once the password verified ([AuthRouter.LoadMembership]).
type AuthRouter interface {
	ResolveByEmail(ctx context.Context, e email.Address) (*person.Person, []signin.Candidate, error)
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
// token family for the resolved (Person, Tenant) Membership, or answers a
// company choice when the person may sign in to several ([CompanyChoiceRequiredError]).
// Per security.md "Login flow."
type LoginHandler struct {
	authRouter AuthRouter
	logins     login.Repository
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
// legacy two-call pair (a person read plus a membership read)
// per current canon (Brandur Leach / DHH "Postgres scales further than
// you think" — single JOIN over denormalised auth tables).
//
// persons is the [person.Repository] used by the lockout flow (the atomic
// register / clear statements) and, under uow, by the session insert's check that
// the verified credential is still the stored one.
func NewLoginHandler(
	authRouter AuthRouter,
	logins login.Repository,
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
	if logins == nil {
		panic("command: NewLoginHandler logins required")
	}
	if now == nil {
		now = time.Now
	}
	return LoginHandler{
		authRouter:  authRouter,
		logins:      logins,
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

// opener is the login's session step ([sessionOpener]), shared with the company choice.
func (h LoginHandler) opener() sessionOpener {
	return sessionOpener{
		op: "login", authRouter: h.authRouter, logins: h.logins, families: h.families, tenants: h.tenants,
		persons: h.persons, uow: h.uow, resolver: h.resolver, jwt: h.jwt, now: h.now,
		refreshTTL: h.refreshTTL, idleTTL: h.idleTTL, newFamilyID: h.newFamilyID,
	}
}

// Handle executes the login flow per security.md "Login flow" (ADR 0079 amendment, 2026-12-09:
// a login is (company, email)):
//
//  1. Single-roundtrip resolve: Person + the login of each current membership, by email.
//     - no Person: register the attempt (phantom), dummy verify → ErrInvalidCredentials.
//  2. Register the attempt atomically BEFORE the verify, against the EMAIL (the person's
//     counter); locked → dummy verify, 423. A lock blocks every membership.
//  3. Verify the password against the login of each current membership that has one. None
//     matched: the attempt stays counted once, whatever the number of memberships.
//  4. Inactive or globally suspended Persons: the unknown-email attempt (phantom counter),
//     verified against their real logins; wrong → ErrInvalidCredentials, right →
//     ErrAccountSuspended.
//  5. Only Inactive logins matched: [ErrMembershipSwitchedOff] (count cleared). Matched Active
//     logins whose temporary password expired drop out; none left: [ErrTemporaryPasswordExpired].
//  6. Choose the company (ADR 0079): of the matched companies whose members may sign in, one is
//     the session's; more than one answers [CompanyChoiceRequiredError] listing only those (the
//     attempt's count cleared in its own transaction, no session); none leaves the first
//     company, whose status the session step names (suspended or pending). An unauthenticated
//     caller never learns of a company whose password they did not prove.
//  7. Load the full membership + the Tenant (tenant_slug claim).
//  8. In ONE transaction: clear the attempt's own count (never a lock), re-read the person and
//     the chosen login under a SHARE lock, refuse when the login's hash is no longer the
//     verified one (a wrong password's answer, countdown included), the person became terminal
//     ([ErrAccountSuspended]) or the tenant's members may not sign in, insert the refresh family
//     with the memberships the password proved. A refusal rolls the clear back with the rest.
//  9. Issue JWT with per-Membership claims and the login's stamp read under that lock.
//
// The failure branches take the same steps in the same order; the one difference is the number
// of Argon2id verifies, one per current login with a password (at least one: the dummy), which
// is recorded in ADR 0079's amendment.
func (h LoginHandler) Handle(ctx context.Context, cmd LoginCommand) (LoginResult, error) {
	v, err := h.resolveAndVerify(ctx, cmd)
	if err != nil {
		return LoginResult{}, err
	}
	usable := usableProven(v.proven)
	if len(usable) > 1 {
		return LoginResult{}, h.offerChoice(ctx, v, usable)
	}
	target := v.proven[0] // none usable: the session step names the first one's status
	if len(usable) == 1 {
		target = usable[0]
	}
	return h.opener().open(ctx, sessionStart{
		check:       h.verifiedCheck(v, target),
		membership:  target.Company.MembershipID,
		deviceLabel: cmd.DeviceLabel,
		reason:      refreshtoken.RevokeReasonSessionReplaced,
	})
}

// usableProven keeps the proven candidates whose company's members may sign in now, in order.
func usableProven(proven []signin.Candidate) []signin.Candidate {
	var out []signin.Candidate
	for _, c := range proven {
		if c.Company.TenantStatus.MembersMaySignIn() {
			out = append(out, c)
		}
	}
	return out
}

// proofsOf is what the session remembers of candidates: each membership and its login's stamp.
func proofsOf(cs []signin.Candidate) []refreshtoken.Proof {
	out := make([]refreshtoken.Proof, len(cs))
	for i, c := range cs {
		out[i] = c.Proof()
	}
	return out
}

// verifiedCheck is the session transaction's re-check of a verified login: it opens with the
// success clear of the attempt's own count (the person row, no key update), so the clear commits
// only together with what the transaction opens, and refuses a stored hash of the target login
// that is no longer the verified one. Every refusal is answered like a wrong password at the
// attempt's place in the countdown (review RG1-M1): a 401 without the tries left would say the
// password was right.
func (h LoginHandler) verifiedCheck(v verifiedLogin, target signin.Candidate) credentialCheck {
	refused := refusedAttempt(v.attempt)
	return credentialCheck{
		person: v.person.ID(),
		before: func(ctx context.Context) error { return h.clearAttempt(ctx, v, refused) },
		proof: func(_ context.Context, _ *person.Person, cur *login.Login) ([]refreshtoken.Proof, error) {
			if cur.PasswordHash() != target.Hash {
				return nil, refused
			}
			// The target's stamp as read under this lock (a role change may have moved it since
			// the resolve): the session's token carries it.
			proven := proofsOf(usableProven(v.proven))
			for i := range proven {
				if proven[i].MembershipID == cur.MembershipID().String() {
					proven[i].Stamp = cur.SecurityStamp().String()
				}
			}
			return proven, nil
		},
		refused: refused,
	}
}

// offerChoice answers a verified person whose password matched the login of more than one company
// (ADR 0079 and its amendment): in its own transaction it clears the attempt's count and re-reads
// the person under a SHARE lock exactly as the session step does, and each offered login (its hash
// still the verified one, a temporary password still alive), then answers
// [CompanyChoiceRequiredError] with a choice token bound to the offered logins' stamps (one
// fingerprint, [signin.Fingerprint]) and the count of sessions the person ever opened, read under
// that lock, and offering usable only. No family, no session: the choice opens it
// ([ChooseCompanyHandler]), which moves the count, so the token is used once.
func (h LoginHandler) offerChoice(ctx context.Context, v verifiedLogin, usable []signin.Candidate) error {
	o := h.opener()
	var opened int
	proofs := make([]refreshtoken.Proof, 0, len(usable))
	refused := refusedAttempt(v.attempt)
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		cur, _, _, err := o.recheck(ctx, h.verifiedCheck(v, usable[0]), usable[0].Company.MembershipID)
		if err != nil {
			return err
		}
		for _, c := range usable {
			l, err := o.recheckLogin(ctx, c.Company.MembershipID, refused)
			if err != nil {
				return err
			}
			if l.PasswordHash() != c.Hash {
				return refused
			}
			proofs = append(proofs, refreshtoken.Proof{MembershipID: c.Company.MembershipID.String(), Stamp: l.SecurityStamp().String()})
		}
		// Read under the person row lock the clear took: every session is opened under it, so
		// none is half-opened here.
		if opened, err = h.families.CountForPerson(ctx, cur.ID()); err != nil {
			return fmt.Errorf("login: count sessions: %w", err)
		}
		return nil
	})
	if err != nil {
		return refusalItself(err)
	}
	offered := make([]string, len(usable))
	companies := make([]signin.Company, len(usable))
	for i, c := range usable {
		offered[i] = c.Company.MembershipID.String()
		companies[i] = c.Company
	}
	token, expires, err := h.jwt.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: v.person.ID().String(), SecurityStamp: signin.Fingerprint(proofs), Opened: opened, Offered: offered})
	if err != nil {
		return fmt.Errorf("login: issue company choice: %w", err)
	}
	return &CompanyChoiceRequiredError{Choice: CompanyChoice{Token: token, ExpiresAt: expires, Companies: companies}}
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
	person *person.Person
	// proven are the Active memberships whose login the password matched (at least one), with
	// the hash each was verified against (captured BEFORE the verify: the session insert refuses
	// when the stored hash moved), by company name.
	proven []signin.Candidate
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
	p, candidates, err := h.authRouter.ResolveByEmail(ctx, cmd.Email)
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

	// Terminal Persons (deactivated, globally suspended) are "no account" for login: they answer
	// exactly like an unknown email, phantom counter included, and this check runs BEFORE the
	// real lockout gate so a Person who was locked and then deactivated cannot answer 423 where
	// an unknown email answers 401. Their real counter is never bumped — these are
	// admin-controlled states, not credential attempts the user can recover from. The one
	// difference: the attempt's verifies run against their real logins, and a CORRECT password
	// answers [ErrAccountSuspended] (see [LoginHandler.failWithoutAccount]).
	if !p.MaySignIn() {
		return verifiedLogin{}, h.failWithoutAccount(ctx, cmd, withPassword(candidates))
	}

	return h.attemptRealAccount(ctx, cmd, p, candidates)
}

// withPassword keeps the candidates whose login has a password.
func withPassword(candidates []signin.Candidate) []signin.Candidate {
	var out []signin.Candidate
	for _, c := range candidates {
		if !c.Hash.IsZero() {
			out = append(out, c)
		}
	}
	return out
}

// attemptRealAccount is the attempt against a usable account: register, lock gate, one verify
// per login with a password, the success clear. See [LoginHandler.resolveAndVerify].
func (h LoginHandler) attemptRealAccount(ctx context.Context, cmd LoginCommand, p *person.Person, candidates []signin.Candidate) (verifiedLogin, error) {
	password, oversize := boundedPassword(cmd.Password)

	// Register the attempt first, against the email: the lock decision is read from the row it
	// wrote, and a lock blocks every membership (ADR 0079 amendment, goal 2).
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
		// Locked by an earlier attempt: no real password is checked.
		if err := h.dummyVerify(ctx, password); err != nil {
			return verifiedLogin{}, err
		}
		return verifiedLogin{}, newLockedError(out.LockedUntil)
	}
	// This attempt may be the one that crossed the threshold (out.JustLocked): its
	// password is still checked, as before, so ten wrong passwords lock and nine
	// wrong plus the right one signs in. It answers 423 when wrong, and when right
	// it clears only the lock it set itself (in the session transaction).

	matched, err := h.matching(ctx, password, oversize, withPassword(candidates))
	if err != nil {
		return verifiedLogin{}, err
	}
	if len(matched) == 0 {
		return verifiedLogin{}, refusedAttempt(out) // already counted, once, by the registration
	}
	var active []signin.Candidate
	for _, c := range matched {
		if c.Active {
			active = append(active, c)
		}
	}
	if len(active) == 0 {
		return verifiedLogin{}, h.switchedOff(ctx, p, out)
	}
	var alive []signin.Candidate
	for _, c := range active {
		if !c.TemporaryPasswordExpired(now) {
			alive = append(alive, c)
		}
	}
	if len(alive) == 0 {
		// The right password, but an admin's temporary one whose lifetime is over (ADR 0078,
		// review ACR-C2): no session; the member asks their admin to reset it again. Only a
		// caller who knows the password learns this, so it is no account oracle; the
		// attempt's registration stands, as for any refused attempt.
		return verifiedLogin{}, ErrTemporaryPasswordExpired
	}
	return verifiedLogin{person: p, proven: alive, attempt: out}, nil
}

// matching verifies password against the login of each candidate and answers those it matched.
// An over-long password (it cannot be a stored one) and a person with no login that has a
// password cost one dummy verify and match nothing. The caller holds the attempt's gate slot.
func (h LoginHandler) matching(ctx context.Context, password string, oversize bool, candidates []signin.Candidate) ([]signin.Candidate, error) {
	if oversize || len(candidates) == 0 {
		return nil, h.dummyVerify(ctx, password)
	}
	var matched []signin.Candidate
	for _, c := range candidates {
		ok, err := h.passwordMatches(ctx, password, c.Hash.String())
		if err != nil {
			return nil, err
		}
		if ok {
			matched = append(matched, c)
		}
	}
	return matched, nil
}

// switchedOff answers a right password that matched only the logins of switched-off memberships
// (review M7): [ErrMembershipSwitchedOff], and the attempt's count is cleared (it is not a guess;
// a concurrent failure that locked the account still answers the lock).
func (h LoginHandler) switchedOff(ctx context.Context, p *person.Person, out person.LockoutOutcome) error {
	cleared, err := h.persons.UpdateAfterSuccessfulLogin(ctx, p.ID(), h.now(), verifiedLogin{attempt: out}.ownLock())
	switch {
	case errors.Is(err, person.ErrNotFound):
		return refusedAttempt(out)
	case err != nil:
		return fmt.Errorf("login: clear attempt: %w", err)
	case !cleared.Cleared:
		return newLockedError(cleared.LockedUntil)
	}
	return ErrMembershipSwitchedOff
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
// deactivated or globally suspended (terminal: the logins of their current memberships that
// have a password). It does exactly what a real account's wrong-password branch does, in the
// same order: register one attempt with the same atomic statement shape (the clock read once,
// here), then verify, then answer 423 where the row says locked and 401 otherwise, so the tenth
// attempt in the window answers 423 exactly where a real account would and 423 reveals nothing
// about whether the email exists.
//
// The verifies are against the terminal person's real logins (an address with no account, a
// person without a password, a locked row and an over-long password use the dummy hash): it is
// the only way to know the password is right, which is the one case that answers
// [ErrAccountSuspended] (web contract A-2): the caller proved they own a credential, so naming
// the state reveals nothing a stranger could use. A wrong password stays the ordinary refusal,
// countdown included.
func (h LoginHandler) failWithoutAccount(ctx context.Context, cmd LoginCommand, terminal []signin.Candidate) error {
	password, oversize := boundedPassword(cmd.Password)
	now := h.now()
	out, err := h.phantom.RegisterFailure(ctx, cmd.Email, now)
	if err != nil {
		return fmt.Errorf("login: register attempt: %w", err)
	}
	locked := out.LockedAt(now)
	if locked {
		terminal = nil // a locked row checks no real password
	}
	matched, err := h.matching(ctx, password, oversize, terminal)
	if err != nil {
		return err
	}
	if len(matched) > 0 {
		return ErrAccountSuspended
	}
	if locked {
		return newLockedError(out.LockedUntil)
	}
	return newInvalidCredentials(out.FailedCount)
}
