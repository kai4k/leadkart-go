package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// AddRoutes registers Platform HTTP handlers on mux (ADR 0059). Mat Ryer
// 2024 canon: ports own request/response translation, not the URL space.
//
// verifier and stampValidator gate every route — both MUST be non-nil to
// register anything. Pass (nil, nil) only from fixtures that skip the auth
// surface; every platform route is gated, so that registers nothing.
func AddRoutes(
	mux *http.ServeMux,
	log *slog.Logger,
	a app.Application,
	verifier authn.Verifier,
	stampValidator authn.StampValidator,
) {
	if verifier == nil || stampValidator == nil {
		// No anonymous surface — without a verifier, register nothing.
		return
	}

	// RequirePlatformGate(...)(perm) = platform-tenant anchor (is_platform=true
	// AND tenant_slug=="platform", multi-tenancy.md "Platform admin endpoints")
	// AND the named permission, and it attributes the operator on the request's
	// act claim (one implementation, shared with identity's platform routes). A
	// tenant role mis-granted Platform.* permissions still can't reach these
	// routes: its JWT carries is_platform=false.
	//
	// UnverifiedContacts writes + the Platform-only LIST: LIST is the most
	// sensitive, it exposes the whole pipeline including PII.
	platformContactsGate := authn.RequirePlatformGate(verifier, stampValidator)(
		permission.IdentityPermissions.PlatformUnverifiedContacts.Manage)
	// The console is platform staff only, never a company's: every route is wrapped in authn.RejectTenantScope, so an operator who
	// entered a company's scope (X-Tenant-Id) is refused (403 tenant_scope_not_supported), not shown the platform's queue under a
	// company's header.
	mux.Handle("POST /api/v1/platform/unverified-contacts",
		authn.RejectTenantScope(platformContactsGate(handleCreateUnverifiedContact(log, a))))
	mux.Handle("POST /api/v1/platform/unverified-contacts/{id}/calls",
		authn.RejectTenantScope(platformContactsGate(handleLogVerificationCall(log, a))))
	mux.Handle("POST /api/v1/platform/unverified-contacts/{id}/verify",
		authn.RejectTenantScope(platformContactsGate(handleVerifyUnverifiedContact(log, a))))
	mux.Handle("POST /api/v1/platform/unverified-contacts/{id}/reject",
		authn.RejectTenantScope(platformContactsGate(handleRejectUnverifiedContact(log, a))))
	mux.Handle("GET /api/v1/platform/unverified-contacts",
		authn.RejectTenantScope(platformContactsGate(handleListUnverifiedContacts(log, a))))
	mux.Handle("GET /api/v1/platform/unverified-contacts/{id}",
		authn.RejectTenantScope(platformContactsGate(handleGetContact(log, a))))
	mux.Handle("GET /api/v1/platform/unverified-contacts/{id}/calls",
		authn.RejectTenantScope(platformContactsGate(handleListContactCalls(log, a))))
	mux.Handle("PATCH /api/v1/platform/unverified-contacts/{id}",
		authn.RejectTenantScope(platformContactsGate(handleEditContact(log, a))))
	mux.Handle("POST /api/v1/platform/unverified-contacts/{id}/do-not-contact",
		authn.RejectTenantScope(platformContactsGate(handleSetDoNotContact(log, a, true))))
	mux.Handle("POST /api/v1/platform/unverified-contacts/{id}/do-not-contact/lift",
		authn.RejectTenantScope(platformContactsGate(handleSetDoNotContact(log, a, false))))

	AddMarketplaceRoutes(mux, log, a, verifier, stampValidator)
	AddWalletRoutes(mux, log, a, verifier, stampValidator)
	AddEntitlementRoutes(mux, log, a, verifier, stampValidator)
}

// ----- Handlers ------------------------------------------------------------

func handleCreateUnverifiedContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req CreateUnverifiedContactRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		form, err := formOf(req)
		if err != nil {
			writeLeadFormFault(w, err)
			return
		}

		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}

		out, err := a.Commands.CreateUnverifiedContact.Handle(r.Context(), command.CreateUnverifiedContactCommand{
			Form:      form,
			CreatedBy: unverifiedcontact.MembershipID(membershipID),
		})
		if writeDuplicate(w, err) {
			return
		}
		if err != nil {
			log.ErrorContext(r.Context(), "create unverified contact failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		warnings := []string{}
		if out.PreviouslyRejected {
			warnings = append(warnings, "previously_rejected")
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateUnverifiedContactResponse{
			ContactID: out.ContactID.String(), Warnings: warnings,
		})
	})
}

func handleLogVerificationCall(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contactID, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		var req LogVerificationCallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		outcome := verificationcall.OutcomeCode(req.Outcome)
		if !outcome.IsValid() {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidCallOutcome,
				"outcome must be one of: verified, rejected, busy, no_answer, wrong_number")
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}

		out, err := a.Commands.LogVerificationCall.Handle(r.Context(), command.LogVerificationCallCommand{
			ContactID:             unverifiedcontact.ID(contactID),
			Outcome:               outcome,
			Notes:                 req.Notes,
			CallbackWindowStartAt: req.CallbackWindowStartAt,
			CallbackWindowEndAt:   req.CallbackWindowEndAt,
			LoggedBy:              unverifiedcontact.MembershipID(membershipID),
		})
		switch {
		case errors.Is(err, command.ErrContactNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeContactNotFound, "")
			return
		case errors.Is(err, unverifiedcontact.ErrDoNotContact):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDoNotContact, "this contact is marked do not contact")
			return
		case errors.Is(err, unverifiedcontact.ErrInvalid),
			errors.Is(err, verificationcall.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidCallOutcome, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "log verification call failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, LogVerificationCallResponse{
			CallID: out.CallID.String(),
		})
	})
}

func handleVerifyUnverifiedContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contactID, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		out, err := a.Commands.VerifyUnverifiedContact.Handle(r.Context(), command.VerifyUnverifiedContactCommand{
			ContactID:  unverifiedcontact.ID(contactID),
			VerifiedBy: unverifiedcontact.MembershipID(membershipID),
		})
		switch {
		case errors.Is(err, command.ErrContactNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeContactNotFound, "")
			return
		case errors.Is(err, unverifiedcontact.ErrDoNotContact):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDoNotContact, "this contact is marked do not contact")
			return
		case errors.Is(err, command.ErrContactAlreadyTerminal):
			// H11 — refuse duplicate verify: avoids a second
			// LeadVerifiedV1 and a phantom PlatformLead.
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeContactAlreadyTerminal,
				"contact is already in a terminal state")
			return
		case errors.Is(err, unverifiedcontact.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidCallOutcome, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "verify unverified contact failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, VerifyUnverifiedContactResponse{
			PlatformLeadID: out.PlatformLeadID.String(),
		})
	})
}

func handleRejectUnverifiedContact(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contactID, ok := parsePathUUID(w, r, "id", ErrCodeInvalidContactID)
		if !ok {
			return
		}
		var req RejectUnverifiedContactRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if strings.TrimSpace(req.Reason) == "" {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidBody, "reason required")
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		err := a.Commands.RejectUnverifiedContact.Handle(r.Context(), command.RejectUnverifiedContactCommand{
			ContactID:  unverifiedcontact.ID(contactID),
			Reason:     req.Reason,
			RejectedBy: unverifiedcontact.MembershipID(membershipID),
		})
		switch {
		case errors.Is(err, command.ErrContactNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeContactNotFound, "")
			return
		case errors.Is(err, unverifiedcontact.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidBody, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "reject unverified contact failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// ----- Helpers --------------------------------------------------------------

// parsePathUUID returns the named path param if it's a valid UUID, else
// writes a 400 and returns ok=false.
func parsePathUUID(w http.ResponseWriter, r *http.Request, name, errCode string) (string, bool) {
	id, ok := authn.CanonicalID(r.PathValue(name))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCode, name+" must be a UUID")
		return "", false
	}
	return id, true
}

// parsePageSize parses ?page_size=N by the one rule of every list (httpanswer.PageSize: a
// positive integer, or absent for the default) and clamps it; false means 400 is written.
func parsePageSize(w http.ResponseWriter, r *http.Request) (int, bool) {
	n, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
	return pagination.ClampPageSize(n), ok
}

// membershipIDFromCtx returns the JWT's membership_id (for "who did this"
// stamps) and ok=false when absent or non-UUID; callers surface 401.
func membershipIDFromCtx(r *http.Request) (string, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		return "", false
	}
	return authn.CanonicalID(c.MembershipID)
}
