package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ----- Staff two-step sign-in (production lane Task 14, ADR staff-two-step) --------------------
//
// Order (spec "Two-step sign-in: order and modes", binding): password → second factor (or
// enrolment) → company choice → must-change-password. The login answers a person who must give a
// second factor with [MfaRequiredError] (mfa_required, or mfa_enrolment_required when the person
// has no factor and the mode is required), carrying a challenge token ([jwt.MfaChallengeTTL]);
// the factor step then goes on exactly as the password-only sign-in would have.
//
// The lockout. The password's attempt is NOT cleared when a factor is asked: it stays counted on
// every login it was tried on until the factor is given, and each code attempt is registered like
// a password attempt (one atomic count on each offered login, before the code is checked). So the
// password plus wrong codes share the one 10-try lockout, a right code clears the count with the
// session (in its transaction), and knowing the password does not reset the count a code guesser
// builds. A challenge allows [MfaChallengeAttempts] code attempts, then answers
// mfa_challenge_expired.

// MfaChallengeAttempts is how many code attempts one challenge token allows.
const MfaChallengeAttempts = 5

// totpSecretBytes is the TOTP secret size (RFC 4226 recommends 160 bits).
const totpSecretBytes = 20

// MfaEventEnqueuer writes the MFA integration events to the outbox in the unit of work open in ctx.
type MfaEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// MfaAttemptSpender is the per-person budget of the MFA routes (RateLimit.Mfa), kept in the store every
// replica shares (round 2 item 2), so N replicas allow the budget once, not N times.
type MfaAttemptSpender interface {
	// Spend takes one attempt of the person's budget at now; spent, ok is false and retryAfter the
	// wait until the next.
	Spend(ctx context.Context, personID string, now time.Time) (ok bool, retryAfter time.Duration, err error)
	// NotePasswordProven records, on the person's budget row in one atomic statement, that a correct
	// password was given in the window that ends at the person's next lock or full sign-in (round 3, I-A).
	NotePasswordProven(ctx context.Context, personID string, now time.Time) error
	// TakePasswordProven answers whether a correct password was noted and clears the note, in one atomic
	// statement. It joins the transaction open in ctx, when there is one.
	TakePasswordProven(ctx context.Context, personID string) (bool, error)
}

// spendMfaAttempt takes one attempt of the person's MFA budget, or refuses with
// [signin.TooManyAttemptsError] carrying the wait. A budget that cannot answer refuses too (fail
// closed: no code is checked unbudgeted).
func (h LoginHandler) spendMfaAttempt(ctx context.Context, personID string) error {
	if h.mfa.Attempts == nil {
		return errors.New("mfa attempt budget not wired")
	}
	ok, wait, err := h.mfa.Attempts.Spend(ctx, personID, h.now())
	if err != nil {
		return fmt.Errorf("mfa: attempt budget: %w", err)
	}
	if !ok {
		return &signin.TooManyAttemptsError{RetryAfter: wait}
	}
	return nil
}

// MfaChallengeStrikes counts each sign-in challenge's code attempts on its stored row and spends it,
// so the bound holds across replicas (review sec2 M-1) and a challenge is used once on every path
// (M-8). No in-process counter guards a security limit.
type MfaChallengeStrikes interface {
	// Strike counts one code attempt of challenge jti (its person and expiry recorded on the first)
	// in a transaction of its own, and answers the count after it and whether it was spent.
	Strike(ctx context.Context, jti, personID string, expiresAt time.Time) (strikes int, spent bool, err error)
	// Spend marks challenge jti used at now in the ambient transaction; false when it was already.
	Spend(ctx context.Context, jti string, now time.Time) (bool, error)
}

// MfaSettings is the second factor's wiring, shared by the sign-in and the signed-in MFA routes.
// The zero value (no Factors) asks nobody (unit tests of the password path).
type MfaSettings struct {
	// Log and RequestID report a lock notice that could not be written (round 3, M-D); both optional.
	Log       *slog.Logger
	RequestID func(context.Context) string
	Factors   mfa.Repository
	Box       mfa.SecretBox
	// Required is the staff mode (config Identity.StaffMfa): true forces a platform member with no
	// factor to enrol at sign-in; false (optional) asks only a person who holds a factor.
	Required bool
	Events   MfaEventEnqueuer
	// Attempts is the per-person budget of the MFA routes (RateLimit.Mfa), kept where every replica
	// shares it (round 2 item 2).
	Attempts MfaAttemptSpender
	// Strikes counts the code attempts of each challenge on its row, shared by every replica (at most
	// [MfaChallengeAttempts] in its lifetime), and spends it once (review sec2 M-1, M-8).
	Strikes     MfaChallengeStrikes
	NewFactorID func() string
	Rand        io.Reader
}

// asks reports whether the person must give a second factor at sign-in, and whether they enrol one:
// a person with a confirmed factor is asked in every mode; in required a platform member with none
// enrols.
func (s MfaSettings) asks(ctx context.Context, who person.ID, platform bool) (enrol, ask bool, err error) {
	if s.Factors == nil {
		return false, false, nil
	}
	f, err := s.Factors.GetLive(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
	case err != nil:
		return false, false, fmt.Errorf("mfa: read the factor: %w", err)
	case f.IsConfirmed():
		return false, true, nil
	}
	return s.Required && platform, s.Required && platform, nil
}

// WithMfa returns the login with its second factor wired.
func (h LoginHandler) WithMfa(s MfaSettings) LoginHandler {
	if s.Factors == nil || s.Box == nil || s.Events == nil || s.Attempts == nil || s.Strikes == nil || s.NewFactorID == nil || s.Rand == nil {
		panic("command: WithMfa factors, box, events, attempts, strikes, factor ids and randomness required")
	}
	h.mfa = s
	return h
}

// MfaChallenge is the challenge token a right password answers when a second factor is asked.
type MfaChallenge struct {
	Token     string
	ExpiresAt time.Time
}

// MfaRequiredError is the login's answer when the verified person must give a second factor
// (mfa_required) or enrol one first (Enrol: mfa_enrolment_required). Only ever returned after the
// password verified. No session exists.
type MfaRequiredError struct {
	Challenge MfaChallenge
	Enrol     bool
}

func (e *MfaRequiredError) Error() string {
	if e.Enrol {
		return "login: enrol a second factor"
	}
	return "login: a second factor is required"
}

// ErrMfaChallengeExpired refuses a challenge token that does not verify, has expired, has used its
// [MfaChallengeAttempts], or no longer matches the person's logins or sessions (a password changed,
// a session opened since): sign in again. Wire shape: 401 mfa_challenge_expired.
var ErrMfaChallengeExpired = errors.New("mfa: the challenge expired; sign in again")

// ErrMfaNotOffered refuses a second-factor action of a person to whom it is not offered (no
// factor to step up with; self enrolment of a person who is not staff). Wire: 403 mfa_not_offered.
var ErrMfaNotOffered = errors.New("mfa: not offered to this person")

// MfaCodeInvalidError is a wrong code: the attempt is counted toward the sign-in lockout, and
// AttemptsLeft is the countdown (401 mfa_code_invalid on login/mfa*, 403 on a signed-in route).
type MfaCodeInvalidError struct{ AttemptsLeft int }

func (e *MfaCodeInvalidError) Error() string { return "mfa: code invalid" }

// errMfaWrongCode is the factor check's refusal inside the session transaction (rolled back); the
// caller answers the attempt's countdown.
var errMfaWrongCode = errors.New("mfa: wrong code")

// mfaRefusal is a wrong code's answer from the attempt's registration: the lock when it locked,
// else the countdown.
func mfaRefusal(outs map[membership.ID]person.LockoutOutcome, now time.Time) error {
	r := login.RefusalOf(outs, now)
	if r.Locked() {
		return newLockedError(r.LockedUntil, now)
	}
	return &MfaCodeInvalidError{AttemptsLeft: max(person.MaxFailedLogins-r.Failed, 0)}
}

// challenge answers a verified person who must give a second factor: the logins the password
// proved (usable) are re-read under the person lock and bound into the token (their stamps, one
// fingerprint, and the count of sessions the person ever opened), as a company choice is. The
// attempt stays counted (see the package note above). An attempt whose own registration locked a
// login answers the lock: no code could clear it.
func (h LoginHandler) challenge(ctx context.Context, cmd LoginCommand, v verifiedLogin, usable []signin.Candidate, enrol bool) error {
	for _, c := range usable {
		if o := v.attempts[c.Company.MembershipID]; o.JustLocked {
			return newLockedError(o.LockedUntil, v.at)
		}
	}
	o := h.opener()
	who := v.person.ID()
	var opened int
	proofs := make([]refreshtoken.Proof, 0, len(usable))
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := o.lockPerson(ctx, who, v.refused); err != nil {
			return err
		}
		for _, c := range usable {
			l, err := o.recheckLogin(ctx, c.Company.MembershipID, v.refused)
			if err != nil {
				return err
			}
			if l.PersonID() != who || l.PasswordHash() != c.Hash {
				return v.refused
			}
			proofs = append(proofs, refreshtoken.Proof{MembershipID: c.Company.MembershipID.String(), Stamp: l.SecurityStamp().String()})
		}
		var err error
		if opened, err = h.families.CountForPerson(ctx, who); err != nil {
			return fmt.Errorf("login: count sessions: %w", err)
		}
		return nil
	})
	if err != nil {
		return refusalItself(err)
	}
	offered := make([]string, len(proofs))
	for i, p := range proofs {
		offered[i] = p.MembershipID
	}
	token, expires, err := h.jwt.IssueMfaChallenge(jwt.MfaChallengeArgs{
		PersonID: who.String(), SecurityStamp: signin.Fingerprint(proofs), Opened: opened, Offered: offered,
		Enrol: enrol, DeviceLabel: cmd.DeviceLabel,
	})
	if err != nil {
		return fmt.Errorf("login: issue MFA challenge: %w", err)
	}
	return &MfaRequiredError{Challenge: MfaChallenge{Token: token, ExpiresAt: expires}, Enrol: enrol}
}

// ----- The factor step ------------------------------------------------------------------------

// MfaLoginCommand answers a challenge with a code: a TOTP code or a recovery code.
type MfaLoginCommand struct {
	Token string
	Code  string
}

// MfaLoginHandler is POST /auth/login/mfa: the second factor of a person who holds one. A right
// code goes on exactly as the password-only sign-in: one company → the session (with
// must_change_password); several → [CompanyChoiceRequiredError]. A wrong code is
// [MfaCodeInvalidError] (or the lock), counted like a wrong password.
type MfaLoginHandler struct{ h LoginHandler }

// NewMfaLogin builds the factor step on the login's wiring.
func (h LoginHandler) NewMfaLogin() MfaLoginHandler { return MfaLoginHandler{h: h} }

// Handle verifies the challenge and the code. See [MfaLoginHandler].
func (m MfaLoginHandler) Handle(ctx context.Context, cmd MfaLoginCommand) (LoginResult, error) {
	c, err := m.h.challengeClaims(ctx, cmd.Token, false)
	if err != nil {
		return LoginResult{}, err
	}
	who := person.ID(c.Subject)
	prove := func(ctx context.Context, now time.Time) error {
		live, err := m.h.mfa.Factors.GetLive(ctx, who.String())
		switch {
		case errors.Is(err, mfa.ErrFactorNotFound):
			return ErrMfaChallengeExpired
		case err != nil:
			return fmt.Errorf("login: read the factor: %w", err)
		}
		return m.h.authenticate(ctx, live.ID(), cmd.Code, now, membership.ID(c.Offered[0]), true)
	}
	res, choice, err := m.h.afterFactor(ctx, c, prove)
	if err != nil {
		return LoginResult{}, err
	}
	if choice != nil {
		return LoginResult{}, &CompanyChoiceRequiredError{Choice: *choice}
	}
	return res, nil
}

// authenticate checks code against the person's factor id under its row lock, in the ambient
// transaction: a TOTP step is accepted once; a recovery code is spent and its use is announced
// ([integrationevents.MfaRecoveryCodeUsedV1]). A wrong code is [errMfaWrongCode]; a factor
// revoked or unconfirmed meanwhile is [ErrMfaChallengeExpired]. A sign-in (signIn) ends the factor's
// streak of second-factor locks in the same write. notify is the login whose company
// inbox is told of a recovery code spent.
func (h LoginHandler) authenticate(ctx context.Context, factorID, code string, now time.Time, notify membership.ID, signIn bool) error {
	var recovery bool
	var left int
	var owner string
	err := h.mfa.Factors.UpdateByID(ctx, factorID, func(f *mfa.Factor) (bool, error) {
		var err error
		if recovery, err = f.Authenticate(code, h.mfa.Box, now); err != nil {
			return false, err
		}
		left, owner = f.RecoveryCodesLeft(), f.PersonID()
		if signIn {
			f.ClearCodeLockStreak() // a successful sign-in ends the streak of locks (review sec2 I-3)
		}
		return true, nil
	})
	switch {
	case errors.Is(err, mfa.ErrCodeInvalid):
		return errMfaWrongCode
	case errors.Is(err, mfa.ErrRevoked), errors.Is(err, mfa.ErrNotConfirmed), errors.Is(err, mfa.ErrFactorNotFound):
		return ErrMfaChallengeExpired
	case err != nil:
		return fmt.Errorf("mfa: verify the code: %w", err)
	}
	if signIn {
		// the full sign-in ends the window: the note of a right password goes with the streak
		if _, err := h.mfa.Attempts.TakePasswordProven(ctx, owner); err != nil {
			return fmt.Errorf("mfa: clear the password note: %w", err)
		}
	}
	if !recovery {
		return nil
	}
	pid, fid, err := mfaEventIDs(owner, factorID)
	if err != nil {
		return err
	}
	l, err := h.logins.GetByID(ctx, notify)
	if err != nil {
		return fmt.Errorf("mfa: read the login told: %w", err)
	}
	tid := l.Owner().TenantID.String()
	if err := h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaRecoveryCodeUsedV1{
		PersonID: pid, FactorID: fid, CodesLeft: left, OccurredAtUTC: now.UTC(),
		NotifyTenantID: tid, NotifyMembershipID: notify.String(),
	}); err != nil {
		return fmt.Errorf("mfa: recovery code used event: %w", err)
	}
	return nil
}

// mfaEventIDs parses the person and factor ids an MFA event carries.
func mfaEventIDs(personID, factorID string) (uuid.UUID, uuid.UUID, error) {
	pid, err := uuid.Parse(personID)
	if err != nil {
		return uuid.UUID{}, uuid.UUID{}, fmt.Errorf("mfa event: person id: %w", err)
	}
	fid, err := uuid.Parse(factorID)
	if err != nil {
		return uuid.UUID{}, uuid.UUID{}, fmt.Errorf("mfa event: factor id: %w", err)
	}
	return pid, fid, nil
}

// challengeClaims verifies a challenge token of the kind asked (enrol or not) and spends one
// attempt of the person's MFA budget ([signin.TooManyAttemptsError] once spent).
func (h LoginHandler) challengeClaims(ctx context.Context, token string, enrol bool) (jwt.MfaChallengeClaims, error) {
	if h.mfa.Factors == nil {
		return jwt.MfaChallengeClaims{}, ErrMfaChallengeExpired
	}
	c, err := h.jwt.VerifyMfaChallenge(token)
	if err != nil || c.Enrol != enrol {
		return jwt.MfaChallengeClaims{}, ErrMfaChallengeExpired
	}
	if err := h.spendMfaAttempt(ctx, c.Subject); err != nil {
		return jwt.MfaChallengeClaims{}, err
	}
	return c, nil
}

// afterFactor runs one code attempt of challenge c and, when prove accepts the code, goes on as the
// password-only sign-in. In order:
//
//  1. One of the challenge's [MfaChallengeAttempts] is counted on its row (none left, or the challenge
//     spent: [ErrMfaChallengeExpired]).
//  2. The attempt is registered on each offered login, as a password attempt is: a login an earlier
//     attempt locked answers the lock and checks no code.
//  3. In ONE transaction: the person row (no key update), prove (the code, under the factor's row
//     lock), the success clear of this attempt's count on each offered login, the offered logins
//     re-read under a SHARE lock (their stamps' fingerprint and the sessions the person opened must
//     still be the challenge's), then either the session (one company; its family's mfa_at set) or,
//     for several, nothing more: the company choice token is issued after the commit, carrying the
//     second factor's time so the session it opens records it.
//  4. A wrong code rolls the transaction back and answers the registration's countdown (or the lock
//     it set); every lock the attempt set that still stands is announced.
func (h LoginHandler) afterFactor(ctx context.Context, c jwt.MfaChallengeClaims, prove func(ctx context.Context, now time.Time) error) (LoginResult, *CompanyChoice, error) {
	var expires time.Time
	if c.ExpiresAt != nil {
		expires = c.ExpiresAt.Time
	}
	n, spent, err := h.mfa.Strikes.Strike(ctx, c.ID, c.Subject, expires)
	if err != nil {
		return LoginResult{}, nil, fmt.Errorf("login: count the challenge's code attempt: %w", err)
	}
	if spent || n > MfaChallengeAttempts {
		return LoginResult{}, nil, ErrMfaChallengeExpired
	}
	who := person.ID(c.Subject)
	ids := make([]membership.ID, len(c.Offered))
	for i, id := range c.Offered {
		ids[i] = membership.ID(id)
	}
	now := h.now()
	held, err := h.heldFactor(ctx, who)
	if err != nil {
		return LoginResult{}, nil, err
	}
	outs, err := h.logins.UpdateByIDsOnFailedLogins(ctx, ids, h.codeLockout(held), now)
	if err != nil {
		return LoginResult{}, nil, fmt.Errorf("login: register code attempt: %w", err)
	}
	res, choice, err := h.factorSession(ctx, c, who, outs, now, prove)
	if err != nil {
		// a challenge exists only after a right password: the notice's condition holds
		h.tellLockOrLog(ctx, held, outs, now, true)
	}
	if aerr := h.announceLocks(ctx, outs, now); aerr != nil {
		return LoginResult{}, nil, aerr
	}
	return res, choice, err
}

// heldFactor is the person's live factor, nil when they hold none.
func (h LoginHandler) heldFactor(ctx context.Context, who person.ID) (*mfa.Factor, error) {
	f, err := h.mfa.Factors.GetLive(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return nil, nil //nolint:nilnil // no factor held is not an error: callers read nil as none
	case err != nil:
		return nil, fmt.Errorf("mfa: read the factor: %w", err)
	}
	return f, nil
}

// codeLockout is the lockout policy of a code attempt against held: the standard one, its lock
// doubled per second-factor lock in a row the holder has tripped, up to [mfa.MaxCodeLock] (review
// sec2 I-3). No factor held (an enrolment): the standard policy.
func (h LoginHandler) codeLockout(held *mfa.Factor) login.LockoutPolicy {
	p := h.lockout
	if held != nil {
		p.LockFor = mfa.CodeLockFor(p.LockFor, held.CodeLockStreak())
	}
	return p
}

// tellLock records a lock an attempt tripped for a person who holds a live factor, whichever step
// tripped it (the password or a code; round 3, I-A): the streak goes up, so the next lock doubles, and
// the person is told once per lock ([integrationevents.MfaCodeLockoutV1], a security notice: the
// password was right, the second factor was not) when the lock's window held a correct password:
// passwordKnown (a code attempt, a step-up) or the note on the person's budget row, taken here in the
// same transaction. Nothing when no factor is held or the attempt locked nothing.
func (h LoginHandler) tellLock(ctx context.Context, held *mfa.Factor, outs map[membership.ID]person.LockoutOutcome, now time.Time, passwordKnown bool) error {
	if held == nil {
		return nil
	}
	var notify membership.ID
	var until time.Time
	for _, id := range slices.Sorted(maps.Keys(outs)) {
		if o := outs[id]; o.JustLocked && o.LockedAt(now) {
			notify, until = id, o.LockedUntil
			break
		}
	}
	if notify == "" {
		return nil
	}
	pid, fid, err := mfaEventIDs(held.PersonID(), held.ID())
	if err != nil {
		return err
	}
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var streak int
		if err := h.mfa.Factors.UpdateByID(ctx, held.ID(), func(f *mfa.Factor) (bool, error) {
			f.RecordCodeLock()
			streak = f.CodeLockStreak()
			return true, nil
		}); err != nil {
			return fmt.Errorf("mfa: record the lock: %w", err)
		}
		proven, err := h.mfa.Attempts.TakePasswordProven(ctx, held.PersonID())
		if err != nil {
			return fmt.Errorf("mfa: take the password note: %w", err)
		}
		if !passwordKnown && !proven {
			return nil
		}
		l, err := h.logins.GetByID(ctx, notify)
		if err != nil {
			return fmt.Errorf("mfa: read the login told: %w", err)
		}
		return h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaCodeLockoutV1{
			PersonID: pid, FactorID: fid, LockedUntil: until.UTC(), Streak: streak,
			NotifyTenantID: l.Owner().TenantID.String(), NotifyMembershipID: notify.String(), OccurredAtUTC: now.UTC(),
		})
	})
	if err != nil {
		return fmt.Errorf("mfa: tell the lock: %w", err)
	}
	return nil
}

// factorSession is [LoginHandler.afterFactor] steps 2 to 4 once the attempt is registered as outs.
func (h LoginHandler) factorSession(ctx context.Context, c jwt.MfaChallengeClaims, who person.ID,
	outs map[membership.ID]person.LockoutOutcome, now time.Time, prove func(ctx context.Context, now time.Time) error,
) (LoginResult, *CompanyChoice, error) {
	for _, id := range slices.Sorted(maps.Keys(outs)) {
		if o := outs[id]; o.LockedAt(now) && !o.JustLocked {
			return LoginResult{}, nil, newLockedError(o.LockedUntil, now)
		}
	}
	s := &factorStep{h: h, o: h.opener(), c: c, who: who, outs: outs, now: now, prove: prove}
	s.o.op = "login mfa"
	if len(c.Offered) == 1 {
		res, err := s.o.open(ctx, sessionStart{
			check: credentialCheck{
				person: who, before: s.before, refused: ErrMfaChallengeExpired,
				proof: func(ctx context.Context, _ *person.Person, _ *login.Login) ([]refreshtoken.Proof, error) {
					return s.reproof(ctx)
				},
			},
			membership: membership.ID(c.Offered[0]), deviceLabel: deviceLabelOr(c.DeviceLabel), mfaAt: now,
		})
		if err != nil {
			return s.answer(err)
		}
		return res, nil, nil
	}
	proofs, addr, err := s.proveSeveral(ctx)
	if err != nil {
		return s.answer(err)
	}
	choice, err := h.companyChoiceAfterFactor(ctx, who, addr, proofs, s.opened, now)
	if err != nil {
		return LoginResult{}, nil, err
	}
	return LoginResult{}, choice, nil
}

// factorStep is one code attempt of a challenge inside the session transaction: the steps
// [LoginHandler.factorSession] runs before the session opens or the company choice is issued.
type factorStep struct {
	h      LoginHandler
	o      sessionOpener
	c      jwt.MfaChallengeClaims
	who    person.ID
	outs   map[membership.ID]person.LockoutOutcome
	now    time.Time
	prove  func(ctx context.Context, now time.Time) error
	opened int
}

// before locks the person, proves the code, spends the challenge (single use on every path), clears
// this attempt's count on each offered login and
// counts the sessions the person opened.
func (s *factorStep) before(ctx context.Context) error {
	if err := s.o.lockPerson(ctx, s.who, ErrMfaChallengeExpired); err != nil {
		return err
	}
	if err := s.prove(ctx, s.now); err != nil {
		return err
	}
	if err := s.spend(ctx); err != nil {
		return err
	}
	if err := s.clearAttempts(ctx); err != nil {
		return err
	}
	var err error
	if s.opened, err = s.h.families.CountForPerson(ctx, s.who); err != nil {
		return fmt.Errorf("login: count sessions: %w", err)
	}
	return nil
}

// clearAttempts is the success clear of this attempt's count on each offered login (a lock the
// attempt itself set is its own to lift).
func (s *factorStep) clearAttempts(ctx context.Context) error {
	for _, id := range slices.Sorted(maps.Keys(s.outs)) {
		own := time.Time{}
		if s.outs[id].JustLocked {
			own = s.outs[id].LockedUntil
		}
		cleared, err := s.h.logins.UpdateByIDOnSuccessfulLogin(ctx, id, s.h.now(), own)
		switch {
		case errors.Is(err, login.ErrNotFound):
			return ErrMfaChallengeExpired
		case err != nil:
			return fmt.Errorf("login: clear attempt: %w", err)
		case !cleared.Cleared:
			return newLockedError(cleared.LockedUntil, s.now)
		}
	}
	return nil
}

// reproof re-reads the offered logins under a SHARE lock: their stamps' fingerprint and the
// sessions the person opened must still be the challenge's.
func (s *factorStep) reproof(ctx context.Context) ([]refreshtoken.Proof, error) {
	proven := make([]refreshtoken.Proof, 0, len(s.c.Offered))
	for _, id := range s.c.Offered {
		l, err := s.o.recheckLogin(ctx, membership.ID(id), ErrMfaChallengeExpired)
		if err != nil {
			return nil, err
		}
		if l.PersonID() != s.who {
			return nil, ErrMfaChallengeExpired
		}
		proven = append(proven, refreshtoken.Proof{MembershipID: id, Stamp: l.SecurityStamp().String()})
	}
	if !s.c.Current(signin.Fingerprint(proven), s.opened) {
		return nil, ErrMfaChallengeExpired
	}
	return proven, nil
}

// proveSeveral is the transaction of a challenge that offered several companies: the code, the
// person still allowed to sign in, and the offered logins re-proven.
func (s *factorStep) proveSeveral(ctx context.Context) ([]refreshtoken.Proof, email.Address, error) {
	var proofs []refreshtoken.Proof
	var addr email.Address
	err := s.h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := s.before(ctx); err != nil {
			return err
		}
		cur, err := s.h.persons.GetByIDForShare(ctx, s.who)
		switch {
		case errors.Is(err, person.ErrNotFound):
			return ErrMfaChallengeExpired
		case err != nil:
			return fmt.Errorf("login: re-read person: %w", err)
		case !cur.MaySignIn():
			return ErrAccountSuspended
		}
		addr = cur.Email()
		proofs, err = s.reproof(ctx)
		return err
	})
	return proofs, addr, err
}

// answer maps a refused attempt: a wrong code is [MfaCodeInvalidError] with the tries left.
func (s *factorStep) answer(err error) (LoginResult, *CompanyChoice, error) {
	if errors.Is(err, errMfaWrongCode) {
		return LoginResult{}, nil, mfaRefusal(s.outs, s.now)
	}
	return LoginResult{}, nil, refusalItself(err)
}

// companyChoiceAfterFactor is the company choice of a person whose factor step proved several
// companies: the offered companies, in the order the sign-in listed them (by name), and a choice token
// bound to the same fingerprint and session count, carrying the second factor's time.
func (h LoginHandler) companyChoiceAfterFactor(ctx context.Context, who person.ID, addr email.Address, proofs []refreshtoken.Proof, opened int, mfaAt time.Time) (*CompanyChoice, error) {
	offered := make([]string, len(proofs))
	for i, p := range proofs {
		offered[i] = p.MembershipID
	}
	_, candidates, err := h.authRouter.ResolveByEmail(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("login mfa: resolve the companies: %w", err)
	}
	companies := make([]signin.Company, 0, len(proofs))
	for _, c := range candidates {
		if slices.Contains(offered, c.Company.MembershipID.String()) {
			companies = append(companies, c.Company)
		}
	}
	token, expires, err := h.jwt.IssueCompanyChoice(jwt.CompanyChoiceArgs{
		PersonID: who.String(), SecurityStamp: signin.Fingerprint(proofs), Opened: opened, Offered: offered, MfaAt: mfaAt,
	})
	if err != nil {
		return nil, fmt.Errorf("login mfa: issue company choice: %w", err)
	}
	return &CompanyChoice{Token: token, ExpiresAt: expires, Companies: companies}, nil
}

// deviceLabelOr is the challenge's device label, or a neutral one when the sign-in sent none.
func deviceLabelOr(label string) string {
	if label == "" {
		return "Unknown device"
	}
	return label
}

// activePlatformMember reports whether candidates hold an Active membership of the platform company:
// a staff member, who signs in with a second factor in the required mode.
func activePlatformMember(candidates []signin.Candidate) bool {
	return slices.ContainsFunc(candidates, func(c signin.Candidate) bool {
		return c.Active && c.Company.Slug == tenant.PlatformSlug
	})
}

// spend marks the challenge used inside the transaction that proved the code: a second right code on
// the same challenge (the next step, another recovery code) finds it spent (review sec2 M-8).
func (s *factorStep) spend(ctx context.Context) error {
	ok, err := s.h.mfa.Strikes.Spend(ctx, s.c.ID, s.now)
	switch {
	case err != nil:
		return fmt.Errorf("login: spend the challenge: %w", err)
	case !ok:
		return ErrMfaChallengeExpired
	}
	return nil
}

// heldFactorIfWired is [LoginHandler.heldFactor] for the password step, which also runs where no second
// factor is wired (the password-only handler): nil then.
func (h LoginHandler) heldFactorIfWired(ctx context.Context, who person.ID) (*mfa.Factor, error) {
	if h.mfa.Factors == nil {
		return nil, nil //nolint:nilnil // no second factor wired: nobody holds one
	}
	return h.heldFactor(ctx, who)
}

// tellLockOrLog is [LoginHandler.tellLock] for an attempt that has its own answer: a notice that cannot be
// written never replaces that answer and never skips the lock's announcement (round 3, M-D). The lock itself
// stands and the streak is written in the same transaction as the notice, so a failure here loses both; it
// is logged with the request id for the operator.
func (h LoginHandler) tellLockOrLog(ctx context.Context, held *mfa.Factor, outs map[membership.ID]person.LockoutOutcome, now time.Time, passwordKnown bool) {
	err := h.tellLock(ctx, held, outs, now, passwordKnown)
	if err == nil {
		return
	}
	log := h.mfa.Log
	if log == nil {
		log = slog.Default()
	}
	var requestID string
	if h.mfa.RequestID != nil {
		requestID = h.mfa.RequestID(ctx)
	}
	log.ErrorContext(ctx, "mfa: the second-factor lock notice was not written", "request_id", requestID, "err", err)
}
