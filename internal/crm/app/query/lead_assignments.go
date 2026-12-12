package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadAssignmentReadModel is what the lead scope of other modules reads of CRM's assignments: the leads
// held by some members, and the assignee of one lead.
type LeadAssignmentReadModel interface {
	// AssigneeOf is [LeadAssigneeReader.AssigneeOf].
	AssigneeOf(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (string, error)
	// IDsAssignedTo are the ids of the leads assigned to any of members.
	IDsAssignedTo(ctx context.Context, tenantID tenant.ID, members []string) ([]string, error)
}

// LeadAssignmentsQuery names the members whose leads are asked.
type LeadAssignmentsQuery struct {
	TenantID tenant.ID
	Members  []string
}

// LeadAssignmentsHandler answers the lead scope's two questions (which leads does this member see; whom is
// this lead assigned to), for the modules whose rows follow a lead (the composition root binds their
// LeadSource ports to it).
type LeadAssignmentsHandler struct {
	model LeadAssignmentReadModel
}

// NewLeadAssignmentsHandler wires the handler.
func NewLeadAssignmentsHandler(model LeadAssignmentReadModel) LeadAssignmentsHandler {
	if model == nil {
		panic("query: NewLeadAssignmentsHandler read model required")
	}
	return LeadAssignmentsHandler{model: model}
}

// Handle answers the ids of the leads assigned to any of the members; none asked, none read.
func (h LeadAssignmentsHandler) Handle(ctx context.Context, q LeadAssignmentsQuery) ([]string, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("crm lead_assignments: tenant id required")
	}
	if len(q.Members) == 0 {
		return []string{}, nil
	}
	ids, err := h.model.IDsAssignedTo(ctx, q.TenantID, q.Members)
	if err != nil {
		return nil, fmt.Errorf("crm lead_assignments: %w", err)
	}
	return ids, nil
}

// AssigneeOf answers the assignee of the lead ("" when unassigned); found is false for a lead the company
// does not have, which nobody's scope covers.
func (h LeadAssignmentsHandler) AssigneeOf(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (assignee string, found bool, err error) {
	if tenantID.IsZero() {
		return "", false, errors.New("crm lead_assignments: tenant id required")
	}
	if leadID.IsZero() {
		return "", false, errors.New("crm lead_assignments: lead id required")
	}
	assignee, err = h.model.AssigneeOf(ctx, tenantID, leadID)
	if errors.Is(err, ErrLeadNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("crm lead_assignments: %w", err)
	}
	return assignee, true, nil
}
