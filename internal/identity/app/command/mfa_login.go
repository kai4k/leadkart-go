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
// The lockouts. The password's attempt is NOT cleared when a factor is asked: it stays counted on
// every login it was tried on until the factor is given, and each code attempt is registered like
// a password attempt (one atomic count on each offered login, before the code is checked). So the
// password plus wrong codes share the login's one 10-try lockout, a right code clears the count
// with the session (in its transaction), and knowing the password does not reset the count a code
// guesser builds. That lockout has a window; the person's own count of wrong codes has none (see
// [LoginHandler.attemptCode]). A challenge allows [MfaChallengeAttempts] code attempts, then
// answers mfa_challenge_expired.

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
	// Log reports a lock notice that could not be written (round 3, M-D); RequestID names the request in that line (optional).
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
	// Codes is each person's count of wrong codes of the factor they hold and the lock on them (round 4).
	Codes mfa.CodeCounts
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
	if s.Factors == nil || s.Box == nil || s.Log == nil || s.Events == nil || s.Attempts == nil || s.Codes == nil || s.Strikes == nil || s.NewFactorID == nil || s.Rand == nil {
		panic("command: WithMfa factors, box, logger, events, attempts, code counts, strikes, factor ids and randomness required")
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

// MfaCodeInvalidError is a wrong code: the attempt is counted toward the sign-in lockout and, a held
// factor's, the person's code lockout; AttemptsLeft is the fewer of the tries either leaves (401
// mfa_code_invalid on login/mfa*, 403 on a signed-in route).
type MfaCodeInvalidError struct{ AttemptsLeft int }

func (e *MfaCodeInvalidError) Error() string { return "mfa: code invalid" }

// errMfaWrongCode is the factor check's refusal inside the session transaction (rolled back); the
// caller answers the attempt's countdown.
var errMfaWrongCode = errors.New("mfa: wrong code")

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
		Enrol: enrol, DeviceLabel: cmd.DeviceLabel, Device: v.device.digestOf(),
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
	// DeviceToken is the one the browser holds (empty: none); a sign-in that opens a session answers it renewed.
	DeviceToken DeviceToken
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
	c, counter, err := m.h.secondStep(ctx, cmd.Token, false, cmd.DeviceToken)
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
		return m.h.authenticate(ctx, live.ID(), cmd.Code, now, membership.ID(c.Offered[0]))
	}
	res, choice, err := m.h.afterFactor(ctx, c, counter, m.h.guessOf(cmd.Code), cmd.DeviceToken, prove)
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
// revoked or unconfirmed meanwhile is [ErrMfaChallengeExpired]. notify is the login whose company
// inbox is told of a recovery code spent.
func (h LoginHandler) authenticate(ctx context.Context, factorID, code string, now time.Time, notify membership.ID) error {
	var recovery bool
	var left int
	var owner string
	err := h.mfa.Factors.UpdateByID(ctx, factorID, func(f *mfa.Factor) (bool, error) {
		var err error
		if recovery, err = f.Authenticate(code, h.mfa.Box, now); err != nil {
			return false, err
		}
		left, owner = f.RecoveryCodesLeft(), f.PersonID()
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
	if !recovery {
		return nil
	}
	pid, fid, err := mfaEventIDs(owner, factorID)
	if err != nil {
		return err
	}
	tid, err := h.inboxTold(ctx, notify)
	if err != nil {
		return err
	}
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
	c, err := h.verifiedChallenge(token, enrol)
	if err != nil {
		return jwt.MfaChallengeClaims{}, err
	}
	if err := h.spendMfaAttempt(ctx, c.Subject); err != nil {
		return jwt.MfaChallengeClaims{}, err
	}
	return c, nil
}

// verifiedChallenge verifies a challenge token of the kind asked and spends nothing.
func (h LoginHandler) verifiedChallenge(token string, enrol bool) (jwt.MfaChallengeClaims, error) {
	if h.mfa.Factors == nil {
		return jwt.MfaChallengeClaims{}, ErrMfaChallengeExpired
	}
	c, err := h.jwt.VerifyMfaChallenge(token)
	if err != nil || c.Enrol != enrol {
		return jwt.MfaChallengeClaims{}, ErrMfaChallengeExpired
	}
	return c, nil
}

// secondStep is a second step's challenge, verified and answered by the browser it was bound to, and only then
// is the person's MFA budget spent: a step the browser fails spends nothing (F7 re-review N4), neither the
// challenge's attempt nor the budget. It answers the counter the password step counted on.
func (h LoginHandler) secondStep(ctx context.Context, token string, enrol bool, device DeviceToken) (jwt.MfaChallengeClaims, login.AttemptCounter, error) {
	c, err := h.verifiedChallenge(token, enrol)
	if err != nil {
		return jwt.MfaChallengeClaims{}, nil, err
	}
	counter, err := h.counterOfChallenge(ctx, c, device, offeredIDs(c))
	if err != nil {
		return jwt.MfaChallengeClaims{}, nil, err
	}
	if err := h.spendMfaAttempt(ctx, c.Subject); err != nil {
		return jwt.MfaChallengeClaims{}, nil, err
	}
	return c, counter, nil
}

// offeredIDs are the memberships a challenge offered.
func offeredIDs(c jwt.MfaChallengeClaims) []membership.ID { return membershipIDsOf(c.Offered) }

// afterFactor runs one code attempt of challenge c (counter: where the password step counted, from [LoginHandler.secondStep]; g: the guess at the held factor, nil for an enrolment's
// first code) and, when prove accepts the code, goes on as the password-only sign-in. In order:
//
//  1. The challenge must be current ([LoginHandler.challengeCurrent]): one issued before a sign-in, a
//     changed password or a factor reset is [ErrMfaChallengeExpired], its code counted nowhere and never
//     tried (round 5, F5). Step 4 checks again, for what changes meanwhile.
//  2. A challenge bound to a known browser is answered by that browser only ([LoginHandler.secondStep]):
//     the check runs before the person's MFA budget or an attempt is spent, so a wrong-browser step costs the owner none.
//     One of the challenge's [MfaChallengeAttempts] is counted on its row (none left, or the challenge
//     spent: [ErrMfaChallengeExpired]).
//  3. The attempt is registered on each offered login, as a password attempt is, and a guess on the
//     person's code count ([LoginHandler.attemptCode]): a lock an earlier attempt set on either answers
//     the lock and checks no code.
//  4. In ONE transaction: the person row (no key update), prove (the code, under the factor's row
//     lock), the success clear of the code count and of this attempt's count on each offered login, the offered logins
//     re-read under a SHARE lock (their stamps' fingerprint and the sessions the person opened must
//     still be the challenge's), then either the session (one company; its family's mfa_at set) or,
//     for several, nothing more: the company choice token is issued after the commit, carrying the
//     second factor's time so the session it opens records it.
//  5. A wrong code rolls the transaction back and answers the registration's countdown (or the lock
//     it set); every lock the attempt set that still stands is announced.
func (h LoginHandler) afterFactor(ctx context.Context, c jwt.MfaChallengeClaims, counter login.AttemptCounter, g guess, device DeviceToken, prove func(ctx context.Context, now time.Time) error) (LoginResult, *CompanyChoice, error) {
	// Plain reads: the locks of a check outside step 4 would hold nothing once it is over.
	if err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		return h.challengeCurrent(ctx, c, h.logins.GetByID)
	}); err != nil {
		return LoginResult{}, nil, err
	}
	ids := offeredIDs(c)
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
	var res LoginResult
	var choice *CompanyChoice
	err = h.attemptCode(ctx, person.ID(c.Subject), ids, counter, g, func(ctx context.Context, a codeAttempt) error {
		var err error
		res, choice, err = h.factorSession(ctx, c, a, device, counter, prove)
		return err
	})
	if err != nil {
		return LoginResult{}, nil, err
	}
	return res, choice, nil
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

// factorSession is [LoginHandler.afterFactor] step 4, for the attempt registered as a.
func (h LoginHandler) factorSession(ctx context.Context, c jwt.MfaChallengeClaims, a codeAttempt, device DeviceToken, counter login.AttemptCounter, prove func(ctx context.Context, now time.Time) error) (LoginResult, *CompanyChoice, error) {
	s := &factorStep{h: h, o: h.opener(), c: c, who: a.who, attempt: a, prove: prove, counter: counter}
	s.o.op = "login mfa"
	if len(c.Offered) == 1 {
		res, err := s.o.open(ctx, sessionStart{
			check: credentialCheck{
				person: a.who, before: s.before, refused: ErrMfaChallengeExpired,
				proof: func(ctx context.Context, _ *person.Person, _ *login.Login) ([]refreshtoken.Proof, error) {
					return s.reproof(ctx)
				},
			},
			membership: membership.ID(c.Offered[0]), deviceLabel: deviceLabelOr(c.DeviceLabel), mfaAt: a.now,
			device: &deviceGrant{presented: device, proven: membershipIDsOf(c.Offered)},
		})
		return res, nil, err
	}
	proofs, addr, err := s.proveSeveral(ctx)
	if err != nil {
		return LoginResult{}, nil, err
	}
	choice, err := h.companyChoiceAfterFactor(ctx, a.who, addr, proofs, s.opened, a.now)
	if err != nil {
		return LoginResult{}, nil, err
	}
	return LoginResult{}, choice, nil
}

// factorStep is one code attempt of a challenge inside the session transaction: the steps
// [LoginHandler.factorSession] runs before the session opens or the company choice is issued.
type factorStep struct {
	h   LoginHandler
	o   sessionOpener
	c   jwt.MfaChallengeClaims
	who person.ID
	// attempt is the code attempt as registered (zero where a challenge is only rechecked).
	attempt codeAttempt
	prove   func(ctx context.Context, now time.Time) error
	opened  int
	// counter is what the sign-in's password step counted on: the login's own rows or a known browser's.
	counter login.AttemptCounter
}

// before locks the person, proves the code, spends the challenge (single use on every path), clears
// the person's code count and this attempt's count on each offered login and counts the sessions the
// person opened.
func (s *factorStep) before(ctx context.Context) error {
	if err := s.o.lockPerson(ctx, s.who, ErrMfaChallengeExpired); err != nil {
		return err
	}
	if err := s.prove(ctx, s.attempt.now); err != nil {
		return err
	}
	if err := s.spend(ctx); err != nil {
		return err
	}
	if err := s.h.clearCodes(ctx, s.attempt); err != nil {
		return err
	}
	// Every login row from here on, in membership order, before the first write to one (N1): the clear below
	// runs in membership order, the re-proof in company-name order.
	if err := s.o.lockLogins(ctx, slices.Collect(maps.Keys(s.attempt.logins)), membershipIDsOf(s.c.Offered)); err != nil {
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
	for _, id := range slices.Sorted(maps.Keys(s.attempt.logins)) {
		own := time.Time{}
		if o := s.attempt.logins[id]; o.JustLocked {
			own = o.LockedUntil
		}
		cleared, err := s.counter.UpdateByIDOnSuccessfulLogin(ctx, id, s.h.now(), own)
		switch {
		case errors.Is(err, login.ErrNotFound):
			return ErrMfaChallengeExpired
		case err != nil:
			return fmt.Errorf("login: clear attempt: %w", err)
		case !cleared.Cleared:
			return newLockedError(cleared.LockedUntil, s.attempt.now)
		}
	}
	return nil
}

// reproof re-reads the offered logins under a SHARE lock: their stamps' fingerprint and the
// sessions the person opened must still be the challenge's.
func (s *factorStep) reproof(ctx context.Context) ([]refreshtoken.Proof, error) {
	return s.reproofBy(ctx, s.h.logins.GetByIDForShare)
}

func (s *factorStep) reproofBy(ctx context.Context, read loginRead) ([]refreshtoken.Proof, error) {
	proven := make([]refreshtoken.Proof, 0, len(s.c.Offered))
	for _, id := range s.c.Offered {
		l, err := s.o.recheckLoginBy(ctx, read, membership.ID(id), ErrMfaChallengeExpired)
		if err != nil {
			return nil, err
		}
		if l.PersonID() != s.who {
			return nil, ErrMfaChallengeExpired
		}
		proven = append(proven, refreshtoken.Proof{MembershipID: id, Stamp: l.SecurityStamp().String()})
	}
	if !s.h.jwt.MfaChallengeCurrent(s.c, signin.Fingerprint(proven), s.opened) {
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
	ok, err := s.h.mfa.Strikes.Spend(ctx, s.c.ID, s.attempt.now)
	switch {
	case err != nil:
		return fmt.Errorf("login: spend the challenge: %w", err)
	case !ok:
		return ErrMfaChallengeExpired
	}
	return nil
}
