package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader answers who is under a member in the reporting tree: the one read of
// Identity's reporting tree a lead scope needs (common/leadscope, ADR 0075). The composition
// root binds it to identity/adapters ReportingTreePG.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// LeadSource answers which leads are assigned to whom. It is read-only and tenant-scoped;
// the implementation lives in the composition root, because the assignment is owned by CRM
// and another module may not read its schema.
type LeadSource interface {
	// LeadIDsAssignedTo returns the ids of the tenant's leads whose current
	// assignee is one of members.
	LeadIDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error)
	// AssigneeOf returns a lead's current assignee ("" when it is unassigned) and whether the
	// lead exists in the tenant at all: an unknown lead is not an unassigned one.
	AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (assignee string, found bool, err error)
}

// ContactReader is the batched lead-contact read (CRM's LeadDirectory answers it): the module holds
// only lead ids and learns who each lead is without reading CRM's schema.
type ContactReader interface {
	// Contacts returns the contact of each lead id that exists in the tenant, keyed by the id. Ids that
	// are unknown are absent from the map. One round trip whatever the number of ids.
	Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error)
}

// NumberReader answers the human numbers of orders ("SO-0412", LB-8) without reading the Orders
// schema (Orders' OrderNumbers answers it; RW2-2).
type NumberReader interface {
	// NumberDisplays returns the display number of each order id that exists in the tenant, keyed by
	// the id; unknown ids are absent. One round trip whatever the number of ids.
	NumberDisplays(ctx context.Context, tenantID tenancy.ID, orderIDs []string) (map[string]string, error)
}
