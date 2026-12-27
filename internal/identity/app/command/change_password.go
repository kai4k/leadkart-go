package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ChangePasswordCommand carries the plaintext credentials. Per
// security.md "Password change" + Auth0 / Okta canon: every password-
// touching flow MUST verify the current password before applying a
// new one — even when authenticated, otherwise an attacker with a
// stolen access token could permanently take over an account.
//
// PersonID comes from the verified JWT (set by RequireAuth middleware
// + tenancy.WithID bridge per A.2.3); it's NOT supplied in the request
// body. The Application command layer trusts the boundary check.
type ChangePasswordCommand struct {
	PersonID person.ID
	// TenantID is the caller's own tenant from the verified token (never an
	// operator's acted-on scope): its password policy governs NewPassword. Zero
	// means "no tenant context" and applies the default policy.
	TenantID tenancy.ID
	// MembershipID is the session's membership from the verified token: its login is the one
	// changed (ADR 0079 amendment, goal 6: the current company's login only).
	MembershipID    memberid.ID
	CurrentPassword string
	NewPassword     string
}

// ----- Handler errors --------------------------------------------------------

// ErrIncorrectCurrentPassword surfaces when the supplied current
// password fails Argon2id verification. Same error code as login's
// invalid_credentials; the HTTP layer maps to 401 to match the
// security.md "Login flow" enumeration-resistance posture.
var ErrIncorrectCurrentPassword = errors.New("change_password: current password incorrect")

// ErrPasswordBreached surfaces when [passwordpolicy.Checker.IsBreached] reports
// the new password has appeared in known breaches. Per security.md
// "HIBP+Argon2id+JWT" — every new password is checked.
var ErrPasswordBreached = errors.New("change_password: new password has appeared in known breaches")

// ErrPasswordSameAsCurrent surfaces when the user supplies a new
// password identical to the current one. Catches accidental no-ops
// + reduces the audit-log noise. (Strictly optional — Auth0 + Okta
// reject; some products allow.) Per LeadKart parent canon: reject.
var ErrPasswordSameAsCurrent = errors.New("change_password: new password same as current")

// ErrNewPasswordRequired surfaces when a password-mutating command
// (change-password or confirm-password-reset) is dispatched without
// a NewPassword. HTTP layer maps to 400 / invalid_password. Typed so
// callers can errors.Is on it instead of string-matching on a wrapped
// fmt.Errorf — Russ Cox "Working with Errors in Go 1.13" canon.
var ErrNewPasswordRequired = errors.New("change_password: new password required")

// ErrPersonIDRequired surfaces when a Person-targeted command is
// dispatched with a zero PersonID. Hitting this is a wiring bug
// (RequireAuth + Subject guard should have short-circuited at the
// HTTP boundary); HTTP layer still maps to 400 / invalid_password
// to avoid leaking server-state. Typed sentinel for errors.Is.
var ErrPersonIDRequired = errors.New("change_password: person id required")

// ----- Handler ---------------------------------------------------------------

// ChangePasswordHandler applies a new password to the login of the session's membership (ADR
// 0079 amendment, goal 6: the person's logins in other companies are untouched) via the
// authenticated change-password flow per security.md "Password change":
//
//  1. Load person by ID (from JWT) and the login of the session's membership.
//  2. Reject globally-suspended (mirror login gates).
//  3. Check the new password against the caller's tenant password policy
//     (size bound first; nothing has been hashed yet), then verify the
//     current password against the stored hash.
//  4. Reject same-as-current (no-op + audit-noise reduction).
//  5. Run breach check on new password.
//  6. Hash new password with Argon2id.
//  7. In ONE unit of work: UpdateByID closure Login.ChangePassword(newHash)
//     — rotates its SecurityStamp + emits PasswordChangedEvent — and then the
//     person's refresh-token families in the company are revoked (reason
//     "password_changed").
//     The access token carries no family id, so the caller's own session is
//     ended too: the BFF signs in again with the new password. The outbox
//     subscriber that reacts to the event stays as an idempotent backstop.
type ChangePasswordHandler struct {
	persons       person.Repository
	logins        login.Repository
	families      refreshtoken.Repository
	tenants       tenant.Repository
	uow           pg.UnitOfWork
	breachChecker passwordpolicy.Checker
	now           func() time.Time
	newStamp      func() person.SecurityStamp
	gate          *argon2.Gate
	attempts      AttemptLimiter

	// verify overrides the gate's verify; nil in production. Tests swap it
	// (export_test.go) to run something between the verify and the write.
	verify func(ctx context.Context, password, encoded string) error
	log    *slog.Logger
}

// NewChangePasswordHandler wires the handler. breachChecker MUST be
// non-nil — a nil checker silently weakens security per security.md.
// attempts is the per-person budget of current-password checks (ADR 0068 D12) and is
// required too: without it the route is an unlimited password oracle.
// `now` is the explicit time source per the clock-injection refactor.
// `now` is required.
func NewChangePasswordHandler(persons person.Repository, logins login.Repository, families refreshtoken.Repository, tenants tenant.Repository, uow pg.UnitOfWork, breachChecker passwordpolicy.Checker, attempts AttemptLimiter, now func() time.Time, newStamp func() person.SecurityStamp) ChangePasswordHandler {
	if attempts == nil {
		panic("command: NewChangePasswordHandler attempt budget required")
	}
	if persons == nil || logins == nil {
		panic("command: NewChangePasswordHandler persons and logins repositories required")
	}
	if families == nil {
		panic("command: NewChangePasswordHandler families repository required")
	}
	if tenants == nil {
		panic("command: NewChangePasswordHandler tenants repository required")
	}
	if uow == nil {
		panic("command: NewChangePasswordHandler unit of work required")
	}
	if breachChecker == nil {
		panic("command: NewChangePasswordHandler breach checker required (use passwordpolicy.Noop only in tests)")
	}
	if now == nil || newStamp == nil {
		panic("command: NewChangePasswordHandler now and newStamp required")
	}
	return ChangePasswordHandler{
		persons:       persons,
		logins:        logins,
		families:      families,
		tenants:       tenants,
		uow:           uow,
		breachChecker: breachChecker,
		attempts:      attempts,
		now:           now,
		newStamp:      newStamp,
	}
}

// validate refuses a command missing its person or either password.
func (cmd ChangePasswordCommand) validate() error {
	switch {
	case cmd.PersonID.IsZero():
		return ErrPersonIDRequired
	case cmd.CurrentPassword == "":
		return ErrIncorrectCurrentPassword
	case cmd.NewPassword == "":
		return ErrNewPasswordRequired
	}
	return nil
}

// Handle executes the change-password flow.
func (h ChangePasswordHandler) Handle(ctx context.Context, cmd ChangePasswordCommand) error {
	if err := cmd.validate(); err != nil {
		return err
	}
	// A signed-in session asks for this: authenticated work, which keeps a share of
	// the gate that anonymous load cannot take.
	ctx = argon2.WithAuthenticated(ctx)

	// 0. Per-person attempt budget. The current password is checked here on a
	// route any signed-in session can reach, so a hijacked session could guess it
	// at the rate the global limiter allows (and burn an Argon2id verify per
	// guess). The check runs before any password work.
	if err := h.spendAttempt(cmd.PersonID); err != nil {
		return err
	}

	// 1-2. Load the person (a read, so the current password is verified BEFORE
	// the UpdateByID transaction) and refuse the states that mirror login.
	p, err := h.loadChangeable(ctx, cmd.PersonID)
	if err != nil {
		return err
	}
	l, err := h.loadLogin(ctx, cmd.PersonID, cmd.MembershipID)
	if err != nil {
		return err
	}

	// 3a. The new password against the caller's tenant policy. Cheap, bounded
	// (size first) and before any hashing, so a refused password costs no Argon2id
	// run. The answer tells the caller nothing about the account: it is a function
	// of the tenant's policy and the candidate alone.
	if err := h.checkPolicy(ctx, cmd.TenantID, cmd.NewPassword); err != nil {
		return err
	}

	// 3b. Verify current password. A current password over the size bound cannot
	// be the stored one (every password was bounded when it was set), so it is
	// answered as a mismatch without hashing it.
	if len(cmd.CurrentPassword) > tenant.MaxPasswordBytes {
		return ErrIncorrectCurrentPassword
	}
	verifiedHash := l.PasswordHash() // by value: the stored one may change before the write
	if err := h.verifyPassword(ctx, cmd.CurrentPassword, verifiedHash.String()); err != nil {
		if errors.Is(err, argon2.ErrFormat) {
			reportUnreadableHash(ctx, h.log, cmd.MembershipID)
			return ErrIncorrectCurrentPassword
		}
		if errors.Is(err, argon2.ErrMismatch) {
			return ErrIncorrectCurrentPassword
		}
		return fmt.Errorf("change_password: verify current: %w", err)
	}

	// 4. Reject same-as-current (defeats accidental no-op + audit noise).
	if cmd.CurrentPassword == cmd.NewPassword {
		return ErrPasswordSameAsCurrent
	}

	// 5. Breach check.
	if err := refuseBreached(ctx, h.breachChecker, cmd.NewPassword, p.Email().String(), p.FirstName(), p.LastName()); err != nil {
		return fmt.Errorf("change_password: %w", err)
	}

	// 6. Hash.
	newHashStr, err := h.gate.Hash(ctx, cmd.NewPassword)
	if err != nil {
		return fmt.Errorf("change_password: hash new: %w", err)
	}
	newHash, err := person.NewPasswordHash(newHashStr)
	if err != nil {
		return fmt.Errorf("change_password: wrap new hash: %w", err)
	}

	// 7. One unit of work: the password write + stamp rotation (aggregate +
	// outbox event) and the revocation of every refresh family. A crash or a
	// failure between the two rolls both back; the old password stays valid
	// together with the old sessions, never the new password with the old sessions.
	now := h.now()
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := h.logins.UpdateByID(ctx, l.Owner(), func(l *login.Login) (bool, error) {
			return true, applyPasswordChange(l, verifiedHash, newHash, h.newStamp(), now)
		}); err != nil {
			if errors.Is(err, login.ErrNotFound) {
				return ErrIncorrectCurrentPassword
			}
			return err
		}
		return revokeTenantFamilies(ctx, h.families, cmd.PersonID, l.TenantID(), "password_changed", now)
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrIncorrectCurrentPassword):
			return ErrIncorrectCurrentPassword
		case errors.Is(err, ErrTemporaryPasswordExpired):
			return ErrTemporaryPasswordExpired
		}
		return fmt.Errorf("change_password: persist: %w", err)
	}
	return nil
}

// applyPasswordChange runs inside the login's row lock. The login is loaded under
// that lock, so its hash is the committed password: if it is no longer the one the
// current password was verified against, a reset or another change committed in the
// gap, the proof the caller gave is for a credential that no longer exists, and
// writing now would let a stale session overwrite the victim's recovery.
//
// A temporary password past its lifetime is not changed either (re-review 2 RR2-M7): the
// session that signed in with it cannot outlive it, as sign-in and refresh refuse it.
func applyPasswordChange(l *login.Login, verified, newHash person.PasswordHash, stamp person.SecurityStamp, now time.Time) error {
	if l.PasswordHash() != verified {
		return ErrIncorrectCurrentPassword
	}
	if l.TemporaryPasswordExpired(now) {
		return ErrTemporaryPasswordExpired
	}
	return l.ChangePassword(newHash, stamp, now)
}

// verifyPassword is the one place the handler checks the current password.
func (h ChangePasswordHandler) verifyPassword(ctx context.Context, password, encoded string) error {
	if h.verify != nil {
		return h.verify(ctx, password, encoded)
	}
	return h.gate.Verify(ctx, password, encoded)
}

// policyFor returns the password policy of the caller's tenant, or the default
// when the command carries no tenant or the tenant row is gone (a person whose
// tenant row is missing can still rotate the credential). Any other read
// failure is an error, never a silent fallback to a weaker rule.
func (h ChangePasswordHandler) policyFor(ctx context.Context, id tenancy.ID) (tenant.PasswordPolicy, error) {
	if id.IsZero() {
		return tenant.DefaultPasswordPolicy(), nil
	}
	tn, err := h.tenants.GetByID(ctx, id)
	switch {
	case err == nil:
		return tn.Settings().EffectivePasswordPolicy(), nil
	case errors.Is(err, tenant.ErrNotFound):
		return tenant.DefaultPasswordPolicy(), nil
	default:
		return tenant.PasswordPolicy{}, fmt.Errorf("change_password: load tenant: %w", err)
	}
}

// WithArgonGate returns the handler with its password hashing and verification running under
// g (see [argon2.Gate]); a saturated gate refuses with [argon2.ErrBusy], which the
// HTTP layer answers 503. Without it the work is unbounded (tests only).
func (h ChangePasswordHandler) WithArgonGate(g *argon2.Gate) ChangePasswordHandler {
	h.gate = g
	return h
}

// AttemptLimiter is the per-key attempt budget the handler consults: Allow
// spends one attempt for key and, when the budget is exhausted, says how long
// until the next one. Consumer-defined; httpmw.KeyedLimiter implements it.
type AttemptLimiter interface {
	Allow(key string) (ok bool, retryAfter time.Duration)
}

// spendAttempt takes one attempt from the person's budget, or refuses with
// [signin.TooManyAttemptsError] carrying the wait.
func (h ChangePasswordHandler) spendAttempt(id person.ID) error {
	return spendAttempt(h.attempts, id.String())
}

// refuseBreached is the one breached and common password check of every password set
// (change, reset, create user, tenant registration; NIST SP 800-63B §5.1.1.2): it
// answers [ErrPasswordBreached] for a listed password, the checker's failure wrapped,
// and refuses outright when no checker is wired (fail closed: a password is never set
// unchecked).
//
// about are the person's own email and names: a password built on one of them is
// refused the same way (NIST SP 800-63B §5.1.1.2 context-specific words, review
// PSR-M2; [passwordpolicy.BuiltOn]).
func refuseBreached(ctx context.Context, checker passwordpolicy.Checker, plaintext string, about ...string) error {
	if checker == nil {
		return errors.New("breach checker not wired")
	}
	breached, err := checker.IsBreached(ctx, plaintext)
	if err != nil {
		return fmt.Errorf("breach check: %w", err)
	}
	if breached || passwordpolicy.BuiltOn(plaintext, about...) {
		return ErrPasswordBreached
	}
	return nil
}

// spendAttempt takes one attempt of key's budget in l, or refuses with [signin.TooManyAttemptsError]
// carrying the wait. A nil budget refuses too, with a plain wiring error (never unlimited,
// re-review 5 M1): however a handler was built, a missing limiter closes its route. The one
// spend of every per-person or per-session budget (change-password, refresh) and of every
// per-acting-person budget (an admin's password reset or email change, an email-change request).
func spendAttempt(l AttemptLimiter, key string) error {
	if l == nil {
		return errors.New("attempt budget not wired")
	}
	if ok, wait := l.Allow(key); !ok {
		return &signin.TooManyAttemptsError{RetryAfter: wait}
	}
	return nil
}

// loadLogin loads the login of the session's membership, answering one that is gone, another
// person's or without a password the way a wrong current password is answered.
func (h ChangePasswordHandler) loadLogin(ctx context.Context, who person.ID, id memberid.ID) (*login.Login, error) {
	if id.IsZero() {
		return nil, ErrIncorrectCurrentPassword
	}
	l, err := h.logins.GetByID(ctx, id)
	switch {
	case errors.Is(err, login.ErrNotFound):
		return nil, ErrIncorrectCurrentPassword
	case err != nil:
		return nil, fmt.Errorf("change_password: load login: %w", err)
	case l.PersonID() != who || !l.HasCredential():
		return nil, ErrIncorrectCurrentPassword
	}
	return l, nil
}

// loadChangeable loads the person and answers every refusal the way a wrong
// current password is answered, so ids and account states cannot be enumerated:
// no such person, globally suspended, deactivated (not [person.Person.MaySignIn]).
func (h ChangePasswordHandler) loadChangeable(ctx context.Context, id person.ID) (*person.Person, error) {
	p, err := h.persons.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, person.ErrNotFound) {
			return nil, ErrIncorrectCurrentPassword
		}
		return nil, fmt.Errorf("change_password: load person: %w", err)
	}
	if !p.MaySignIn() {
		return nil, ErrIncorrectCurrentPassword
	}
	return p, nil
}

// checkPolicy checks plaintext against the policy [ChangePasswordHandler.policyFor] resolves.
func (h ChangePasswordHandler) checkPolicy(ctx context.Context, id tenancy.ID, plaintext string) error {
	policy, err := h.policyFor(ctx, id)
	if err != nil {
		return err
	}
	return policy.Check(plaintext)
}
