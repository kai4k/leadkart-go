package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// Staff two-step sign-in routes (production lane Tasks 14 and 15, ADR staff-two-step). The
// /auth/login/mfa* routes are credential routes like the login: the challenge token in the body is
// the credential (no bearer), and their answers hold tokens or secrets, so they are outside the
// X-Command-Id replay capture (pre-flight F-S5; every /api/v1/auth/ path is).

// writeMfaRequired is the login's 403 mfa_required / mfa_enrolment_required with its challenge.
func writeMfaRequired(w http.ResponseWriter, err error) bool {
	var required *command.MfaRequiredError
	if !errors.As(err, &required) {
		return false
	}
	code, msg := ErrCodeMfaRequired, "enter the code from your authenticator app"
	if required.Enrol {
		code, msg = ErrCodeMfaEnrolmentRequired, "set up an authenticator app to continue"
	}
	noStore(w)
	httpanswer.WriteJSON(w, http.StatusForbidden, MfaChallengeProblem{
		Problem:   httpanswer.NewProblem(http.StatusForbidden, code, msg),
		MfaToken:  required.Challenge.Token,
		ExpiresAt: required.Challenge.ExpiresAt.UTC(),
	})
	return true
}

// writeMfaCodeInvalid is a wrong code with its countdown, at status (401 at sign-in, 403 signed in:
// never with WWW-Authenticate, so the BFF does not refresh and replay it).
func writeMfaCodeInvalid(w http.ResponseWriter, err error, status int) bool {
	var invalid *command.MfaCodeInvalidError
	if !errors.As(err, &invalid) {
		return false
	}
	httpanswer.WriteJSON(w, status, MfaCodeInvalidProblem{
		Problem:      httpanswer.NewProblem(status, ErrCodeMfaCodeInvalid, "that code is not right"),
		AttemptsLeft: invalid.AttemptsLeft,
	})
	return true
}

// writeMfaStepRefusal answers the refusals the factor step shares with the login: a spent budget,
// the lock, a wrong code, an expired challenge, and the session step's own refusals.
func writeMfaStepRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case writePasswordWorkRefusal(w, err):
	case errors.Is(err, command.ErrAccountLocked):
		writeLockoutErrorAt(w, command.LockedUntilFromError(err), command.LockedAsOfFromError(err))
	case writeMfaCodeInvalid(w, err, http.StatusUnauthorized):
	case errors.Is(err, command.ErrMfaChallengeExpired):
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMfaChallengeExpired, "the sign-in expired; sign in again")
	case errors.Is(err, command.ErrAccountSuspended):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeAccountSuspended, "")
	case errors.Is(err, command.ErrTemporaryPasswordExpired):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeTemporaryPasswordExpired,
			"this temporary password has expired; ask your administrator to reset it again")
	case errors.Is(err, command.ErrTenantSuspended):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeTenantSuspended, "")
	case errors.Is(err, command.ErrTenantNotActive):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeTenantNotActive, "")
	default:
		return false
	}
	return true
}

// mfaLoginCommandOf and mfaEnrolmentConfirmCommandOf are the commands the second step asks for: the body and
// the browser's device token (the header), which the session they open answers renewed and which says
// where the password step's count was.
func mfaLoginCommandOf(r *http.Request, req MfaCodeRequest) command.MfaLoginCommand {
	return command.MfaLoginCommand{Token: req.MfaToken, Code: req.Code, DeviceToken: deviceTokenOf(r)}
}

func mfaEnrolmentConfirmCommandOf(r *http.Request, req MfaCodeRequest) command.MfaEnrolmentConfirmCommand {
	return command.MfaEnrolmentConfirmCommand{Token: req.MfaToken, Code: req.Code, DeviceToken: deviceTokenOf(r)}
}

// handleLoginMfa — POST /api/v1/auth/login/mfa {mfa_token, code}: 200 the session, or 403
// company_choice_required; 401 mfa_code_invalid {attempts_left}, 401 mfa_challenge_expired, 423, 429.
func handleLoginMfa(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req MfaCodeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		out, err := a.Commands.MfaLogin.Handle(r.Context(), mfaLoginCommandOf(r, req))
		switch {
		case writeMfaStepRefusal(w, err), writeCompanyChoiceRequired(w, err):
			return
		case err != nil:
			log.ErrorContext(r.Context(), "login mfa failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writeSession(w, out)
	})
}

// handleLoginMfaEnrolment — POST /api/v1/auth/login/mfa/enrolment {mfa_token}: 200 {secret,
// otpauth_uri}, the same factor for the same challenge; 401 mfa_challenge_expired; 429.
func handleLoginMfaEnrolment(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req MfaTokenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		out, err := a.Commands.MfaEnrolment.Handle(r.Context(), req.MfaToken)
		switch {
		case writeMfaStepRefusal(w, err):
			return
		case err != nil:
			log.ErrorContext(r.Context(), "login mfa enrolment failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		noStore(w)
		httpanswer.WriteJSON(w, http.StatusOK, MfaSecretResponse{Secret: out.Secret, OTPAuthURI: out.OTPAuthURI})
	})
}

// handleLoginMfaEnrolmentConfirmation — POST /api/v1/auth/login/mfa/enrolment/confirmation
// {mfa_token, code}: 200 {recovery_codes[10], session | company_choice}; 401 mfa_code_invalid
// {attempts_left}, 401 mfa_challenge_expired, 423, 429.
func handleLoginMfaEnrolmentConfirmation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req MfaCodeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		out, err := a.Commands.MfaEnrolmentConfirm.Handle(r.Context(), mfaEnrolmentConfirmCommandOf(r, req))
		switch {
		case writeMfaStepRefusal(w, err):
			return
		case err != nil:
			log.ErrorContext(r.Context(), "login mfa enrolment confirmation failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		resp := MfaEnrolmentConfirmationResponse{RecoveryCodes: out.RecoveryCodes}
		if out.Session != nil {
			session := loginResponseOf(*out.Session)
			resp.Session = &session
		}
		if out.Choice != nil {
			companies := make([]CompanyOptionDto, len(out.Choice.Companies))
			for i, c := range out.Choice.Companies {
				companies[i] = companyOption(c.MembershipID, c.TenantID, c.DisplayName)
			}
			resp.CompanyChoice = &CompanyChoiceDto{
				CompanyChoiceToken: out.Choice.Token, ExpiresAt: out.Choice.ExpiresAt.UTC(), Companies: companies,
			}
		}
		noStore(w)
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}

// noStore marks an answer that carries a secret, an otpauth URI, recovery codes, a challenge or a
// session token as never cached (RFC 9111 no-store; RFC 6749 §5.1 for tokens).
func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}
