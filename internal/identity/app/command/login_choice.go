package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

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
// person row (no key update) and the success clear of the attempt's own count on each login the
// password proved, so the clears commit only together with what the transaction opens, and
// refuses a stored hash of the target login that is no longer the verified one. Every refusal is
// answered like a wrong password at the attempt's place in the countdown (review RG1-M1): a 401
// without the tries left would say the password was right.
func (h LoginHandler) verifiedCheck(v verifiedLogin, target signin.Candidate) credentialCheck {
	refused := v.refused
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
// (ADR 0079 and its amendment): in its own transaction it clears the offered logins' counts and re-reads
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
	refused := v.refused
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

// clearAttempt is the first step of the session transaction: it takes the person row (no key
// update: two concurrent sign-ins of one person are ordered on it instead of both holding the
// share lock of the re-read and deadlocking on the session write), then the right password clears
// the attempt's own count on each login it proved (in membership order, the order the
// registration locks them in), so the clears commit only with the session they open and roll back
// with any refusal after them (review RG1-C1: no reset unless a session is issued). A login that a
// concurrent failure locked while this attempt verified answers the lock and opens no session.
func (h LoginHandler) clearAttempt(ctx context.Context, v verifiedLogin, refused error) error {
	if err := h.opener().lockPerson(ctx, v.person.ID(), refused); err != nil {
		return err
	}
	// Every login row this transaction touches, in membership order, before the first write to one (N1).
	if err := h.opener().lockLogins(ctx, slices.Collect(maps.Keys(v.attempts)), provenIDs(v.proven)); err != nil {
		return err
	}
	return h.clearLogins(ctx, v, usableProven(v.proven))
}

// clearLogins settles the attempt on every login it was registered on, in membership order (the
// order the registration locks them in, so a concurrent registration never deadlocks with it), in
// the caller's transaction:
//   - the login of each of cs, which accepted the password, has the attempt's own count cleared
//     (fix round 1, C1: only a login's own success clears it);
//   - every other login has the attempt's count undone (fix round 2: an attempt is a failure only
//     when no current login accepts it), but ONLY when an accepting login's password is settled,
//     set before the lockout window began (fix round 3, N1, [login.PasswordSettled]): a password
//     set inside the window may be a guess its company's admin set to test another company's
//     login, so the attempt stays counted there, and a lock it set stands.
//
// It announces nothing: once the attempt is over, the caller announces each lock it set that
// still stands ([LoginHandler.announceLocks]), so a lock an undo lifted is never announced and a
// lock a rollback left standing always is. See [LoginHandler.clearAttempt].
func (h LoginHandler) clearLogins(ctx context.Context, v verifiedLogin, cs []signin.Candidate) error {
	accepted := make(map[membership.ID]bool, len(cs))
	undo := false
	for _, c := range cs {
		accepted[c.Company.MembershipID] = true
		undo = undo || login.PasswordSettled(c.PasswordSetAt, v.at)
	}
	for _, id := range slices.Sorted(maps.Keys(v.attempts)) {
		if !accepted[id] {
			if !undo {
				continue
			}
			// A login gone since the registration has nothing to undo.
			if err := v.counter.UpdateByIDOnAcceptedElsewhere(ctx, id, v.attempts[id], v.at); err != nil && !errors.Is(err, login.ErrNotFound) {
				return fmt.Errorf("login: revert attempt: %w", err)
			}
			continue
		}
		at := h.now()
		cleared, err := v.counter.UpdateByIDOnSuccessfulLogin(ctx, id, at, v.ownLock(id))
		switch {
		case errors.Is(err, login.ErrNotFound):
			return v.refused
		case err != nil:
			return fmt.Errorf("login: clear attempt: %w", err)
		case !cleared.Cleared:
			// A concurrent failure locked this login while this attempt verified.
			return newLockedError(cleared.LockedUntil, at)
		}
	}
	return nil
}

// verifiedLogin is what a successful verify hands to the session step.
type verifiedLogin struct {
	person *person.Person
	// proven are the Active memberships whose login the password matched (at least one), with
	// the hash each was verified against (captured BEFORE the verify: the session insert refuses
	// when the stored hash moved), by company name.
	proven []signin.Candidate
	// attempts is what the attempt's registration wrote on each login it was tried on, at at. The
	// session transaction clears the proven logins' (only the lock it set itself, never
	// another's) and may undo it on the rest; Handle then announces the locks that stand
	// ([LoginHandler.announceLocks]).
	attempts map[membership.ID]person.LockoutOutcome
	at       time.Time
	// refused is the attempt's answer as a wrong password ([attemptRefusal]): a refusal after
	// the verify answers with it, so it never says the password was right.
	refused error
	// platform: the person holds an Active membership of the platform company (a staff member), so
	// in the required mode they sign in with a second factor (production lane Task 14).
	platform bool
	// counter is what the attempt counted on: the login's own rows, or a known browser's (device).
	counter login.AttemptCounter
	// device is the known browser the attempt came from, nil for an unknown one.
	device *knownDevice
}

// ownLock is the lock this attempt's own registration set on the login of id when it crossed
// the threshold (zero for every other attempt): the only lock a right password clears.
func (v verifiedLogin) ownLock(id membership.ID) time.Time {
	if o := v.attempts[id]; o.JustLocked {
		return o.LockedUntil
	}
	return time.Time{}
}
