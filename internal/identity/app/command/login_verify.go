package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

// signInVerifyFloor is K, the fewest Argon2id verifies any sign-in attempt runs: one (ADR 0079,
// owner ruling 2026-12-14, superseding fix round 1 I2's three). An attempt runs one verify per
// login it is tried on, the dummy hash standing in for a login that may not be checked (locked,
// over-long password), and a branch with no login to try (an unknown email, a person with no
// password) runs one dummy verify, so the time of an answer does not tell whether an email
// exists. It does tell, roughly, how many companies an email has (a person in N companies costs
// N verifies): the ruling's accepted cost, for one Argon2id check per ordinary sign-in, which
// lets a burst of sign-ins through the production gate.
const signInVerifyFloor = 1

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
// Every failure branch does the same work: one atomic write (the counter of each login
// tried, or the phantom counter for an address with no usable account), then
// max([signInVerifyFloor], N) password verifies (the real hash of each login not locked,
// the dummy hash for an unknown email, a terminal Person, a locked login, an over-long
// password and the padding).
// Branches with the same N cannot be told apart by count, status, body, header or
// concurrency behaviour; N itself shows in the time (ADR 0079, owner ruling
// 2026-12-14). The clock is read once, at the registration, on every branch, so
// Retry-After and the lock length match to the second. A window allows at most
// MaxFailedLogins real verifies per login: the attempts registered before its lock,
// the last of which is the one that locks.
func (h LoginHandler) resolveAndVerify(ctx context.Context, cmd LoginCommand) (verifiedLogin, error) {
	p, candidates, err := h.authRouter.ResolveByEmail(ctx, cmd.Email)
	unknown := errors.Is(err, person.ErrNotFound)
	if err != nil && !unknown {
		return verifiedLogin{}, fmt.Errorf("login: resolve auth routing: %w", err)
	}

	// The attempt's slot, before anything is written (see acquireSlot). The gate bounds
	// password work per person, never per address (owner decision 2026-11-29): the key is
	// the canonical email, the same derivation for every address, known or not.
	release, err := h.acquireSlot(argon2.WithPerson(ctx, signInPersonKey(cmd.Email)))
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

// attemptRealAccount is the attempt against a usable account: register on each login with a
// password, verify those an earlier attempt did not lock, the success clear. See
// [LoginHandler.resolveAndVerify]. A person none of whose logins has a password is the
// unknown-email attempt (the phantom counter): no login to count against.
//
// Once the registration committed, the attempt either goes on to the session step (Handle
// announces its locks after it) or ends here, refused or failed (a wrong password, an expired
// temporary password, the switched-off answer, a verify that could not run because the request
// is gone or the hashing pool is busy), and then its locks that stand are announced here, on
// every such exit (fix round 4, R3-1).
func (h LoginHandler) attemptRealAccount(ctx context.Context, cmd LoginCommand, p *person.Person, candidates []signin.Candidate) (verifiedLogin, error) {
	tried := withPassword(candidates)
	if len(tried) == 0 {
		return verifiedLogin{}, h.failWithoutAccount(ctx, cmd, nil)
	}

	// Register the attempt first, against each login it is tried on: the lock decision is read
	// from the rows it wrote, and a lock blocks that login only (fix round 1, C1).
	now := h.now()
	ids := make([]memberid.ID, len(tried))
	for i, c := range tried {
		ids[i] = c.Company.MembershipID
	}
	// A known browser counts on its own rows and never touches the login's (the device cookie); any
	// other counts on the login, as it always did.
	dev := h.recognise(cmd.Email, cmd.DeviceToken)
	counter, err := h.counterFor(ctx, dev, epochsOf(tried))
	if err != nil {
		return verifiedLogin{}, err
	}
	outs, err := counter.UpdateByIDsOnFailedLogins(ctx, ids, h.lockout, now)
	if err != nil {
		return verifiedLogin{}, fmt.Errorf("login: register attempt: %w", err)
	}
	v, err := h.verifyRegistered(ctx, cmd, verifiedLogin{person: p, attempts: outs, at: now, refused: attemptRefusal(outs, now), platform: activePlatformMember(candidates), counter: counter, device: dev}, tried)
	if err != nil {
		if aerr := h.announceLocks(ctx, counter, outs, now); aerr != nil {
			return verifiedLogin{}, aerr
		}
		return verifiedLogin{}, err
	}
	return v, nil
}

// verifyRegistered verifies the password of an attempt registered as v says against the logins
// it was tried on and answers the attempt for the session step, or why it ends here. See
// [LoginHandler.attemptRealAccount].
func (h LoginHandler) verifyRegistered(ctx context.Context, cmd LoginCommand, v verifiedLogin, tried []signin.Candidate) (verifiedLogin, error) {
	password, oversize := person.BoundedPassword(cmd.Password)
	// A login locked by an EARLIER attempt checks no real password (a dummy verify instead); the
	// attempt that crossed the threshold (JustLocked) is still checked, as before, so ten wrong
	// passwords lock and nine wrong plus the right one signs in, clearing only its own lock. A
	// login gone since the resolve is no match.
	open := func(c signin.Candidate) bool {
		o, ok := v.attempts[c.Company.MembershipID]
		return ok && (!o.LockedAt(v.at) || o.JustLocked)
	}
	matched, unreadable, err := h.matching(ctx, password, oversize, tried, open)
	if err != nil {
		return verifiedLogin{}, err
	}
	if err := h.uncount(ctx, v, unreadable); err != nil {
		return verifiedLogin{}, err
	}
	if len(matched) == 0 {
		// Already counted, once per login, by the registration: its locks stand.
		return verifiedLogin{}, v.refused
	}
	active, inactive, off := signin.SwitchedOff(matched)
	if off {
		return verifiedLogin{}, h.switchedOff(ctx, v, inactive)
	}
	var alive []signin.Candidate
	for _, c := range active {
		if !c.TemporaryPasswordExpired(v.at) {
			alive = append(alive, c)
		}
	}
	if len(alive) == 0 {
		// The right password, but an admin's temporary one whose lifetime is over (ADR 0078,
		// review ACR-C2): no session; the member asks their admin to reset it again. Only a
		// caller who knows the password learns this, so it is no account oracle; the
		// attempt's registration stands, as for any refused attempt (an expired temporary
		// password is no acceptance).
		return verifiedLogin{}, ErrTemporaryPasswordExpired
	}
	v.proven = alive
	return v, nil
}

// uncount takes this attempt's count back off the logins whose stored hash could not be read: no
// guess was checked against them. They leave v.attempts, so no lock of theirs is announced.
func (h LoginHandler) uncount(ctx context.Context, v verifiedLogin, unreadable []signin.Candidate) error {
	for _, c := range unreadable {
		id := c.Company.MembershipID
		if err := v.counter.UpdateByIDOnAcceptedElsewhere(ctx, id, v.attempts[id], v.at); err != nil && !errors.Is(err, login.ErrNotFound) {
			return fmt.Errorf("login: revert attempt: %w", err)
		}
		delete(v.attempts, id)
	}
	return nil
}

// matching verifies password against the login of each candidate that open admits and answers
// those it matched; a candidate open refuses, and every candidate of an over-long password (it
// cannot be a stored one), costs a dummy verify instead. It then pads with dummy verifies up to
// [signInVerifyFloor] (ADR 0079, owner ruling 2026-12-14), so every branch costs
// max(K, candidates) verifies. A candidate whose stored hash cannot be read matches nothing: it is
// reported, answered in unreadable and costs a dummy verify, so it looks like a wrong password from
// outside. The caller holds the attempt's gate slot.
func (h LoginHandler) matching(ctx context.Context, password string, oversize bool, candidates []signin.Candidate, open func(signin.Candidate) bool) (matched, unreadable []signin.Candidate, err error) {
	for _, c := range candidates {
		if oversize || !open(c) {
			if err := h.dummyVerify(ctx, password); err != nil {
				return nil, nil, err
			}
			continue
		}
		ok, err := h.passwordMatches(ctx, password, c.Hash.String())
		if errors.Is(err, argon2.ErrFormat) {
			reportUnreadableHash(ctx, h.log, c.Company.MembershipID)
			unreadable = append(unreadable, c)
			if err := h.dummyVerify(ctx, password); err != nil {
				return nil, nil, err
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if ok {
			matched = append(matched, c)
		}
	}
	for range signInVerifyFloor - len(candidates) {
		if err := h.dummyVerify(ctx, password); err != nil {
			return nil, nil, err
		}
	}
	return matched, unreadable, nil
}

// switchedOff answers a right password that matched only the logins of switched-off memberships
// (review M7): [ErrMembershipSwitchedOff], and the attempt's count on those logins is cleared (it
// is not a guess; a concurrent failure that locked one still answers the lock).
//
// Like the session step it runs in one transaction under the person lock (fix round 3, N3): the
// clears and undos commit together or not at all, and a refusal (a concurrent failure locked a
// matched login meanwhile, or a matched login's hash is no longer the verified one) leaves the
// attempt counted everywhere; the caller announces its locks that stand
// ([LoginHandler.attemptRealAccount]).
//
// After the clears it re-reads each matched login under a SHARE lock, as the session step does
// (fix round 4, R3-4): a login gone, moved to another person, or whose hash moved since the
// verify (a reset that committed meanwhile) is no acceptance, and the answer is the attempt's
// wrong-password refusal.
func (h LoginHandler) switchedOff(ctx context.Context, v verifiedLogin, matched []signin.Candidate) error {
	o := h.opener()
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := o.lockPerson(ctx, v.person.ID(), v.refused); err != nil {
			return err
		}
		if err := h.clearLogins(ctx, v, matched); err != nil {
			return err
		}
		for _, c := range matched {
			l, err := o.recheckLogin(ctx, c.Company.MembershipID, v.refused)
			if err != nil {
				return err
			}
			if l.PersonID() != v.person.ID() || l.PasswordHash() != c.Hash {
				return v.refused
			}
		}
		return nil
	})
	if err != nil {
		return refusalItself(err)
	}
	return ErrMembershipSwitchedOff
}

// signInPersonKey is the password-work gate's key of a sign-in ([argon2.WithPerson]): a
// SHA-256 of the canonical email, so the gate's in-memory map (held only while the
// attempt is in flight, never logged) never holds an address. Spellings of one address
// are one key; an unknown address gets one the same way.
func signInPersonKey(e email.Address) string {
	sum := sha256.Sum256([]byte(e.String()))
	return "signin:" + hex.EncodeToString(sum[:])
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

// passwordMatches is the one real-hash check of a refusal branch: true when password
// is the one encoded holds, false for a mismatch. A refusal to run the verify at all, an
// unreadable stored hash ([argon2.ErrFormat]) or an unexpected failure is an error. The caller holds the attempt's gate slot.
func (h LoginHandler) passwordMatches(ctx context.Context, password, encoded string) (bool, error) {
	err := h.verifyPassword(ctx, password, encoded)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, argon2.ErrMismatch):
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
// person without a password, a locked row and an over-long password use the dummy hash; every
// branch pads to [signInVerifyFloor]): it is
// the only way to know the password is right, which is the one case that answers
// [ErrAccountSuspended] (web contract A-2): the caller proved they own a credential, so naming
// the state reveals nothing a stranger could use. A wrong password stays the ordinary refusal,
// countdown included.
func (h LoginHandler) failWithoutAccount(ctx context.Context, cmd LoginCommand, terminal []signin.Candidate) error {
	password, oversize := person.BoundedPassword(cmd.Password)
	now := h.now()
	out, err := h.phantom.RegisterFailure(ctx, cmd.Email, h.lockout, now)
	if err != nil {
		return fmt.Errorf("login: register attempt: %w", err)
	}
	locked := out.LockedAt(now)
	// A locked row checks no real password: each of the terminal person's logins costs a dummy
	// verify instead, so the work matches a real account's locked logins.
	// The phantom counter counted, not a login's, so an unreadable hash has no count to take back.
	matched, _, err := h.matching(ctx, password, oversize, terminal, func(signin.Candidate) bool { return !locked })
	if err != nil {
		return err
	}
	if len(matched) > 0 {
		return ErrAccountSuspended
	}
	if locked {
		return newLockedError(out.LockedUntil, now)
	}
	return newInvalidCredentials(out.FailedCount)
}
