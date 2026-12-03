package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The plain reads of the email-change requests (ADR 0078). The approver queue and the
// decision who may read one request share the authority facts with the commands, so they
// live there (command.ListDecidableEmailChangeRequestsHandler,
// command.AuthorizeEmailChangeRequestViewHandler); the port reads the request here after
// the command allowed it.

// EmailChangeRequestView is the read shape of [emailchange.Request].
type EmailChangeRequestView struct {
	ID                    string
	TenantID              string
	RequesterMembershipID string
	PersonID              string
	CurrentEmail          string
	NewEmail              string
	Reason                string
	Approver              string
	State                 string
	// DecidedByMembershipID is the deciding member of the company; empty when staff decided.
	DecidedByMembershipID string
	// DecidedByStaff is true when LeadKart staff decided (their person is never shown).
	DecidedByStaff bool
	DecidedAt      time.Time
	DecisionReason string
	CancelCause    string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// projectEmailChangeRequest is the read shape of r. Pure.
func projectEmailChangeRequest(r *emailchange.Request) EmailChangeRequestView {
	return EmailChangeRequestView{
		ID: r.ID().String(), TenantID: r.TenantID().String(), RequesterMembershipID: r.RequesterMembershipID().String(),
		PersonID: r.PersonID().String(), CurrentEmail: r.CurrentEmail().String(), NewEmail: r.NewEmail().String(),
		Reason: r.Reason(), Approver: string(r.Approver()), State: string(r.State()),
		DecidedByMembershipID: r.DecidedBy().Membership.String(), DecidedByStaff: !r.DecidedBy().Person.IsZero(),
		DecidedAt: r.DecidedAt(), DecisionReason: r.DecisionReason(), CancelCause: string(r.CancelCause()),
		CreatedAt: r.CreatedAt(), UpdatedAt: r.UpdatedAt(),
	}
}

// EmailChangeRequestPage projects a page of requests (the approver queue's, from the
// command side) onto the read shape.
func EmailChangeRequestPage(p pagination.Page[*emailchange.Request]) pagination.Page[EmailChangeRequestView] {
	out := pagination.Page[EmailChangeRequestView]{Items: make([]EmailChangeRequestView, 0, len(p.Items)), HasMore: p.HasMore, NextCursor: p.NextCursor}
	for _, r := range p.Items {
		out.Items = append(out.Items, projectEmailChangeRequest(r))
	}
	return out
}

// ----- GetEmailChangeRequest ---------------------------------------------------------

// GetEmailChangeRequestQuery reads one request: of TenantID (the company surface, after
// command.AuthorizeEmailChangeRequestViewHandler allowed it), or of any company when
// TenantID is zero (the platform surface; the route holds the platform permission).
type GetEmailChangeRequestQuery struct {
	TenantID  tenant.ID
	RequestID emailchange.ID
}

// GetEmailChangeRequestHandler runs the read.
type GetEmailChangeRequestHandler struct{ requests emailchange.Repository }

// NewGetEmailChangeRequestHandler wires the handler.
func NewGetEmailChangeRequestHandler(r emailchange.Repository) GetEmailChangeRequestHandler {
	if r == nil {
		panic("query: NewGetEmailChangeRequestHandler requests repository required")
	}
	return GetEmailChangeRequestHandler{requests: r}
}

// Handle returns the view or [emailchange.ErrNotFound].
func (h GetEmailChangeRequestHandler) Handle(ctx context.Context, q GetEmailChangeRequestQuery) (EmailChangeRequestView, error) {
	req, err := h.requests.GetByID(ctx, q.TenantID, q.RequestID)
	if err != nil {
		return EmailChangeRequestView{}, fmt.Errorf("get_email_change_request: %w", err)
	}
	return projectEmailChangeRequest(req), nil
}

// ----- ListMyEmailChangeRequests -----------------------------------------------------

// ListMyEmailChangeRequestsQuery is the requester's own history in their company.
type ListMyEmailChangeRequestsQuery struct {
	TenantID              tenant.ID
	RequesterMembershipID membership.ID
	Cursor                pagination.Cursor
	PageSize              int
}

// ListMyEmailChangeRequestsHandler lists the caller's own requests, newest first, every state.
type ListMyEmailChangeRequestsHandler struct{ requests emailchange.Repository }

// NewListMyEmailChangeRequestsHandler wires the handler.
func NewListMyEmailChangeRequestsHandler(r emailchange.Repository) ListMyEmailChangeRequestsHandler {
	if r == nil {
		panic("query: NewListMyEmailChangeRequestsHandler requests repository required")
	}
	return ListMyEmailChangeRequestsHandler{requests: r}
}

// Handle returns one page.
func (h ListMyEmailChangeRequestsHandler) Handle(ctx context.Context, q ListMyEmailChangeRequestsQuery) (pagination.Page[EmailChangeRequestView], error) {
	if q.TenantID.IsZero() || q.RequesterMembershipID.IsZero() {
		return pagination.Page[EmailChangeRequestView]{}, errors.New("list_my_email_change_requests: tenant and requester required")
	}
	page, err := h.requests.ListByRequester(ctx, q.TenantID, q.RequesterMembershipID, pagination.ClampPageSize(q.PageSize), q.Cursor)
	if err != nil {
		return pagination.Page[EmailChangeRequestView]{}, fmt.Errorf("list_my_email_change_requests: %w", err)
	}
	return EmailChangeRequestPage(page), nil
}

// ----- ListStaffEmailChangeRequests --------------------------------------------------

// ListStaffEmailChangeRequestsQuery is the staff queue: every company's pending requests,
// of one approver when Approver is set (staff may decide any; a request whose approver is
// still company but whose requester has since become an owner shows here too, review
// ACR-M4).
type ListStaffEmailChangeRequestsQuery struct {
	Approver emailchange.Approver // zero: every pending request
	Cursor   pagination.Cursor
	PageSize int
}

// ListStaffEmailChangeRequestsHandler lists the staff queue, oldest first.
type ListStaffEmailChangeRequestsHandler struct{ requests emailchange.Repository }

// NewListStaffEmailChangeRequestsHandler wires the handler.
func NewListStaffEmailChangeRequestsHandler(r emailchange.Repository) ListStaffEmailChangeRequestsHandler {
	if r == nil {
		panic("query: NewListStaffEmailChangeRequestsHandler requests repository required")
	}
	return ListStaffEmailChangeRequestsHandler{requests: r}
}

// Handle returns one page.
func (h ListStaffEmailChangeRequestsHandler) Handle(ctx context.Context, q ListStaffEmailChangeRequestsQuery) (pagination.Page[EmailChangeRequestView], error) {
	if q.Approver != "" && !q.Approver.Valid() {
		return pagination.Page[EmailChangeRequestView]{}, fmt.Errorf("%w: approver %q", emailchange.ErrInvalid, q.Approver)
	}
	page, err := h.requests.ListPending(ctx, "", q.Approver, pagination.ClampPageSize(q.PageSize), q.Cursor)
	if err != nil {
		return pagination.Page[EmailChangeRequestView]{}, fmt.Errorf("list_staff_email_change_requests: %w", err)
	}
	return EmailChangeRequestPage(page), nil
}
