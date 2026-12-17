package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ----- Enrolment at sign-in (production lane Task 14) -----------------------------------------

// MfaSecret is a new, unconfirmed factor's secret as the authenticator app takes it: the base32
// secret and the otpauth URI its QR code shows. Answered only to its owner, never stored plain.
type MfaSecret struct {
	Secret     string
	OTPAuthURI string
}

// MfaEnrolmentResult is the answer to a confirmed enrolment at sign-in: always the ten recovery
// codes, plus exactly one continuation: the session, or a company choice (spec "Two-step sign-in",
// pre-flight F-B5).
type MfaEnrolmentResult struct {
	RecoveryCodes []string
	Session       *LoginResult
	Choice        *CompanyChoice
}

// MfaEnrolmentHandler is POST /auth/login/mfa/enrolment: the unconfirmed factor of the challenge
// (created on the first call, the SAME one on every later call with that challenge, so a reload of
// the setup screen shows the same QR; pre-flight F-S3). An unconfirmed factor of an earlier
// challenge (or an abandoned self enrolment) is revoked; a confirmed one means the person enrolled
// meanwhile, and the challenge is spent ([ErrMfaChallengeExpired]).
type MfaEnrolmentHandler struct{ h LoginHandler }

// NewMfaEnrolment builds the enrolment step on the login's wiring.
func (h LoginHandler) NewMfaEnrolment() MfaEnrolmentHandler { return MfaEnrolmentHandler{h: h} }

// Handle answers the challenge's factor. See [MfaEnrolmentHandler].
func (e MfaEnrolmentHandler) Handle(ctx context.Context, token string) (MfaSecret, error) {
	c, err := e.h.challengeClaims(token, true)
	if err != nil {
		return MfaSecret{}, err
	}
	who := person.ID(c.Subject)
	f, err := e.h.enrolFactor(ctx, who, c.ID, "replaced by a new sign-in enrolment")
	if err != nil {
		return MfaSecret{}, err
	}
	return e.h.secretOf(ctx, who, f)
}

// enrolFactor answers the unconfirmed factor enrolled for challenge (empty: a self enrolment, never
// reused), creating it when there is none: in one transaction the person's other live factor is
// revoked with reason (an unconfirmed one of an earlier challenge; for a self enrolment, the
// factor being replaced) and the new one added. A sign-in enrolment that meets a confirmed factor
// is [ErrMfaChallengeExpired].
func (h LoginHandler) enrolFactor(ctx context.Context, who person.ID, challenge, reason string) (*mfa.Factor, error) {
	if challenge != "" {
		f, err := h.mfa.Factors.GetForChallenge(ctx, who.String(), challenge)
		switch {
		case err == nil && f.IsConfirmed():
			return nil, ErrMfaChallengeExpired
		case err == nil:
			return f, nil
		case !errors.Is(err, mfa.ErrFactorNotFound):
			return nil, fmt.Errorf("mfa: read the challenge's factor: %w", err)
		}
	}
	secret := make([]byte, totpSecretBytes)
	if _, err := io.ReadFull(h.mfa.Rand, secret); err != nil {
		return nil, fmt.Errorf("mfa: secret randomness: %w", err)
	}
	now := h.now()
	f, err := mfa.NewFactor(h.mfa.NewFactorID(), who.String(), challenge, secret, now)
	if err != nil {
		return nil, fmt.Errorf("mfa: new factor: %w", err)
	}
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		live, err := h.mfa.Factors.GetLive(ctx, who.String())
		switch {
		case errors.Is(err, mfa.ErrFactorNotFound):
		case err != nil:
			return fmt.Errorf("mfa: read the live factor: %w", err)
		case challenge != "" && live.IsConfirmed():
			return ErrMfaChallengeExpired
		default:
			if err := h.mfa.Factors.UpdateByID(ctx, live.ID(), func(old *mfa.Factor) (bool, error) {
				return true, old.Revoke(reason, who.String(), now)
			}); err != nil {
				return fmt.Errorf("mfa: revoke the earlier factor: %w", err)
			}
		}
		return h.mfa.Factors.Add(ctx, f)
	})
	if errors.Is(err, mfa.ErrLiveFactorExists) && challenge != "" {
		// A concurrent call of the same challenge added it first: answer that one.
		return h.enrolFactor(ctx, who, challenge, reason)
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// secretOf is f's secret and otpauth URI, the account label the person's sign-in email.
func (h LoginHandler) secretOf(ctx context.Context, who person.ID, f *mfa.Factor) (MfaSecret, error) {
	p, err := h.persons.GetByID(ctx, who)
	if err != nil {
		return MfaSecret{}, fmt.Errorf("mfa: read the person: %w", err)
	}
	uri := f.OTPAuthURI(p.Email().String())
	return MfaSecret{Secret: mfa.EncodeSecret(f.Secret()), OTPAuthURI: uri}, nil
}

// MfaEnrolmentConfirmCommand confirms the challenge's factor with its first code.
type MfaEnrolmentConfirmCommand struct {
	Token string
	Code  string
}

// MfaEnrolmentConfirmHandler is POST /auth/login/mfa/enrolment/confirmation: the first code of the
// challenge's factor confirms it, ten recovery codes are issued in the same transaction
// ([integrationevents.MfaEnrolledV1]) and the sign-in goes on (session or company choice). A wrong
// code is counted like a wrong password ([MfaCodeInvalidError]).
type MfaEnrolmentConfirmHandler struct{ h LoginHandler }

// NewMfaEnrolmentConfirm builds the confirmation step on the login's wiring.
func (h LoginHandler) NewMfaEnrolmentConfirm() MfaEnrolmentConfirmHandler {
	return MfaEnrolmentConfirmHandler{h: h}
}

// Handle confirms and goes on. See [MfaEnrolmentConfirmHandler].
func (e MfaEnrolmentConfirmHandler) Handle(ctx context.Context, cmd MfaEnrolmentConfirmCommand) (MfaEnrolmentResult, error) {
	c, err := e.h.challengeClaims(cmd.Token, true)
	if err != nil {
		return MfaEnrolmentResult{}, err
	}
	who := person.ID(c.Subject)
	var codes []string
	prove := func(ctx context.Context, now time.Time) error {
		f, err := e.h.mfa.Factors.GetForChallenge(ctx, who.String(), c.ID)
		switch {
		case errors.Is(err, mfa.ErrFactorNotFound):
			return ErrMfaChallengeExpired
		case err != nil:
			return fmt.Errorf("mfa: read the challenge's factor: %w", err)
		}
		codes, err = e.h.confirmFactor(ctx, f.ID(), cmd.Code, now, true)
		return err
	}
	res, choice, err := e.h.afterFactor(ctx, c, prove)
	if err != nil {
		return MfaEnrolmentResult{}, err
	}
	out := MfaEnrolmentResult{RecoveryCodes: codes, Choice: choice}
	if choice == nil {
		out.Session = &res
	}
	return out, nil
}

// confirmFactor confirms factor id with its first code under its row lock, in the ambient
// transaction, issues its ten recovery codes and announces the enrolment; it answers the codes in
// plain (shown once, never stored plain). A wrong code is [errMfaWrongCode]; a factor confirmed or
// revoked meanwhile is [ErrMfaChallengeExpired].
func (h LoginHandler) confirmFactor(ctx context.Context, id, code string, now time.Time, atSignIn bool) ([]string, error) {
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(h.mfa.Rand, h.mfa.Box)
	if err != nil {
		return nil, fmt.Errorf("mfa: recovery codes: %w", err)
	}
	var owner string
	err = h.mfa.Factors.UpdateByID(ctx, id, func(f *mfa.Factor) (bool, error) {
		if err := f.Confirm(code, now); err != nil {
			return false, err
		}
		owner = f.PersonID()
		return true, f.ReplaceRecoveryCodes(keyID, hashed, now)
	})
	switch {
	case errors.Is(err, mfa.ErrCodeInvalid):
		return nil, errMfaWrongCode
	case errors.Is(err, mfa.ErrAlreadyConfirmed), errors.Is(err, mfa.ErrRevoked), errors.Is(err, mfa.ErrFactorNotFound):
		return nil, ErrMfaChallengeExpired
	case err != nil:
		return nil, fmt.Errorf("mfa: confirm the factor: %w", err)
	}
	pid, fid, err := mfaEventIDs(owner, id)
	if err != nil {
		return nil, err
	}
	if err := h.mfa.Events.EnqueueInTx(ctx, integrationevents.MfaEnrolledV1{
		PersonID: pid, FactorID: fid, AtSignIn: atSignIn, OccurredAtUTC: now.UTC(),
	}); err != nil {
		return nil, fmt.Errorf("mfa: enrolled event: %w", err)
	}
	return plain, nil
}
