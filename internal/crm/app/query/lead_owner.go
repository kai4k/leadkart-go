package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadAssigneeReader reads the current assignee of one lead, joining the transaction in ctx when there is
// one: "" for an unassigned lead, [ErrLeadNotFound] for a lead the company does not have (an id that is no
// lead id is none).
type LeadAssigneeReader interface {
	AssigneeOf(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (string, error)
}

// LeadOwnerQuery names the lead.
type LeadOwnerQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
}

// LeadOwnerView is the member a lead is assigned to; Found is false for an unassigned or unknown lead.
type LeadOwnerView struct {
	Owner membership.ID
	Found bool
}

// LeadOwnerHandler answers who a customer lead is assigned to, from CRM's own record of it (the owner an
// order's credit follows): the composition root binds Orders' port to it.
type LeadOwnerHandler struct {
	reader LeadAssigneeReader
}

// NewLeadOwnerHandler wires the handler.
func NewLeadOwnerHandler(reader LeadAssigneeReader) LeadOwnerHandler {
	if reader == nil {
		panic("query: NewLeadOwnerHandler reader required")
	}
	return LeadOwnerHandler{reader: reader}
}

// Handle answers the member the lead is assigned to; an unassigned or unknown lead has no owner.
func (h LeadOwnerHandler) Handle(ctx context.Context, q LeadOwnerQuery) (LeadOwnerView, error) {
	if q.TenantID.IsZero() {
		return LeadOwnerView{}, errors.New("crm lead_owner: tenant id required")
	}
	if q.LeadID.IsZero() {
		return LeadOwnerView{}, errors.New("crm lead_owner: lead id required")
	}
	assignee, err := h.reader.AssigneeOf(ctx, q.TenantID, q.LeadID)
	if errors.Is(err, ErrLeadNotFound) {
		return LeadOwnerView{}, nil
	}
	if err != nil {
		return LeadOwnerView{}, fmt.Errorf("crm lead_owner: %w", err)
	}
	if assignee == "" {
		return LeadOwnerView{}, nil
	}
	return LeadOwnerView{Owner: membership.ID(assignee), Found: true}, nil
}
