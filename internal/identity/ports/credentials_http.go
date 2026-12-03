package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// Admin-managed sign-in (ADR 0078). LeadKart sends no email: an admin resets a forgotten
// password (a temporary password shown once) or changes a member's email; a member asks
// for an email change and an admin who outranks them decides. A person whose sign-in is
// also another company's, a company owner and a super-admin member are LeadKart staff's,
// on the platform surface. Every route refuses an impersonation session.

// ----- Tenant: the member's sign-in ---------------------------------------------------

// POST /api/v1/users/{userId}/password-resets — 201 {temporary_password}, once.
func handleResetUserPassword(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		temp, err := a.Commands.AdminResetPassword.Handle(r.Context(), command.AdminResetPasswordCommand{
			TenantID: tenant.ID(tid), MembershipID: mid, Actor: authn.AuthorityFrom(r.Context()),
		})
		writeTemporaryPassword(w, log, r, temp, err)
	})
}

// PUT /api/v1/users/{userId}/email — 200 with the user as GET /users/{userId}.
func handleChangeUserEmail(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		addr, ok := decodeNewEmail(w, r, "email")
		if !ok {
			return
		}
		err := a.Commands.ChangeUserEmail.Handle(r.Context(), command.ChangeUserEmailCommand{
			TenantID: tenant.ID(tid), MembershipID: mid, Email: addr, Actor: authn.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeCredentialError(w, log, r, err)
			return
		}
		writeUserResult(w, log, r, a, tenant.ID(tid), mid, nil)
	})
}

// ----- Tenant: email-change requests ---------------------------------------------------

// POST /api/v1/email-change-requests — the caller's own; 201 with the request.
func handleCreateEmailChangeRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, mid, ok := callerMembership(w, r)
		if !ok {
			return
		}
		var req CreateEmailChangeRequestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		addr, err := email.New(req.NewEmail)
		if err != nil {
			writeBadField(w, ErrCodeInvalidEmail, "new_email", err)
			return
		}
		actor := authn.AuthorityFrom(r.Context())
		id, err := a.Commands.EmailChangeRequests.Create(r.Context(), command.CreateEmailChangeRequestCommand{
			TenantID: tid, MembershipID: mid, NewEmail: addr, Reason: req.Reason, Actor: actor,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[EmailChangeRequestDto]{
			Log: log, What: "read email change request after write", Status: http.StatusCreated, CreatedID: id.String(), Err: err,
			MapErr: func(w http.ResponseWriter, err error) { writeCredentialError(w, log, r, err) },
			Read: func(ctx context.Context) (EmailChangeRequestDto, error) {
				return readEmailChangeRequest(ctx, a, tid, id, actor)
			},
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

// GET /api/v1/email-change-requests?role=requester|approver — the caller's own requests
// (default), or the pending requests the caller may decide (oldest first).
func handleListEmailChangeRequests(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, mid, ok := callerMembership(w, r)
		if !ok {
			return
		}
		role := r.URL.Query().Get("role")
		if role != "" && role != "requester" && role != "approver" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodePermissionRequestRoleQuery, "role must be one of: requester, approver")
			return
		}
		cursor, pageSize, ok := parsePaginationParams(w, r)
		if !ok {
			return
		}
		var page pagination.Page[*emailchange.Request]
		var err error
		if role == "approver" {
			page, err = a.Commands.EmailChangeRequests.ListDecidable(r.Context(), tid, authn.AuthorityFrom(r.Context()), pageSize, cursor)
		} else {
			page, err = a.Commands.EmailChangeRequests.ListMine(r.Context(), tid, mid, pageSize, cursor)
		}
		writeEmailChangeRequestPage(w, log, r, page, err)
	})
}

// GET /api/v1/email-change-requests/{requestId} — the requester's, or one the caller may
// decide; anyone else 404.
func handleGetEmailChangeRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, _, ok := callerMembership(w, r)
		if !ok {
			return
		}
		id, ok := parseEmailChangeRequestIDPath(w, r)
		if !ok {
			return
		}
		dto, err := readEmailChangeRequest(r.Context(), a, tid, id, authn.AuthorityFrom(r.Context()))
		if err != nil {
			writeCredentialError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// POST /api/v1/email-change-requests/{requestId}/approve|deny — the company's decision.
func handleDecideEmailChangeRequest(log *slog.Logger, a app.Application, approve bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, _, ok := callerMembership(w, r)
		if !ok {
			return
		}
		id, ok := parseEmailChangeRequestIDPath(w, r)
		if !ok {
			return
		}
		reason, ok := decodeDecisionReason(w, r, approve)
		if !ok {
			return
		}
		actor := authn.AuthorityFrom(r.Context())
		err := a.Commands.EmailChangeRequests.Decide(r.Context(), command.DecideEmailChangeRequestCommand{
			TenantID: tid, RequestID: id, Approve: approve, DecisionReason: reason, Actor: actor,
		})
		writeEmailChangeRequestResult(w, log, r, err, func(ctx context.Context) (EmailChangeRequestDto, error) {
			return readEmailChangeRequest(ctx, a, tid, id, actor)
		})
	})
}

// POST /api/v1/email-change-requests/{requestId}/cancel — the requester withdraws it.
func handleCancelEmailChangeRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, mid, ok := callerMembership(w, r)
		if !ok {
			return
		}
		id, ok := parseEmailChangeRequestIDPath(w, r)
		if !ok {
			return
		}
		actor := authn.AuthorityFrom(r.Context())
		err := a.Commands.EmailChangeRequests.Cancel(r.Context(), tid, id, mid)
		writeEmailChangeRequestResult(w, log, r, err, func(ctx context.Context) (EmailChangeRequestDto, error) {
			return readEmailChangeRequest(ctx, a, tid, id, actor)
		})
	})
}

// ----- Platform: LeadKart staff -------------------------------------------------------

// GET /api/v1/platform/email-change-requests — every company's requests staff decide.
func handlePlatformListEmailChangeRequests(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor, pageSize, ok := parsePaginationParams(w, r)
		if !ok {
			return
		}
		page, err := a.Commands.EmailChangeRequests.ListForStaff(r.Context(), pageSize, cursor)
		writeEmailChangeRequestPage(w, log, r, page, err)
	})
}

// POST /api/v1/platform/email-change-requests/{requestId}/approve|deny — any company's.
func handlePlatformDecideEmailChangeRequest(log *slog.Logger, a app.Application, approve bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseEmailChangeRequestIDPath(w, r)
		if !ok {
			return
		}
		reason, ok := decodeDecisionReason(w, r, approve)
		if !ok {
			return
		}
		err := a.Commands.EmailChangeRequests.DecideAsStaff(r.Context(), command.DecideAsStaffCommand{
			RequestID: id, Approve: approve, DecisionReason: reason, Actor: authn.AuthorityFrom(r.Context()),
		})
		writeEmailChangeRequestResult(w, log, r, err, func(ctx context.Context) (EmailChangeRequestDto, error) {
			req, err := a.Commands.EmailChangeRequests.GetForStaff(ctx, id)
			if err != nil {
				return EmailChangeRequestDto{}, err
			}
			return emailChangeRequestDto(req), nil
		})
	})
}

// PUT /api/v1/platform/persons/{personId}/email — 200 with the person.
func handlePlatformChangePersonEmail(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pid, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		addr, ok := decodeNewEmail(w, r, "email")
		if !ok {
			return
		}
		err := a.Commands.ChangeUserEmail.HandlePlatform(r.Context(), command.ChangePersonEmailCommand{
			PersonID: pid, Email: addr, Actor: authn.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeCredentialError(w, log, r, err)
			return
		}
		writePersonResult(w, log, r, a, pid, nil)
	})
}

// POST /api/v1/platform/persons/{personId}/password-resets — 201 {temporary_password}.
func handlePlatformResetPersonPassword(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pid, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		temp, err := a.Commands.AdminResetPassword.HandlePlatform(r.Context(), command.PlatformResetPasswordCommand{
			PersonID: pid, Actor: authn.AuthorityFrom(r.Context()),
		})
		writeTemporaryPassword(w, log, r, temp, err)
	})
}

// ----- helpers ------------------------------------------------------------------------

// writeTemporaryPassword answers a reset: 201 with the temporary password, never cached.
// The value is in this body only: it is never logged or stored in clear.
func writeTemporaryPassword(w http.ResponseWriter, log *slog.Logger, r *http.Request, temp string, err error) {
	if err != nil {
		writeCredentialError(w, log, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpanswer.WriteJSON(w, http.StatusCreated, TemporaryPasswordResponse{TemporaryPassword: temp, MustChangePassword: true})
}

// writeEmailChangeRequestResult answers a decision or a cancel: 200 with the request as
// its GET returns it; 204 when the caller may no longer see it (ADR 0074).
func writeEmailChangeRequestResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error,
	read func(ctx context.Context) (EmailChangeRequestDto, error),
) {
	httpanswer.Answer(w, r, httpanswer.Mutation[EmailChangeRequestDto]{
		Log: log, What: "read email change request after write", Status: http.StatusOK, Err: err,
		MapErr:    func(w http.ResponseWriter, err error) { writeCredentialError(w, log, r, err) },
		Read:      read,
		Hidden:    func(err error) bool { return errors.Is(err, command.ErrEmailChangeRequestNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func writeEmailChangeRequestPage(w http.ResponseWriter, log *slog.Logger, r *http.Request, page pagination.Page[*emailchange.Request], err error) {
	if err != nil {
		writeCredentialError(w, log, r, err)
		return
	}
	out := ListEmailChangeRequestsResponse{Requests: make([]EmailChangeRequestDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
	for _, req := range page.Items {
		out.Requests = append(out.Requests, emailChangeRequestDto(req))
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}

func readEmailChangeRequest(ctx context.Context, a app.Application, tid tenant.ID, id emailchange.ID, actor authority.Actor) (EmailChangeRequestDto, error) {
	req, err := a.Commands.EmailChangeRequests.Get(ctx, tid, id, actor)
	if err != nil {
		return EmailChangeRequestDto{}, err
	}
	return emailChangeRequestDto(req), nil
}

// emailChangeRequestDto maps the aggregate onto the wire. Pure shape translation.
func emailChangeRequestDto(r *emailchange.Request) EmailChangeRequestDto {
	return EmailChangeRequestDto{
		ID: r.ID().String(), TenantID: r.TenantID().String(), RequesterMembershipID: r.RequesterMembershipID().String(),
		PersonID: r.PersonID().String(), CurrentEmail: r.CurrentEmail().String(), NewEmail: r.NewEmail().String(),
		Reason: r.Reason(), Approver: string(r.Approver()), State: string(r.State()),
		DecidedByMembershipID: r.DecidedBy().Membership.String(), DecidedByStaff: !r.DecidedBy().Person.IsZero(),
		DecidedAt: r.DecidedAt(), DecisionReason: r.DecisionReason(), CancelCause: string(r.CancelCause()),
		CreatedAt: r.CreatedAt(), UpdatedAt: r.UpdatedAt(),
	}
}

// callerMembership is the caller's tenant and membership from the verified token.
func callerMembership(w http.ResponseWriter, r *http.Request) (tenant.ID, membership.ID, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	tid, tok := tenancy.FromContext(r.Context())
	if !ok || c.MembershipID == "" || !tok || tid == "" {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
		return "", "", false
	}
	return tenant.ID(tid), membership.ID(c.MembershipID), true
}

func parseEmailChangeRequestIDPath(w http.ResponseWriter, r *http.Request) (emailchange.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("requestId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidEmailChangeRequestID, "requestId path parameter must be a UUID")
		return "", false
	}
	return emailchange.ID(id), true
}

// decodeNewEmail reads {field: address} and parses the address (400 invalid_email).
func decodeNewEmail(w http.ResponseWriter, r *http.Request, field string) (email.Address, bool) {
	var req ChangeUserEmailRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
		return email.Address{}, false
	}
	addr, err := email.New(req.Email)
	if err != nil {
		writeBadField(w, ErrCodeInvalidEmail, field, err)
		return email.Address{}, false
	}
	return addr, true
}

// decodeDecisionReason reads a deny's body ({decision_reason}, required by the aggregate);
// an approve takes no body.
func decodeDecisionReason(w http.ResponseWriter, r *http.Request, approve bool) (string, bool) {
	if approve {
		return "", true
	}
	var req DenyEmailChangeRequestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
		return "", false
	}
	return req.DecisionReason, true
}

// writeCredentialError maps every refusal of the ADR 0078 commands (err is never nil).
func writeCredentialError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case writePasswordWorkRefusal(w, err):
	case errors.Is(err, authority.ErrCredentialsStaffOnly), errors.Is(err, command.ErrNotAllowedCrossCompany):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeNotAllowedCrossCompany,
			"only LeadKart staff may change this person's sign-in")
	case errors.Is(err, emailchange.ErrSelfDecision):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeSelfModificationForbidden, "nobody decides their own request")
	case writeAuthorityError(w, err):
	case errors.Is(err, command.ErrCredentialsMemberInactive):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeUserInactive, "the member is not active in this company")
	case errors.Is(err, command.ErrEmailTaken):
		httpanswer.WriteFieldProblem(w, http.StatusConflict, ErrCodeEmailTaken, "the email is already in use",
			map[string][]string{"email": {ErrCodeEmailTaken}})
	case errors.Is(err, person.ErrSameEmail), errors.Is(err, emailchange.ErrSameEmail):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeEmailSame, "the new email is the current email")
	case errors.Is(err, command.ErrEmailChangePending):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeEmailChangePending, "a pending email change request exists")
	case errors.Is(err, command.ErrEmailChangeRequestNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeEmailChangeRequestNotFound, "")
	case errors.Is(err, emailchange.ErrNotPending):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeEmailChangeRequestNotPending, "")
	case errors.Is(err, emailchange.ErrInvalid):
		writeInvalid(w, ErrCodeEmailChangeRequestInvalid, err)
	case errors.Is(err, command.ErrUserNotFound), errors.Is(err, membership.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUserNotFound, "")
	case errors.Is(err, command.ErrPersonNotFound), errors.Is(err, person.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePersonNotFound, "")
	default:
		log.ErrorContext(r.Context(), "sign-in change failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
