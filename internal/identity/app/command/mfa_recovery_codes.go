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
// A signed-in person enrols a factor (or a new one in place of the one held, after a step-up),
// confirms it with its first code, and replaces their recovery codes (after a step-up). None of
// these answers a token: the session is unchanged (pre-flight F-B4), and none is captured for
// replay (their answers hold a secret, F-S5).

// selfEnrolmentReason is the revoke reason of a factor a self enrolment replaces.
const selfEnrolmentReason = "replaced by a new enrolment"

// MeMfaEnrolmentHandler is POST /auth/me/mfa/enrolment: a new unconfirmed factor for the person
// (its secret and otpauth URI). A person who holds a confirmed factor replaces it, which needs a
// step-up in the last [mfa.StepUpFreshFor] ([ErrStepUpRequired]); the held factor is revoked when
// the new one is created (one live factor per person).
type MeMfaEnrolmentHandler struct{ h LoginHandler }

// NewMeMfaEnrolment builds the self enrolment on the login's wiring.
func (h LoginHandler) NewMeMfaEnrolment() MeMfaEnrolmentHandler { return MeMfaEnrolmentHandler{h: h} }

// Handle enrols. See [MeMfaEnrolmentHandler].
func (e MeMfaEnrolmentHandler) Handle(ctx context.Context, s SignedInSession) (MfaSecret, error) {
	if e.h.mfa.Factors == nil {
		return MfaSecret{}, ErrMfaNotOffered
	}
	if err := spendAttempt(e.h.mfa.Attempts, s.PersonID.String()); err != nil {
		return MfaSecret{}, err
	}
	_, err := e.h.confirmedFactor(ctx, s.PersonID)
	switch {
	case errors.Is(err, ErrMfaNotOffered):
	case err != nil:
		return MfaSecret{}, err
	case !s.stepUpFresh(e.h.now()):
		return MfaSecret{}, ErrStepUpRequired
	}
	f, err := e.h.enrolFactor(ctx, s.PersonID, "", selfEnrolmentReason)
	if err != nil {
		return MfaSecret{}, err
	}
	return e.h.secretOf(ctx, s.PersonID, f)
}

// MeMfaEnrolmentConfirmHandler is POST /auth/me/mfa/enrolment/confirmation: the first code of the
// person's unconfirmed factor confirms it and answers its ten recovery codes, shown once. A wrong
// code counts toward the session login's lockout ([MfaCodeInvalidError]); no factor waiting for
// confirmation is [ErrMfaNotOffered].
type MeMfaEnrolmentConfirmHandler struct{ h LoginHandler }

// NewMeMfaEnrolmentConfirm builds the self confirmation on the login's wiring.
func (h LoginHandler) NewMeMfaEnrolmentConfirm() MeMfaEnrolmentConfirmHandler {
	return MeMfaEnrolmentConfirmHandler{h: h}
}

// Handle confirms. See [MeMfaEnrolmentConfirmHandler].
func (e MeMfaEnrolmentConfirmHandler) Handle(ctx context.Context, cmd MeMfaEnrolmentConfirmCommand) (RecoveryCodes, error) {
	s, code := cmd.Session, cmd.Code
	if e.h.mfa.Factors == nil {
		return nil, ErrMfaNotOffered
	}
	f, err := e.h.mfa.Factors.GetLive(ctx, s.PersonID.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return nil, ErrMfaNotOffered
	case err != nil:
		return nil, fmt.Errorf("mfa: read the factor: %w", err)
	case f.IsConfirmed():
		return nil, ErrMfaNotOffered
	}
	var codes []string
	prove := func(ctx context.Context, now time.Time) error {
		var err error
		codes, err = e.h.confirmFactor(ctx, f.ID(), code, now, false)
		if errors.Is(err, ErrMfaChallengeExpired) {
			return ErrMfaNotOffered
		}
		return err
	}
	if err := e.h.signedInCode(ctx, s, prove, func(context.Context, time.Time) error { return nil }); err != nil {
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
// [mfa.StepUpFreshFor] ([ErrStepUpRequired]). No confirmed factor is [ErrMfaNotOffered].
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
	if !s.stepUpFresh(now) {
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
			return true, cur.ReplaceRecoveryCodes(keyID, hashed, now)
		}); err != nil {
			return err
		}
		return e.h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaRecoveryCodesRegeneratedV1{
			PersonID: pid, FactorID: fid, OccurredAtUTC: now.UTC(),
		})
	})
	switch {
	case errors.Is(err, mfa.ErrRevoked), errors.Is(err, mfa.ErrFactorNotFound):
		return nil, ErrMfaNotOffered
	case err != nil:
		return nil, fmt.Errorf("mfa: replace the recovery codes: %w", err)
	}
	return plain, nil
}
