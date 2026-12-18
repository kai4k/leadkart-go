package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// ADR 0079: one person, one login, Active in several companies. A right password of a person who
// may sign in to more than one company answers 403 company_choice_required with a short-lived
// token; these two credential routes list what it offers and exchange it for a session. Signed
// in, the person switches company (POST /auth/company-switches).

// writeCompanyChoiceRequired answers the login's company choice (403 company_choice_required with
// the token, its expiry and the companies) and reports whether err was one.
func writeCompanyChoiceRequired(w http.ResponseWriter, err error) bool {
	var required *command.CompanyChoiceRequiredError
	if !errors.As(err, &required) {
		return false
	}
	companies := make([]CompanyOptionDto, len(required.Choice.Companies))
	for i, c := range required.Choice.Companies {
		companies[i] = companyOption(c.MembershipID, c.TenantID, c.DisplayName)
	}
	noStore(w) // the token is a credential (round 3, M-C)
	httpanswer.WriteJSON(w, http.StatusForbidden, CompanyChoiceRequiredProblem{
		Problem:            httpanswer.NewProblem(http.StatusForbidden, ErrCodeCompanyChoiceRequired, "choose the company to sign in to"),
		CompanyChoiceToken: required.Choice.Token,
		ExpiresAt:          required.Choice.ExpiresAt.UTC(),
		Companies:          companies,
	})
	return true
}

func companyOption(membershipID membership.ID, tenantID tenant.ID, name string) CompanyOptionDto {
	return CompanyOptionDto{MembershipID: membershipID.String(), TenantID: tenantID.String(), CompanyName: name}
}

// handleLoginCompanies — POST /api/v1/auth/login/companies: the companies a company-choice token
// still offers (offered, still Active, and their company's members may sign in), by name. 401
// company_choice_expired for a token that does not verify; 429 once the person's company_choice
// budget is spent.
func handleLoginCompanies(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req CompanyChoiceListRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		view, err := a.Queries.CompanyChoices.Handle(r.Context(), req.CompanyChoiceToken)
		var tooMany *signin.TooManyAttemptsError
		switch {
		case errors.Is(err, signin.ErrCompanyChoiceExpired):
			writeCompanyChoiceExpired(w)
			return
		case errors.As(err, &tooMany):
			writeRateLimited(w, tooMany.RetryAfter)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "company choices failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		companies := make([]CompanyOptionDto, len(view.Companies))
		for i, c := range view.Companies {
			companies[i] = companyOption(c.MembershipID, c.TenantID, c.DisplayName)
		}
		httpanswer.WriteJSON(w, http.StatusOK, CompanyChoiceListResponse{Companies: companies, ExpiresAt: view.ExpiresAt.UTC()})
	})
}

// handleLoginCompany — POST /api/v1/auth/login/company: exchanges a company-choice token for a
// session in the membership chosen. 200 LoginResponse; 401 company_choice_expired (bad, expired
// or stale token, or the membership is no longer Active); 422 validation_failed with
// errors.membership_id ["not_offered"]; the login's 403s after the credential re-check (account
// suspended, temporary password expired, company suspended or not active); 429 once the person's
// company_choice budget is spent.
func handleLoginCompany(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req CompanyChoiceRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		out, err := a.Commands.ChooseCompany.Handle(r.Context(), chooseCompanyCommandOf(r, req))
		switch {
		case errors.Is(err, signin.ErrCompanyChoiceExpired):
			writeCompanyChoiceExpired(w)
			return
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, command.ErrCompanyNotOffered):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
				map[string][]string{"membership_id": {FieldCodeNotOffered}})
			return
		case errors.Is(err, command.ErrAccountSuspended):
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeAccountSuspended, "")
			return
		case errors.Is(err, command.ErrTemporaryPasswordExpired):
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeTemporaryPasswordExpired,
				"this temporary password has expired; ask your administrator to reset it again")
			return
		case errors.Is(err, command.ErrTenantSuspended):
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeTenantSuspended, "")
			return
		case errors.Is(err, command.ErrTenantNotActive):
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeTenantNotActive, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "company choice failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writeSession(w, out)
	})
}

// chooseCompanyCommandOf is the command a company-choice request asks for: its body, the device label and
// the browser's device token (the header), which a full sign-in answers renewed.
func chooseCompanyCommandOf(r *http.Request, req CompanyChoiceRequest) command.ChooseCompanyCommand {
	return command.ChooseCompanyCommand{
		Token:        req.CompanyChoiceToken,
		MembershipID: membership.ID(req.MembershipID),
		DeviceLabel:  resolveDeviceLabel(req.DeviceLabel, r),
		DeviceToken:  deviceTokenOf(r),
	}
}

// writeCompanyChoiceExpired is the 401 of a company-choice token that is malformed, expired or
// stale: sign in again.
func writeCompanyChoiceExpired(w http.ResponseWriter) {
	httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeCompanyChoiceExpired, "the company choice expired; sign in again")
}

// handleSwitchCompany — POST /api/v1/auth/company-switches (ADR 0079): moves the signed-in
// caller's one session to another company they are Active in. 200 LoginResponse (the new
// session, on the device label of the one switched from; every other one, the caller's own
// included, ends with reason company_switched); 422 validation_failed with errors.membership_id
// ["not_yours"] or ["already_current"]; 401 stale_token (with the Bearer challenge) when the
// token's session or stamp is no longer the person's; the login's 403s for the target company (suspended,
// not active) and the person (suspended, temporary password expired); 429 once the person's
// company_choice budget is spent. authn refuses an impersonation token (403
// impersonation_not_allowed) and a must-change token (403 password_change_required) first.
func handleSwitchCompany(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			log.ErrorContext(r.Context(), "switch company: missing claims in authenticated handler")
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		if c.Act != nil {
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeImpersonationNotAllowed, "not available during an impersonation session")
			return
		}
		var req SwitchCompanyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		out, err := a.Commands.SwitchCompany.Handle(r.Context(), command.SwitchCompanyCommand{
			PersonID:          person.ID(c.Subject),
			Stamp:             c.SecurityStamp,
			CurrentFamily:     refreshtoken.FamilyID(c.FamilyID),
			CurrentMembership: membership.ID(c.MembershipID),
			MembershipID:      membership.ID(req.MembershipID),
		})
		if writeSwitchCompanyRefusal(w, log, r, err) {
			return
		}
		writeSession(w, out)
	})
}

// writeSwitchCompanyRefusal answers a refused company switch and reports whether err was one (nil
// writes nothing).
func writeSwitchCompanyRefusal(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case writePasswordWorkRefusal(w, err):
	case errors.Is(err, command.ErrCompanyNotYours):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
			map[string][]string{"membership_id": {FieldCodeNotYours}})
	case errors.Is(err, command.ErrAlreadyCurrent):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
			map[string][]string{"membership_id": {FieldCodeAlreadyCurrent}})
	case errors.Is(err, command.ErrSessionNotCurrent):
		// authn's stale_token, challenge included: the BFF refreshes once (a credential change
		// while the switch ran) or learns from the refresh that the session ended
		w.Header().Set("WWW-Authenticate", authn.BearerChallenge)
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeStaleToken, "session has been revoked")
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
		log.ErrorContext(r.Context(), "switch company failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
	return true
}
