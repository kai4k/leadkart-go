package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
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

// MfaEnrolmentHandler is POST /auth/login/mfa/enrolment: the pending factor of the challenge
// (created on the first call, the SAME one on every later call with that challenge, so a reload of
// the setup screen shows the same QR; pre-flight F-S3). The challenge is rechecked first (its logins'
// stamps and the sessions opened, review sec2 M-7). A pending factor of an earlier challenge is
// revoked; a live factor means the person enrolled meanwhile, and the challenge is spent
// ([ErrMfaChallengeExpired]).
type MfaEnrolmentHandler struct{ h LoginHandler }

// NewMfaEnrolment builds the enrolment step on the login's wiring.
func (h LoginHandler) NewMfaEnrolment() MfaEnrolmentHandler { return MfaEnrolmentHandler{h: h} }

// Handle answers the challenge's factor. See [MfaEnrolmentHandler].
func (e MfaEnrolmentHandler) Handle(ctx context.Context, token string) (MfaSecret, error) {
	c, err := e.h.challengeClaims(ctx, token, true)
	if err != nil {
		return MfaSecret{}, err
	}
	f, err := e.h.enrolAtSignIn(ctx, c)
	if err != nil {
		return MfaSecret{}, err
	}
	return e.h.secretOf(ctx, person.ID(c.Subject), f)
}

// enrolAtSignIn answers the pending factor challenge c enrolled, creating it when there is none, in
// one transaction that takes the person row (before any factor or sign-in row, as a guarded change
// does; the new factor references the person) and rechecks c is current: a pending factor of an earlier challenge is
// revoked and the new one added. A live factor is [ErrMfaChallengeExpired] (the sign-in asked for an
// enrolment the person no longer needs); a sign-in enrolment never touches a live factor.
func (h LoginHandler) enrolAtSignIn(ctx context.Context, c jwt.MfaChallengeClaims) (*mfa.Factor, error) {
	who := person.ID(c.Subject)
	now := h.now()
	var out *mfa.Factor
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := h.opener().lockPerson(ctx, who, ErrMfaChallengeExpired); err != nil {
			return err
		}
		if err := h.challengeCurrent(ctx, c, h.logins.GetByIDForShare); err != nil {
			return err
		}
		f, err := h.mfa.Factors.GetForChallenge(ctx, who.String(), c.ID)
		switch {
		case err == nil:
			out = f
			return nil
		case !errors.Is(err, mfa.ErrFactorNotFound):
			return fmt.Errorf("mfa: read the challenge's factor: %w", err)
		}
		if err := h.refuseHeld(ctx, who); err != nil {
			return err
		}
		out, err = h.addPending(ctx, who, c.ID, "replaced by a new sign-in enrolment", now)
		return err
	})
	if errors.Is(err, mfa.ErrPendingFactorExists) {
		// A concurrent call of the same challenge added it first: answer that one.
		return h.mfa.Factors.GetForChallenge(ctx, who.String(), c.ID)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// refuseHeld refuses a sign-in enrolment of a person who holds a live factor.
func (h LoginHandler) refuseHeld(ctx context.Context, who person.ID) error {
	held, err := h.heldFactor(ctx, who)
	if err != nil {
		return err
	}
	if held != nil {
		return ErrMfaChallengeExpired
	}
	return nil
}

// challengeCurrent rechecks challenge c in the ambient transaction: its logins' stamps (read as read
// does) and the sessions the person opened are still what it was issued against.
func (h LoginHandler) challengeCurrent(ctx context.Context, c jwt.MfaChallengeClaims, read loginRead) error {
	s := &factorStep{h: h, o: h.opener(), c: c, who: person.ID(c.Subject)}
	var err error
	if s.opened, err = h.families.CountForPerson(ctx, s.who); err != nil {
		return fmt.Errorf("mfa: count sessions: %w", err)
	}
	_, err = s.reproofBy(ctx, read)
	return err
}

// addPending revokes the person's pending factor, if any, with reason and adds a new pending factor
// (challenge "": from Security), in the ambient transaction. The live factor is never touched: it
// stays until the new one is confirmed (review sec2 I-1).
func (h LoginHandler) addPending(ctx context.Context, who person.ID, challenge, reason string, now time.Time) (*mfa.Factor, error) {
	pending, err := h.mfa.Factors.GetPending(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
	case err != nil:
		return nil, fmt.Errorf("mfa: read the pending factor: %w", err)
	default:
		if err := h.mfa.Factors.UpdateByID(ctx, pending.ID(), func(old *mfa.Factor) (bool, error) {
			if !old.IsPending() {
				return false, nil
			}
			return true, old.Revoke(reason, who.String(), now)
		}); err != nil {
			return nil, fmt.Errorf("mfa: revoke the earlier pending factor: %w", err)
		}
	}
	secret := make([]byte, totpSecretBytes)
	if _, err := io.ReadFull(h.mfa.Rand, secret); err != nil {
		return nil, fmt.Errorf("mfa: secret randomness: %w", err)
	}
	f, err := mfa.NewFactor(h.mfa.NewFactorID(), who.String(), challenge, secret, h.mfa.Box, now)
	if err != nil {
		return nil, fmt.Errorf("mfa: new factor: %w", err)
	}
	if err := h.mfa.Factors.Add(ctx, f); err != nil {
		return nil, err
	}
	return f, nil
}

// secretOf is pending factor f's secret and otpauth URI, the account label the person's sign-in email.
func (h LoginHandler) secretOf(ctx context.Context, who person.ID, f *mfa.Factor) (MfaSecret, error) {
	p, err := h.persons.GetByID(ctx, who)
	if err != nil {
		return MfaSecret{}, fmt.Errorf("mfa: read the person: %w", err)
	}
	secret, err := f.OpenSecret(h.mfa.Box)
	if err != nil {
		return MfaSecret{}, fmt.Errorf("mfa: open the new factor: %w", err)
	}
	return MfaSecret{Secret: mfa.EncodeSecret(secret), OTPAuthURI: mfa.OTPAuthURI(p.Email().String(), secret)}, nil
}

// MfaEnrolmentConfirmCommand confirms the challenge's factor with its first code.
type MfaEnrolmentConfirmCommand struct {
	Token string
	Code  string
	// DeviceToken is the one the browser holds (empty: none); the session this opens answers it renewed.
	DeviceToken DeviceToken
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
	c, counter, err := e.h.secondStep(ctx, cmd.Token, true, cmd.DeviceToken)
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
		codes, err = e.h.confirmFactor(ctx, f.ID(), cmd.Code, now, "")
		return err
	}
	res, choice, err := e.h.afterFactor(ctx, c, counter, nil, cmd.DeviceToken, prove)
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
// revoked meanwhile is [ErrMfaChallengeExpired], and a live factor still held (the slot taken) is
// [mfa.ErrLiveFactorExists]. notify is the login whose inbox is told of an enrolment from Security
// (empty at sign-in: the person is there and nobody is told).
func (h LoginHandler) confirmFactor(ctx context.Context, id mfa.ID, code string, now time.Time, notify memberid.ID) ([]string, error) {
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(h.mfa.Rand, h.mfa.Box)
	if err != nil {
		return nil, fmt.Errorf("mfa: recovery codes: %w", err)
	}
	var owner string
	err = h.mfa.Factors.UpdateByID(ctx, id, func(f *mfa.Factor) (bool, error) {
		if err := f.Confirm(code, h.mfa.Box, now); err != nil {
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
	evt := integrationevents.MfaEnrolledV1{PersonID: pid, FactorID: fid, AtSignIn: notify == "", OccurredAtUTC: now.UTC()}
	if notify != "" {
		l, err := h.logins.GetByID(ctx, notify)
		if err != nil {
			return nil, fmt.Errorf("mfa: read the login told: %w", err)
		}
		evt.NotifyTenantID, evt.NotifyMembershipID = l.Owner().TenantID.String(), notify.String()
	}
	if err := h.mfa.Events.EnqueueInTx(ctx, evt); err != nil {
		return nil, fmt.Errorf("mfa: enrolled event: %w", err)
	}
	return plain, nil
}
