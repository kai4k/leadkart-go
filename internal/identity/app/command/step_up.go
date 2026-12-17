package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// ----- Step-up and the signed-in second-factor routes (production lane Task 15) -----------------
//
// A step-up is a second-factor code given again inside a signed-in session (spec call 9). Each code
// attempt counts toward the session login's 10-try lockout exactly as a code at sign-in does: the
// attempt is registered first, and a right code clears it in the transaction that records what the
// code proved. A wrong code answers [MfaCodeInvalidError]; on these routes the wire answer is 403
// (pre-flight F-S1), so the web's server never refreshes and replays a wrong code.

// ErrStepUpRequired refuses an action that needs a recent step-up (impersonation start, a new
// factor in place of one held, new recovery codes): the session's last step-up is older than
// [mfa.StepUpFreshFor], or there is none.
var ErrStepUpRequired = errors.New("mfa: a recent step-up is required")

// SignedInSession is the caller of a signed-in second-factor route, read from the verified access
// token: the person, the login the session signed in with (its membership id), the session and its
// last step-up, and whether it is a staff member's.
type SignedInSession struct {
	PersonID person.ID
	LoginID  membership.ID
	FamilyID refreshtoken.FamilyID
	StepUpAt time.Time
	// Platform is a session of the platform company: a staff member's (self enrolment is theirs only).
	Platform bool
}

// stepUpFresh reports whether s stepped up in the last [mfa.StepUpFreshFor].
func (s SignedInSession) stepUpFresh(now time.Time) bool {
	return mfa.SteppedUpWithin(s.StepUpAt, now, mfa.StepUpFreshFor)
}

// stepUpProvenWith reports whether s stepped up in the last [mfa.StepUpFreshFor] with factor f: at or
// after f was confirmed (to the second, as the token carries it), so a step-up made with a factor
// since replaced does not count (review sec2 I-1).
func (s SignedInSession) stepUpProvenWith(f *mfa.Factor, now time.Time) bool {
	return s.stepUpFresh(now) && !s.StepUpAt.Before(f.ConfirmedAt().Truncate(time.Second))
}

// StepUpGate is the impersonation gate's view of the second factor: who it asks (a person with a
// confirmed factor; everyone when Required) and the factors it reads.
type StepUpGate struct {
	Factors  mfa.Repository
	Required bool
}

// refuses reports whether the operator who, last stepped up at stepUpAt, must step up again before
// an action that needs [mfa.StepUpFreshFor].
func (g StepUpGate) refuses(ctx context.Context, who string, stepUpAt, now time.Time) error {
	if g.Factors == nil || mfa.SteppedUpWithin(stepUpAt, now, mfa.StepUpFreshFor) {
		return nil
	}
	if g.Required {
		return ErrStepUpRequired
	}
	f, err := g.Factors.GetLive(ctx, who)
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("mfa: read the factor: %w", err)
	case f.IsConfirmed():
		return ErrStepUpRequired
	}
	return nil
}

// confirmedFactor is the person's confirmed live factor; [ErrMfaNotOffered] when there is none.
func (h LoginHandler) confirmedFactor(ctx context.Context, who person.ID) (*mfa.Factor, error) {
	f, err := h.mfa.Factors.GetLive(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return nil, ErrMfaNotOffered
	case err != nil:
		return nil, fmt.Errorf("mfa: read the factor: %w", err)
	case !f.IsConfirmed():
		return nil, ErrMfaNotOffered
	}
	return f, nil
}

// signedInCode runs one code attempt of signed-in session s: the person's MFA budget is spent, the
// attempt registered on the session's login, then in ONE transaction the person row is held, prove
// checks the code, the attempt's count is cleared and then runs; the lock outcomes are announced
// last. A wrong code is [MfaCodeInvalidError] with the tries left (or the lock it set); a lock it
// trips doubles per lock in a row and is told to the person (review sec2 I-3).
func (h LoginHandler) signedInCode(ctx context.Context, s SignedInSession, prove, then func(ctx context.Context, now time.Time) error) error {
	if h.mfa.Factors == nil {
		return ErrMfaNotOffered
	}
	if err := spendAttempt(h.mfa.Attempts, s.PersonID.String()); err != nil {
		return err
	}
	now := h.now()
	held, err := h.heldFactor(ctx, s.PersonID)
	if err != nil {
		return err
	}
	outs, err := h.logins.UpdateByIDsOnFailedLogins(ctx, []membership.ID{s.LoginID}, h.codeLockout(held), now)
	if err != nil {
		return fmt.Errorf("mfa: register code attempt: %w", err)
	}
	err = h.codeInTx(ctx, s, outs, now, prove, then)
	if err != nil {
		if lerr := h.tellCodeLock(ctx, held, outs, now); lerr != nil {
			return lerr
		}
	}
	if aerr := h.announceLocks(ctx, outs, now); aerr != nil {
		return aerr
	}
	if errors.Is(err, errMfaWrongCode) {
		return mfaRefusal(outs, now)
	}
	return refusalItself(err)
}

func (h LoginHandler) codeInTx(ctx context.Context, s SignedInSession, outs map[membership.ID]person.LockoutOutcome, now time.Time,
	prove, then func(ctx context.Context, now time.Time) error,
) error {
	o := outs[s.LoginID]
	if o.LockedAt(now) && !o.JustLocked {
		return newLockedError(o.LockedUntil, now)
	}
	own := time.Time{}
	if o.JustLocked {
		own = o.LockedUntil
	}
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		opener := h.opener()
		opener.op = "mfa"
		if err := opener.lockPerson(ctx, s.PersonID, ErrSessionNotCurrent); err != nil {
			return err
		}
		if err := prove(ctx, now); err != nil {
			return err
		}
		cleared, err := h.logins.UpdateByIDOnSuccessfulLogin(ctx, s.LoginID, now, own)
		switch {
		case errors.Is(err, login.ErrNotFound):
			return ErrSessionNotCurrent
		case err != nil:
			return fmt.Errorf("mfa: clear attempt: %w", err)
		case !cleared.Cleared:
			return newLockedError(cleared.LockedUntil, now)
		}
		return then(ctx, now)
	})
}

// signedInProof is prove for a code of the confirmed factor f given in session s.
func (h LoginHandler) signedInProof(f *mfa.Factor, code string, s SignedInSession) func(ctx context.Context, now time.Time) error {
	return func(ctx context.Context, now time.Time) error {
		err := h.authenticate(ctx, f.ID(), code, now, s.LoginID, false)
		if errors.Is(err, ErrMfaChallengeExpired) {
			return ErrMfaNotOffered // the factor was revoked since it was read
		}
		return err
	}
}

// ----- POST /auth/step-up ---------------------------------------------------------------------

// StepUpCommand is a step-up of the session behind Claims, the verified access token.
type StepUpCommand struct {
	Session SignedInSession
	Claims  jwt.Claims
	Code    string
}

// StepUpResult is the session's access token again, carrying the step-up. It expires when the
// presented token did: a step-up never lengthens an access token.
type StepUpResult struct {
	AccessToken string
	ExpiresAt   time.Time
}

// StepUpHandler is POST /auth/step-up: the code of the person's confirmed factor records a step-up
// on the session ([refreshtoken.Family.StepUp], so every refresh carries it) and answers the access
// token with step_up_at. No factor: [ErrMfaNotOffered].
type StepUpHandler struct{ h LoginHandler }

// NewStepUp builds the step-up on the login's wiring.
func (h LoginHandler) NewStepUp() StepUpHandler { return StepUpHandler{h: h} }

// Handle steps up. See [StepUpHandler].
func (s StepUpHandler) Handle(ctx context.Context, cmd StepUpCommand) (StepUpResult, error) {
	if s.h.mfa.Factors == nil {
		return StepUpResult{}, ErrMfaNotOffered
	}
	f, err := s.h.confirmedFactor(ctx, cmd.Session.PersonID)
	if err != nil {
		return StepUpResult{}, err
	}
	var at time.Time
	err = s.h.signedInCode(ctx, cmd.Session, s.h.signedInProof(f, cmd.Code, cmd.Session), func(ctx context.Context, now time.Time) error {
		at = now
		err := s.h.families.UpdateByID(ctx, cmd.Session.FamilyID, func(fam *refreshtoken.Family) (bool, error) {
			if fam.PersonID() != cmd.Session.PersonID {
				return false, refreshtoken.ErrRevoked
			}
			return true, fam.StepUp(now)
		})
		if errors.Is(err, refreshtoken.ErrRevoked) || errors.Is(err, refreshtoken.ErrNotFound) {
			return ErrSessionNotCurrent
		}
		return err
	})
	if err != nil {
		return StepUpResult{}, err
	}
	return s.reissue(cmd.Claims, at)
}

// reissue is the presented token with step_up_at at, expiring when it did.
func (s StepUpHandler) reissue(c jwt.Claims, at time.Time) (StepUpResult, error) {
	if c.ExpiresAt == nil {
		return StepUpResult{}, ErrSessionNotCurrent
	}
	exp := c.ExpiresAt.Time
	ttl := exp.Sub(at)
	if ttl <= 0 {
		return StepUpResult{}, ErrSessionNotCurrent
	}
	tok, err := s.h.jwt.Issue(jwt.IssueArgs{
		PersonID: c.Subject, TenantID: c.TenantID, TenantSlug: c.TenantSlug, MembershipID: c.MembershipID,
		SecurityStamp: c.SecurityStamp, IsPlatform: c.IsPlatform, IsSuperUser: c.IsSuperUser,
		Permissions: c.Permissions, Rank: c.Rank, MustChangePassword: c.MustChangePassword,
		FamilyID: c.FamilyID, Amr: c.Amr, StepUpAt: at, TTL: ttl,
	})
	if err != nil {
		return StepUpResult{}, fmt.Errorf("step-up: issue jwt: %w", err)
	}
	return StepUpResult{AccessToken: tok, ExpiresAt: exp}, nil
}
