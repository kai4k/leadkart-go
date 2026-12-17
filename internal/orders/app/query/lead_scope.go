package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The lead reads of an Orders scope check. common/leadscope is pure: it says which assignees a
// scope covers, and Orders reads the leads through its own LeadSource port here.

// leadIDsInScope is a list's lead filter: restricted false = the whole company; otherwise the ids of
// the leads assigned to the scope's members (none, without a read, for a scope with nobody in it).
func leadIDsInScope(ctx context.Context, scope leadscope.Scope, leads LeadSource, tid tenancy.ID) (ids []string, restricted bool, err error) {
	members, restricted := scope.LeadFilter()
	if !restricted || len(members) == 0 {
		return nil, restricted, nil
	}
	ids, err = leads.LeadIDsAssignedTo(ctx, tid, members)
	if err != nil {
		return nil, true, fmt.Errorf("lead ids in scope: %w", err)
	}
	return ids, true, nil
}

// leadVisible reports whether one lead is visible to the scope, reading it only when the scope
// alone does not decide ([leadscope.Scope.LeadVerdict]).
func leadVisible(ctx context.Context, scope leadscope.Scope, leads LeadSource, tid tenancy.ID, leadID string) (bool, error) {
	if visible, known := scope.LeadVerdict(); known {
		return visible, nil
	}
	_, visible, err := LeadAccess(ctx, scope, leads, tid, leadID)
	return visible, err
}

// LeadAccess reads one lead and answers whether it exists in the tenant and whether the scope sees
// it, for the whole-company scope too: quotation create and the customer account answer 404 for an
// unknown lead whatever the caller's scope (review G4 M-1).
func LeadAccess(ctx context.Context, scope leadscope.Scope, leads LeadSource, tid tenancy.ID, leadID string) (found, visible bool, err error) {
	assignee, found, err := leads.AssigneeOf(ctx, tid, leadID)
	if err != nil {
		return false, false, fmt.Errorf("lead assignee: %w", err)
	}
	return found, scope.SeesLead(assignee, found), nil
}
