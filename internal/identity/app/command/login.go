package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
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
	// DeviceToken is the one the browser holds, empty for none (see [DeviceToken]): a valid one for Email
	// makes the attempt a known browser's.
	DeviceToken DeviceToken
	// Captcha is the widget's solved challenge, read only where the handler requires one (ADR 0093).
	Captcha string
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
	TenantID             tenancy.ID
	MembershipID         memberid.ID
	MustChangePassword   bool
	// DeviceToken is the known-browser token a full sign-in answers (new or renewed); empty for a session
	// that is no sign-in (a company switch).
	DeviceToken DeviceToken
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
	LoadMembership(ctx context.Context, id memberid.ID) (*membership.Membership, error)
	// CheckSessionTarget re-reads, in the ambient session transaction when there is
	// one, the facts a new session depends on (the membership's status, owner and
	// tenant, and the tenant's status) as they are NOW. A plain read: it takes no
	// row lock, so it adds no edge to the lock order. [membership.ErrNotFound] when
	// the membership is gone.
	CheckSessionTarget(ctx context.Context, id memberid.ID) (SessionTarget, error)
}

// SessionTarget is what [AuthRouter.CheckSessionTarget] re-reads inside the session
// transaction: the facts a new session depends on, as they are NOW.
type SessionTarget struct {
	PersonID         person.ID
	TenantID         tenancy.ID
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
	RegisterFailure(ctx context.Context, e email.Address, policy login.LockoutPolicy, now time.Time) (person.LockoutOutcome, error)
}

// LoginHandler verifies credentials + issues a JWT + opens a refresh
// token family for the resolved (Person, Tenant) Membership, or answers a
// company choice when the person may sign in to several ([CompanyChoiceRequiredError]).
// Per security.md "Login flow."
type LoginHandler struct {
	// captcha, when set, must be solved before anything else is done (nil: not required).
	captcha    *SignInCaptcha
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
	newTokenID  func() refreshtoken.TokenID // the first refresh token's id of a session

	// dummyHash flattens timing: every branch pads its verifies to [signInVerifyFloor] with it
	// (ADR 0079, owner ruling 2026-12-14). Computed once at handler construction — Argon2id
	// verify takes ~50-200ms, so a branch with no verify would answer measurably faster and let
	// an attacker enumerate registered emails.
	dummyHash string

	// phantom is the lockout counter for attempts with no usable account.
	phantom PhantomFailureCounter

	// lockout is the one policy both counters apply, a real login's and a phantom's, so a locked
	// account and an unknown address lock alike (no existence oracle).
	lockout login.LockoutPolicy

	// gate bounds concurrent Argon2id work (nil = unbounded, tests only);
	// production wiring passes the configured gate via [LoginHandler.WithArgonGate].
	gate *argon2.Gate

	// verify overrides the gate's verify; nil in production. Tests swap it
	// (export_test.go) to count and inspect hash operations.
	verify func(ctx context.Context, password, encoded string) error

	// acquire overrides the gate's slot acquisition; nil in production. Tests swap
	// it (export_test.go) to refuse an attempt before it is registered.
	acquire func(ctx context.Context) (release func(), err error)

	// devices are the known browsers' counters (nil: every attempt counts on the login, tests only).
	devices login.DeviceCountProvider

	// mfa is the second factor of the sign-in (production lane Task 14); the zero value asks nobody.
	mfa MfaSettings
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
// persons is the [person.Repository] the session step locks and re-reads under uow; the lockout
// is each login's (logins: the atomic register / clear statements).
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
	newTokenID func() refreshtoken.TokenID,
	phantom PhantomFailureCounter,
	uow pg.UnitOfWork,
) LoginHandler {
	if newFamilyID == nil || newTokenID == nil {
		panic("command: NewLoginHandler newFamilyID and newTokenID required")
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
		panic("command: NewLoginHandler now required")
	}
	return LoginHandler{
		lockout:     login.StandardLockoutPolicy(),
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
		newFamilyID: newFamilyID, newTokenID: newTokenID,
		phantom: phantom,
	}
}

// opener is the login's session step ([sessionOpener]), shared with the company choice.
func (h LoginHandler) opener() sessionOpener {
	return sessionOpener{
		op: "login", authRouter: h.authRouter, logins: h.logins, families: h.families, tenants: h.tenants,
		persons: h.persons, uow: h.uow, resolver: h.resolver, jwt: h.jwt, now: h.now,
		refreshTTL: h.refreshTTL, idleTTL: h.idleTTL, newFamilyID: h.newFamilyID, newTokenID: h.newTokenID, devices: h.devices,
	}
}

// Handle executes the login flow per security.md "Login flow" (ADR 0079 amendment, 2026-12-09:
// a login is (company, email)):
//
//  1. Single-roundtrip resolve: Person + the login of each current membership, by email.
//     - no Person: register the attempt (phantom), dummy verify → ErrInvalidCredentials.
//  2. Register the attempt atomically BEFORE the verify, against EACH current login that has a
//     password (fix round 1, C1: the counter and the lock are the login's); a person with none
//     is the unknown-email attempt (phantom counter).
//  3. Verify the password against each of those logins not locked by an earlier attempt (a
//     locked one costs a dummy verify instead). None matched: the attempt stays counted on each,
//     and answers 423 when every one is locked, else 401 with the fewest tries left.
//  4. Inactive or globally suspended Persons: the unknown-email attempt (phantom counter),
//     verified against their real logins; wrong → ErrInvalidCredentials, right →
//     ErrAccountSuspended.
//  5. Only Inactive logins matched: [ErrMembershipSwitchedOff] (their counts cleared). Matched
//     Active logins whose temporary password expired drop out; none left:
//     [ErrTemporaryPasswordExpired].
//  6. Choose the company (ADR 0079): of the matched companies whose members may sign in, one is
//     the session's; more than one answers [CompanyChoiceRequiredError] listing only those (their
//     counts cleared in its own transaction, no session); none leaves the first company, whose
//     status the session step names (suspended or pending). An unauthenticated caller never
//     learns of a company whose password they did not prove.
//  7. Load the full membership + the Tenant (tenant_slug claim).
//  8. In ONE transaction: lock the person, clear the counts of the logins the password proved
//     (each only its own: never a lock set by someone else), re-read the person and the chosen
//     login under a SHARE lock, refuse when the login's hash is no longer the verified one (a
//     wrong password's answer, countdown included), the person became terminal
//     ([ErrAccountSuspended]) or the tenant's members may not sign in, insert the refresh family
//     with the memberships the password proved. A refusal rolls the clears back with the rest.
//  9. Issue JWT with per-Membership claims and the login's stamp read under that lock.
//
// Every branch takes the same steps in the same order and runs max([signInVerifyFloor], N)
// Argon2id verifies, N the logins tried, padding with the dummy hash: a person in more than
// [signInVerifyFloor] company costs more, as ADR 0079's owner ruling of 2026-12-14 records.
func (h LoginHandler) Handle(ctx context.Context, cmd LoginCommand) (LoginResult, error) {
	// First, so a refusal reads nothing and says nothing about any account.
	if err := h.checkCaptcha(ctx, cmd.Captcha); err != nil {
		return LoginResult{}, err
	}
	v, err := h.resolveAndVerify(ctx, cmd)
	if err != nil {
		return LoginResult{}, err
	}
	res, err := h.session(ctx, cmd, v)
	// Whatever the session step did (committed, refused, failed, the request gone), each lock the
	// attempt set that still stands is announced (fix round 4, R3-1).
	if aerr := h.announceLocks(ctx, v.counter, v.attempts, v.at); aerr != nil {
		return LoginResult{}, aerr
	}
	return res, err
}

// session opens the verified login's session, or answers the company choice.
func (h LoginHandler) session(ctx context.Context, cmd LoginCommand, v verifiedLogin) (LoginResult, error) {
	usable := usableProven(v.proven)
	if len(usable) > 0 {
		enrol, ask, err := h.mfa.asks(ctx, v.person.ID(), v.platform)
		if err != nil {
			return LoginResult{}, err
		}
		if ask {
			return LoginResult{}, h.challenge(ctx, cmd, v, usable, enrol)
		}
	}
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
		device:      &deviceGrant{presented: cmd.DeviceToken, proven: provenIDs(v.proven)},
	})
}

// announceTimeout bounds [LoginHandler.announceLocks], which outlives the request.
const announceTimeout = 10 * time.Second

// announceLocks records [login.AccountLockedEvent] for each login the attempt registered at at
// locked (outs) whose lock still stands, once (fix round 4, R3-1; the event is the attempt's net
// effect, fix round 3, N4): a lock the attempt's acceptance undid is gone and never announced; one
// that stands because nothing accepted the password, or because what accepted it was refused and
// rolled back, is. It runs once the attempt is over, on every exit after the registration
// committed: [LoginHandler.attemptRealAccount] on each of its refusals and failures, Handle after
// the session step. [login.Repository.AddLockEvents] marks what it announced, so a second call for
// the same lock records nothing.
//
// The registration committed the lock, so its announcement must not depend on the request: it
// runs detached from the request's cancellation (a caller who hangs up during the verifies, or a
// saturated hashing pool, never suppresses it), bounded by [announceTimeout]. Only a crash between
// the registration's commit and this call loses the event; the lock holds regardless (ADR 0079
// amendment, fix round 4). The events reach the outbox in the repository's own transaction.
func (h LoginHandler) announceLocks(ctx context.Context, counter login.AttemptCounter, outs map[memberid.ID]person.LockoutOutcome, at time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), announceTimeout)
	defer cancel()
	if err := counter.AddLockEvents(ctx, outs, at); err != nil {
		return fmt.Errorf("login: announce locks: %w", err)
	}
	return nil
}
