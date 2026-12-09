// Package leadcontact is how a module that holds only a lead's id (Orders keeps customer_lead_id,
// nothing more) learns who that lead is, without reading CRM's schema: the contact name and phone for
// a page of ids in one batched call, and a name search that answers with lead ids.
//
// It is the second shared lead question after [leadscope] (who a lead is assigned to). The CRM
// adapter implements it; the composition root hands it to the module that asks. Both reads are
// tenant-scoped and return only what the caller already holds ids for (a page the caller's scope
// has already admitted), so a name is never shown outside the scope that found the record.
package leadcontact

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Contact is the part of a lead a document list or a Home row shows: who it is, where, and how to call.
type Contact struct {
	Name string
	City string
	// PhoneE164 is "" when the lead has none (a customer a workbook import brought without one).
	PhoneE164 string
}

// ContactReader is the batched contact read alone, for a module that names leads but never searches
// them (Dispatch, the Home).
type ContactReader interface {
	// Contacts returns the contact of each lead id that exists in the tenant, keyed by the id. Ids that
	// are unknown are absent from the map. One round trip whatever the number of ids.
	Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]Contact, error)
}

// Directory answers the two lead-contact questions.
type Directory interface {
	ContactReader
	// SearchByName returns the ids of the tenant's leads whose contact name STARTS with query
	// (case-insensitive), at most limit of them. A prefix, not "contains": behind row-level security
	// Postgres can serve only comparisons from an index, never LIKE or trigram operators, so a prefix
	// range is what stays indexed at any company size. The caller asks for one more than it accepts to
	// learn that a search was too broad.
	SearchByName(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error)
	// SearchByNameAssignedTo is [Directory.SearchByName] inside a restricted lead scope: only the leads
	// whose current assignee is one of assignees (the members of a restricted lead scope), at most limit of
	// them. The scope is applied in the read itself, so a caller's cap counts only the leads they may
	// see and a "too broad" answer says nothing about the rest of the company.
	SearchByNameAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error)
}
