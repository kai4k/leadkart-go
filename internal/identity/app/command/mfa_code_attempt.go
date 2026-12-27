package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ----- The code attempt (production lane B round 4) ---------------------------------------------
//
// Every second-factor code, at sign-in or signed in, is one [LoginHandler.attemptCode]. Two counters see it
// before it is checked, as the password step registers before it verifies, so N codes at once are never checked
// more often than the attempts left:
//
//   - The logins' own (the password's 10 tries in 15 minutes, 15 minutes' pause), one per login the attempt is
//     for. The same flat policy for everyone.
//   - The person's count of wrong codes of the factor they HOLD ([mfa.CodeCounts]): no window, so it cannot be
//     waited out, shared by every company, route and kind of code. Every tenth locks the codes for twice as
//     long as the lock before ([mfa.CodeLockPolicy]). A code is counted and tried in one transaction that holds
//     the count's row, and only a wrong one is committed, with the notice of the lock it sets; a right one is
//     never counted. Only a right code that is accepted (in the transaction of
//     what it opens) or a reset by LeadKart staff takes it back to zero: no password change, password reset,
//     replacement or new recovery codes do. A pending factor's first code guesses nothing (whoever gives it was
//     shown the secret), so it neither counts nor clears here.
//
// A code lock is named only to someone who gave the right password or holds a session; the password step never
// reports it.

// guess checks a code against a copy of the factor its person holds, writing nothing: nil when it is right at
// now. An attempt with no guess is a pending factor's first code.
type guess func(f *mfa.Factor, now time.Time) error

// guessOf is the guess that code is.
func (h LoginHandler) guessOf(code string) guess {
	return func(f *mfa.Factor, now time.Time) error {
		_, err := f.Authenticate(code, h.mfa.Box, now)
		return err
	}
}

// codeAttempt is one code given by who, as the counters registered it at now.
type codeAttempt struct {
	who person.ID
	now time.Time
	// notify is the login whose company inbox a code lock is told in.
	notify memberid.ID
	// logins is what the registration wrote on each login the attempt is for.
	logins map[memberid.ID]person.LockoutOutcome
	// held: the code is one of the factor the person holds, counted as codes.
	held  bool
	codes mfa.CodeAttempt
}

// attemptCode registers one code of who for logins ids (g: a guess at the factor they hold; nil: a pending
// factor's first code), runs check when both counters let it be checked, and answers check's outcome: a wrong
// code ([errMfaWrongCode]) is [MfaCodeInvalidError] with the tries left, or the lock it set. check runs its
// own transaction, proves the code and clears the attempt in it ([LoginHandler.clearCodes]).
//
// A code given while the codes are locked is refused first and counts nowhere; one for a login an earlier
// attempt locked is refused before it is counted as a code.
func (h LoginHandler) attemptCode(ctx context.Context, who person.ID, ids []memberid.ID, counter login.AttemptCounter, g guess, check func(ctx context.Context, a codeAttempt) error) error {
	a := codeAttempt{who: who, now: h.now(), notify: ids[0], held: g != nil}
	if a.held {
		c, err := h.mfa.Codes.Get(ctx, who.String())
		if err != nil {
			return fmt.Errorf("mfa: read the code lock: %w", err)
		}
		if c.LockedAt(a.now) {
			return newLockedError(c.LockedUntil, a.now)
		}
	}
	var err error
	if a.logins, err = counter.UpdateByIDsOnFailedLogins(ctx, ids, h.lockout, a.now); err != nil {
		return fmt.Errorf("mfa: register code attempt: %w", err)
	}
	switch until := a.earlierLoginLock(); {
	case !until.IsZero():
		err = newLockedError(until, a.now)
	case a.held:
		err = h.registerCode(ctx, &a, g)
	}
	if err == nil {
		err = check(ctx, a)
	}
	if errors.Is(err, errMfaWrongCode) {
		return a.wrong()
	}
	return refusalItself(err)
}

// earlierLoginLock is the latest lock an earlier attempt set on a login of the attempt, zero when none: its
// code is not checked.
func (a codeAttempt) earlierLoginLock() time.Time {
	var until time.Time
	for _, o := range a.logins {
		if o.LockedAt(a.now) && !o.JustLocked && o.LockedUntil.After(until) {
			until = o.LockedUntil
		}
	}
	return until
}

// wrong is a wrong code's answer: the later of the locks it set, else the fewer of the tries either counter
// leaves.
func (a codeAttempt) wrong() error {
	r := login.RefusalOf(a.logins, a.now)
	until, left := r.LockedUntil, max(person.MaxFailedLogins-r.Failed, 0)
	if a.held {
		left = min(left, a.codes.Left(mfa.StandardCodeLockPolicy()))
		if own := a.codes.OwnLock(); own.After(until) {
			until = own
		}
	}
	if !until.IsZero() {
		return newLockedError(until, a.now)
	}
	return &MfaCodeInvalidError{AttemptsLeft: left}
}

// errNotAWrongCode rolls a registration back: only a wrong code is counted.
var errNotAWrongCode = errors.New("mfa: not a wrong code")

// registerCode counts a's code and tries it against a copy of the factor in one transaction, and refuses it
// when a lock stands. Only a wrong code commits, together with the notice of the lock it sets: a lock is never
// stored without its notice. Any other code leaves the count as it was, for the check to decide under the
// factor's lock. A registration that fails, the notice included, answers nothing about the code.
func (h LoginHandler) registerCode(ctx context.Context, a *codeAttempt, g guess) error {
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var err error
		a.codes, err = h.mfa.Codes.Register(ctx, a.who.String(), mfa.StandardCodeLockPolicy(), a.now)
		if err != nil || !a.codes.Counted {
			return err
		}
		f, err := h.mfa.Factors.GetLive(ctx, a.who.String())
		switch {
		case errors.Is(err, mfa.ErrFactorNotFound):
			return errNotAWrongCode // reset since the challenge: nothing to guess at
		case err != nil:
			return fmt.Errorf("mfa: read the factor: %w", err)
		case !errors.Is(g(f, a.now), mfa.ErrCodeInvalid):
			return errNotAWrongCode
		case a.codes.LocksCodes():
			return h.tellLock(ctx, f, *a)
		}
		return nil
	})
	switch {
	case errors.Is(err, errNotAWrongCode):
		a.codes.Failed, a.codes.LockedUntil = a.codes.Failed-1, time.Time{} // the count as it stands
	case err != nil:
		return fmt.Errorf("mfa: count the code: %w", err)
	case !a.codes.Counted:
		return newLockedError(a.codes.LockedUntil, a.now)
	}
	return nil
}

// clearCodes takes the person's code count back to zero in the ambient transaction, the one that opens what
// a's right code opens. A lock set meanwhile stands: the answer is that lock and nothing opens.
// Wrong codes the count held that no lock told are told in the same transaction, from [mfa.WrongCodesTold] of
// them on: guesses that stop short of a lock never end in silence (round 5, F1b). A notice that cannot be
// written therefore opens nothing.
func (h LoginHandler) clearCodes(ctx context.Context, a codeAttempt) error {
	if !a.held {
		return nil
	}
	was, cleared, err := h.mfa.Codes.Clear(ctx, a.who.String(), h.now())
	switch {
	case err != nil:
		return fmt.Errorf("mfa: clear the code count: %w", err)
	case !cleared:
		return newLockedError(was.LockedUntil, a.now)
	}
	wrong, afterLock := was.Untold(mfa.StandardCodeLockPolicy())
	if wrong < mfa.WrongCodesTold {
		return nil
	}
	return h.tellWrongCodes(ctx, a, wrong, afterLock)
}

// tellWrongCodes writes the notice of the wrong codes a's right code ended ([integrationevents.MfaWrongCodesV1]),
// in the ambient transaction.
func (h LoginHandler) tellWrongCodes(ctx context.Context, a codeAttempt, wrong int, afterLock bool) error {
	f, err := h.mfa.Factors.GetLive(ctx, a.who.String())
	if err != nil {
		return fmt.Errorf("mfa: read the factor: %w", err)
	}
	pid, fid, err := mfaEventIDs(f.PersonID(), f.ID())
	if err != nil {
		return err
	}
	inbox, err := h.inboxTold(ctx, a.notify)
	if err != nil {
		return err
	}
	if err := h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaWrongCodesV1{
		PersonID: pid, FactorID: fid, WrongCodes: wrong, AfterLock: afterLock,
		NotifyTenantID: inbox, NotifyMembershipID: a.notify.String(), OccurredAtUTC: a.now.UTC(),
	}); err != nil {
		return fmt.Errorf("mfa: wrong codes event: %w", err)
	}
	return nil
}

// inboxTold is the company whose inbox a notice for login id goes to.
func (h LoginHandler) inboxTold(ctx context.Context, id memberid.ID) (tenantID string, err error) {
	l, err := h.logins.GetByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("mfa: read the login told: %w", err)
	}
	return l.Owner().TenantID.String(), nil
}

// tellLock writes the one security notice of the code lock a's code set ([integrationevents.MfaCodeLockoutV1])
// to the outbox, in the ambient transaction.
func (h LoginHandler) tellLock(ctx context.Context, f *mfa.Factor, a codeAttempt) error {
	pid, fid, err := mfaEventIDs(f.PersonID(), f.ID())
	if err != nil {
		return err
	}
	inbox, err := h.inboxTold(ctx, a.notify)
	if err != nil {
		return err
	}
	if err := h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaCodeLockoutV1{
		PersonID: pid, FactorID: fid, LockedUntil: a.codes.LockedUntil.UTC(), Streak: a.codes.Streak(mfa.StandardCodeLockPolicy()),
		NotifyTenantID: inbox, NotifyMembershipID: a.notify.String(), OccurredAtUTC: a.now.UTC(),
	}); err != nil {
		return fmt.Errorf("mfa: code lock event: %w", err)
	}
	return nil
}
