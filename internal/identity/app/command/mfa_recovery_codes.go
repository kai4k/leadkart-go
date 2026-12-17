package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ----- Self-service from Security (production lane Task 15) ----------------------------------
//
// A signed-in staff member replaces the factor they hold (after a step-up proven with it),
// confirms it with its first code, and replaces their recovery codes (after a step-up). None of
// these answers a token: the session is unchanged (pre-flight F-B4), and none is captured for
// replay (their answers hold a secret, F-S5).

// selfEnrolmentReason is the revoke reason of the factor a confirmed replacement replaces, and of a
// pending replacement a new start abandons.
const selfEnrolmentReason = "replaced by a new enrolment"

// revokeReasonMfaReplaced is the stable label of the other sessions a replacement ends.
const revokeReasonMfaReplaced = "mfa_replaced"

// MeMfaEnrolmentHandler is POST /auth/me/mfa/enrolment: a pending factor in place of the one held
// (its secret and otpauth URI). Self enrolment is offered to staff only (spec call 8: a platform
// session; anyone else [ErrMfaNotOffered]) and only as a replacement: it needs a live factor
// ([ErrMfaNotOffered] without one, so nothing in optional enrols from Security) and a step-up in the
// last [mfa.StepUpFreshFor] proven with that factor ([ErrStepUpRequired]), checked in the transaction
// that adds the pending factor. The held factor stays live until the replacement is confirmed (review
// sec2 I-1): a replacement abandoned leaves the person exactly as protected as before. A pending
// replacement of an earlier start is revoked.
type MeMfaEnrolmentHandler struct{ h LoginHandler }

// NewMeMfaEnrolment builds the self enrolment on the login's wiring.
func (h LoginHandler) NewMeMfaEnrolment() MeMfaEnrolmentHandler { return MeMfaEnrolmentHandler{h: h} }

// Handle starts a replacement. See [MeMfaEnrolmentHandler].
func (e MeMfaEnrolmentHandler) Handle(ctx context.Context, s SignedInSession) (MfaSecret, error) {
	if e.h.mfa.Factors == nil || !s.Platform {
		return MfaSecret{}, ErrMfaNotOffered
	}
	if err := e.h.spendMfaAttempt(ctx, s.PersonID.String()); err != nil {
		return MfaSecret{}, err
	}
	now := e.h.now()
	if _, err := e.h.replacing(ctx, s, now); err != nil {
		return MfaSecret{}, err
	}
	var f *mfa.Factor
	err := e.h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		opener := e.h.opener()
		opener.op = "mfa"
		if err := opener.lockPerson(ctx, s.PersonID, ErrSessionNotCurrent); err != nil {
			return err
		}
		if _, err := e.h.replacing(ctx, s, now); err != nil {
			return err
		}
		var err error
		f, err = e.h.addPending(ctx, s.PersonID, "", selfEnrolmentReason, now)
		return err
	})
	if err != nil {
		return MfaSecret{}, refusalItself(err)
	}
	return e.h.secretOf(ctx, s.PersonID, f)
}

// replacing is the live factor session s may replace at now: [ErrMfaNotOffered] when none is held,
// [ErrStepUpRequired] unless s stepped up in the last [mfa.StepUpFreshFor] with that factor.
func (h LoginHandler) replacing(ctx context.Context, s SignedInSession, now time.Time) (*mfa.Factor, error) {
	held, err := h.confirmedFactor(ctx, s.PersonID)
	if err != nil {
		return nil, err
	}
	if !s.stepUpProvenWith(held, now) {
		return nil, ErrStepUpRequired
	}
	return held, nil
}

// MeMfaEnrolmentConfirmHandler is POST /auth/me/mfa/enrolment/confirmation: the first code of the
// person's pending replacement confirms it and answers its ten recovery codes, shown once. Like the
// start it is staff only and needs a step-up in the last [mfa.StepUpFreshFor] proven with the held
// factor (spec API table). In ONE transaction, under the person lock and the held factor's row lock
// (rechecked there): the held factor is revoked, the replacement confirmed, the person told
// ([integrationevents.MfaEnrolledV1] naming the session's inbox) and every other session of theirs
// ended (review sec2 M-10); a wrong code rolls all of it back and counts toward the session login's
// lockout ([MfaCodeInvalidError]). No pending replacement is [ErrMfaNotOffered].
type MeMfaEnrolmentConfirmHandler struct{ h LoginHandler }

// NewMeMfaEnrolmentConfirm builds the self confirmation on the login's wiring.
func (h LoginHandler) NewMeMfaEnrolmentConfirm() MeMfaEnrolmentConfirmHandler {
	return MeMfaEnrolmentConfirmHandler{h: h}
}

// Handle confirms. See [MeMfaEnrolmentConfirmHandler].
func (e MeMfaEnrolmentConfirmHandler) Handle(ctx context.Context, cmd MeMfaEnrolmentConfirmCommand) (RecoveryCodes, error) {
	s, code := cmd.Session, cmd.Code
	if e.h.mfa.Factors == nil || !s.Platform {
		return nil, ErrMfaNotOffered
	}
	if _, err := e.h.replacing(ctx, s, e.h.now()); err != nil {
		return nil, err
	}
	pending, err := e.h.mfa.Factors.GetPending(ctx, s.PersonID.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return nil, ErrMfaNotOffered
	case err != nil:
		return nil, fmt.Errorf("mfa: read the pending factor: %w", err)
	case pending.EnrolmentChallengeID() != "":
		return nil, ErrMfaNotOffered // a sign-in's enrolment, not this session's
	}
	var codes []string
	prove := func(ctx context.Context, now time.Time) error {
		held, err := e.h.replacing(ctx, s, now)
		if err != nil {
			return err
		}
		// The code is checked on the replacement (under its row lock, nothing written) before the
		// held factor is touched: a wrong code leaves both as they were.
		err = e.h.mfa.Factors.UpdateByID(ctx, pending.ID(), func(f *mfa.Factor) (bool, error) {
			return false, f.Confirm(code, e.h.mfa.Box, now)
		})
		switch {
		case errors.Is(err, mfa.ErrCodeInvalid):
			return errMfaWrongCode
		case errors.Is(err, mfa.ErrAlreadyConfirmed), errors.Is(err, mfa.ErrRevoked), errors.Is(err, mfa.ErrFactorNotFound):
			return ErrMfaNotOffered
		case err != nil:
			return fmt.Errorf("mfa: check the replacement's code: %w", err)
		}
		if err := e.h.mfa.Factors.UpdateByID(ctx, held.ID(), func(f *mfa.Factor) (bool, error) {
			if !f.IsLive() || !s.stepUpProvenWith(f, now) {
				return false, ErrStepUpRequired
			}
			return true, f.Revoke(selfEnrolmentReason, s.PersonID.String(), now)
		}); err != nil {
			return err
		}
		codes, err = e.h.confirmFactor(ctx, pending.ID(), code, now, s.LoginID)
		if errors.Is(err, ErrMfaChallengeExpired) {
			return ErrMfaNotOffered
		}
		return err
	}
	endOthers := func(ctx context.Context, now time.Time) error {
		return revokeFamilies(ctx, e.h.families, s.PersonID, s.FamilyID, revokeReasonMfaReplaced, now)
	}
	if err := e.h.signedInCode(ctx, s, nil, prove, endOthers); err != nil {
		return nil, err
	}
	return codes, nil
}

// RecoveryCodes are the ten recovery codes of a factor, in plain: shown once, never stored plain.
type RecoveryCodes []string

// MeMfaEnrolmentConfirmCommand is the first code of the session's person's unconfirmed factor.
type MeMfaEnrolmentConfirmCommand struct {
	Session SignedInSession
	Code    string
}

// MfaRecoveryCodesHandler is POST /auth/me/mfa/recovery-codes: ten new recovery codes for the
// person's confirmed factor, every earlier one revoked, after a step-up in the last
// [mfa.StepUpFreshFor] proven with the factor held now, as a replacement asks ([ErrStepUpRequired]). No confirmed
// factor is [ErrMfaNotOffered].
type MfaRecoveryCodesHandler struct{ h LoginHandler }

// NewMfaRecoveryCodes builds the regeneration on the login's wiring.
func (h LoginHandler) NewMfaRecoveryCodes() MfaRecoveryCodesHandler {
	return MfaRecoveryCodesHandler{h: h}
}

// Handle regenerates. See [MfaRecoveryCodesHandler].
func (e MfaRecoveryCodesHandler) Handle(ctx context.Context, s SignedInSession) (RecoveryCodes, error) {
	if e.h.mfa.Factors == nil {
		return nil, ErrMfaNotOffered
	}
	f, err := e.h.confirmedFactor(ctx, s.PersonID)
	if err != nil {
		return nil, err
	}
	now := e.h.now()
	if !s.stepUpProvenWith(f, now) {
		return nil, ErrStepUpRequired
	}
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(e.h.mfa.Rand, e.h.mfa.Box)
	if err != nil {
		return nil, fmt.Errorf("mfa: recovery codes: %w", err)
	}
	pid, fid, err := mfaEventIDs(s.PersonID.String(), f.ID())
	if err != nil {
		return nil, err
	}
	err = e.h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := e.h.mfa.Factors.UpdateByID(ctx, f.ID(), func(cur *mfa.Factor) (bool, error) {
			if !cur.IsConfirmed() {
				return false, mfa.ErrRevoked
			}
			if !s.stepUpProvenWith(cur, now) { // rechecked on the locked row: a replacement may have landed since the read
				return false, ErrStepUpRequired
			}
			return true, cur.ReplaceRecoveryCodes(keyID, hashed, now)
		}); err != nil {
			return err
		}
		l, err := e.h.logins.GetByID(ctx, s.LoginID)
		if err != nil {
			return fmt.Errorf("mfa: read the login told: %w", err)
		}
		return e.h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaRecoveryCodesRegeneratedV1{
			PersonID: pid, FactorID: fid, OccurredAtUTC: now.UTC(),
			NotifyTenantID: l.Owner().TenantID.String(), NotifyMembershipID: s.LoginID.String(),
		})
	})
	switch {
	case errors.Is(err, ErrStepUpRequired):
		return nil, ErrStepUpRequired
	case errors.Is(err, mfa.ErrRevoked), errors.Is(err, mfa.ErrFactorNotFound):
		return nil, ErrMfaNotOffered
	case err != nil:
		return nil, fmt.Errorf("mfa: replace the recovery codes: %w", err)
	}
	return plain, nil
}
