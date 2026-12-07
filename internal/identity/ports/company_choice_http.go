package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0079: one person, one login, Active in several companies. A right password of a person who
// may sign in to more than one company answers 403 company_choice_required with a short-lived
// token; these two credential routes list what it offers and exchange it for a session.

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
		out, err := a.Commands.ChooseCompany.Handle(r.Context(), command.ChooseCompanyCommand{
			Token:        req.CompanyChoiceToken,
			MembershipID: membership.ID(req.MembershipID),
			DeviceLabel:  resolveDeviceLabel(req.DeviceLabel, r),
		})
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

// writeCompanyChoiceExpired is the 401 of a company-choice token that is malformed, expired or
// stale: sign in again.
func writeCompanyChoiceExpired(w http.ResponseWriter) {
	httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeCompanyChoiceExpired, "the company choice expired; sign in again")
}
