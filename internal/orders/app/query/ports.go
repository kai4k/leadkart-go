package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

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

// LeadDirectory answers the lead-contact questions the Orders lists ask (CRM's LeadDirectory
// answers it): the contacts of a page of leads, and the searches that answer with lead ids.
type LeadDirectory interface {
	// Contacts returns the contact of each lead id that exists in the tenant, keyed by the id. Ids that
	// are unknown are absent from the map. One round trip whatever the number of ids.
	Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error)
	// SearchByName returns the ids of the tenant's leads whose contact name STARTS with query
	// (case-insensitive), at most limit of them. A prefix, not "contains": behind row-level security
	// Postgres can serve only comparisons from an index, never LIKE or trigram operators, so a prefix
	// range is what stays indexed at any company size. The caller asks for one more than it accepts to
	// learn that a search was too broad.
	SearchByName(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error)
	// SearchByNameAssignedTo is SearchByName inside a restricted lead scope: only the leads whose
	// current assignee is one of assignees (the members of a restricted lead scope), at most limit of
	// them. The scope is applied in the read itself, so a caller's cap counts only the leads they may
	// see and a "too broad" answer says nothing about the rest of the company.
	SearchByNameAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error)
	// SearchByPhone returns the ids of the leads whose 10-digit number STARTS with the digits typed; SearchByGSTIN
	// those whose GSTIN is exactly gstin. The AssignedTo forms read inside a restricted lead scope, as above.
	SearchByPhone(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error)
	SearchByPhoneAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error)
	SearchByGSTIN(ctx context.Context, tenantID tenancy.ID, gstin string, limit int) ([]string, error)
	SearchByGSTINAssignedTo(ctx context.Context, tenantID tenancy.ID, gstin string, assignees []string, limit int) ([]string, error)
}

// TeamReader answers who is under a member in the reporting tree: the one read of Identity's
// reporting tree a lead scope and the decide facts need (common/leadscope, ADR 0075). The
// composition root binds it to Identity's reporting tree.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}
