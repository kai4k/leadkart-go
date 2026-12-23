package ports

import (
	"encoding/json"
	"errors"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// Signed-in second factor routes (production lane Task 15, ADR staff-two-step). Self-service: the
// token's own person and session are the only ones they reach. A wrong code is 403
// mfa_code_invalid {attempts_left} with no WWW-Authenticate (pre-flight F-S1): the BFF never
// refreshes and replays it. Their answers hold tokens, secrets or codes: outside the X-Command-Id
// replay capture (F-S5; every /api/v1/auth/ path is).

// signedInSession is the caller of a signed-in MFA route; ok=false wrote 401.
func signedInSession(w http.ResponseWriter, r *http.Request) (command.SignedInSession, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok || c.Subject == "" || c.FamilyID == "" || c.Act != nil {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
		return command.SignedInSession{}, false
	}
	return command.SignedInSession{
		PersonID: person.ID(c.Subject), LoginID: memberid.ID(c.MembershipID),
		FamilyID: refreshtoken.FamilyID(c.FamilyID), StepUpAt: c.StepUpTime(), Platform: c.IsPlatform,
		Device: deviceTokenOf(r),
	}, true
}

// writeSignedInMfaRefusal answers the refusals the signed-in MFA routes share.
func writeSignedInMfaRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case writePasswordWorkRefusal(w, err):
	case errors.Is(err, command.ErrAccountLocked):
		writeLockoutErrorAt(w, command.LockedUntilFromError(err), command.LockedAsOfFromError(err))
	case writeMfaCodeInvalid(w, err, http.StatusForbidden):
	case errors.Is(err, command.ErrMfaNotOffered):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeMfaNotOffered, "no second factor is set up for this")
	case errors.Is(err, command.ErrStepUpRequired):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeStepUpRequired, "enter a code from your authenticator app first")
	case errors.Is(err, command.ErrSessionNotCurrent):
		// authn's stale_token, challenge included: the session ended while the code was checked
		w.Header().Set("WWW-Authenticate", authn.BearerChallenge)
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeStaleToken, "session has been revoked")
	default:
		return false
	}
	return true
}

// decodeCode reads {code}; ok=false wrote 400.
func decodeCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	var req MfaCodeOnlyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
		return "", false
	}
	return req.Code, true
}

// answerSignedIn writes err as a signed-in MFA refusal or a 500 (logged as what); true when written.
func answerSignedIn(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) bool {
	switch {
	case err == nil:
		return false
	case writeSignedInMfaRefusal(w, err):
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
	return true
}

// handleStepUp — POST /api/v1/auth/step-up {code}: 200 {access_token, access_token_expires_at,
// token_type}, the token carrying step_up_at; 403 mfa_code_invalid {attempts_left}, 403
// mfa_not_offered, 423, 429.
func handleStepUp(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := signedInSession(w, r)
		if !ok {
			return
		}
		code, ok := decodeCode(w, r)
		if !ok {
			return
		}
		c, _ := authn.ClaimsFromContext(r.Context())
		out, err := a.Commands.StepUp.Handle(r.Context(), command.StepUpCommand{Session: s, Claims: *c, Code: code})
		if answerSignedIn(w, r, log, "step-up", err) {
			return
		}
		noStore(w)
		httpanswer.WriteJSON(w, http.StatusOK, StepUpResponse{
			AccessToken: out.AccessToken, AccessTokenExpiresAt: out.ExpiresAt.UTC(), TokenType: "Bearer",
		})
	})
}

// handleGetMeMfa — GET /api/v1/auth/me/mfa: {required, enrolled, confirmed_at, recovery_codes_left}.
func handleGetMeMfa(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := signedInSession(w, r)
		if !ok {
			return
		}
		c, _ := authn.ClaimsFromContext(r.Context())
		v, err := a.Queries.MfaStatus.Handle(r.Context(), query.MfaStatusQuery{PersonID: s.PersonID, Platform: c.IsPlatform})
		if err != nil {
			log.ErrorContext(r.Context(), "mfa status failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, MeMfaResponse{
			Required: v.Required, Enrolled: v.Enrolled, ConfirmedAt: timeOrNil(v.ConfirmedAt), RecoveryCodesLeft: v.RecoveryCodesLeft,
		})
	})
}

// handleMeMfaEnrolment — POST /api/v1/auth/me/mfa/enrolment: 200 {secret, otpauth_uri}; 403
// step_up_required when it replaces a factor held and the last step-up is over 5 minutes old.
func handleMeMfaEnrolment(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := signedInSession(w, r)
		if !ok {
			return
		}
		out, err := a.Commands.MeMfaEnrolment.Handle(r.Context(), s)
		if answerSignedIn(w, r, log, "mfa self enrolment", err) {
			return
		}
		noStore(w)
		httpanswer.WriteJSON(w, http.StatusOK, MfaSecretResponse{Secret: out.Secret, OTPAuthURI: out.OTPAuthURI})
	})
}

// handleMeMfaEnrolmentConfirmation — POST /api/v1/auth/me/mfa/enrolment/confirmation {code}: 200
// {recovery_codes} and no token (the session is unchanged, pre-flight F-B4); 403 mfa_code_invalid
// {attempts_left}, 403 mfa_not_offered, 423, 429.
func handleMeMfaEnrolmentConfirmation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := signedInSession(w, r)
		if !ok {
			return
		}
		code, ok := decodeCode(w, r)
		if !ok {
			return
		}
		codes, err := a.Commands.MeMfaEnrolmentConfirm.Handle(r.Context(), command.MeMfaEnrolmentConfirmCommand{Session: s, Code: code})
		if answerSignedIn(w, r, log, "mfa self confirmation", err) {
			return
		}
		writeRecoveryCodes(w, codes)
	})
}

// handleMfaRecoveryCodes — POST /api/v1/auth/me/mfa/recovery-codes: 200 {recovery_codes}, every
// earlier code revoked; 403 step_up_required (over 5 minutes since the last step-up), 403
// mfa_not_offered.
func handleMfaRecoveryCodes(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := signedInSession(w, r)
		if !ok {
			return
		}
		codes, err := a.Commands.MfaRecoveryCodes.Handle(r.Context(), s)
		if answerSignedIn(w, r, log, "mfa recovery codes", err) {
			return
		}
		writeRecoveryCodes(w, codes)
	})
}

// writeRecoveryCodes answers codes shown once: never stored by a cache on the way.
func writeRecoveryCodes(w http.ResponseWriter, codes command.RecoveryCodes) {
	noStore(w)
	httpanswer.WriteJSON(w, http.StatusOK, RecoveryCodesResponse{RecoveryCodes: codes})
}

// handlePlatformMfaReset — POST /api/v1/platform/persons/{personId}/mfa-resets {reason}: 200 the
// person as GET /platform/persons/{personId} (mfa_enrolled false); 409 mfa_not_enrolled; 422 on
// reason (10 to 500 characters). Replays through X-Command-Id like every platform write.
func handlePlatformMfaReset(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pid, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		var req MfaResetRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.MfaReset.Handle(r.Context(), command.MfaResetCommand{
			PersonID: pid, Reason: req.Reason, Actor: identityquery.AuthorityFrom(r.Context()), StepUpAt: stepUpAtOf(r),
		})
		switch {
		case errors.Is(err, command.ErrMfaResetReason):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
				map[string][]string{"reason": {FieldCodeLength}})
			return
		case errors.Is(err, command.ErrStepUpRequired):
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeStepUpRequired, "enter a code from your authenticator app first")
			return
		case errors.Is(err, command.ErrMfaNotEnrolled):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeMfaNotEnrolled, "this person has no second factor to reset")
			return
		case err != nil:
			writeCredentialError(w, log, r, err)
			return
		}
		writePersonResult(w, log, r, a, pid, nil)
	})
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// stepUpAtOf is the caller's last step-up from its token (zero when none): an operator's reset of
// someone's factor needs one in the last five minutes (review sec2 minor).
func stepUpAtOf(r *http.Request) time.Time {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		return time.Time{}
	}
	return c.StepUpTime()
}
