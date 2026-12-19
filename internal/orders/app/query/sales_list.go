package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// What the quotation and order lists share (ADR 0089): the owner and team filter over the caller's lead scope, and the
// cursor of the list's sort.

// WithTeam wires the reporting tree a list's `team` filter reads. Without it a team filter is refused, never read as
// nobody or everybody.
func WithTeam(team TeamReader) Option {
	return func(s *settings) { s.team = team }
}

// ownedLeads is the lead filter of a list with a customer search and an owner or team filter. With neither owner nor
// team it is [customerNames.leadFilter]. Otherwise the requested members (the owners and the team's subtree, leavers
// included) are narrowed by the caller's scope: a member outside it reads nothing, never the whole scope.
func (c customerNames) ownedLeads(ctx context.Context, tid tenant.ID, query string, owners listquery.OwnerQuery, scope leadscope.Scope, team TeamReader, leads LeadSource) (ids []string, restricted bool, err error) {
	return c.ownedSearch(ctx, tid, CustomerSearch{Name: query}, MaxCustomerMatches, owners, scope, team, leads)
}

// ownedSearch is [customerNames.ownedLeads] for any [CustomerSearch] and its cap.
func (c customerNames) ownedSearch(ctx context.Context, tid tenant.ID, s CustomerSearch, maxMatches int, owners listquery.OwnerQuery, scope leadscope.Scope, team TeamReader, leads LeadSource) (ids []string, restricted bool, err error) {
	if len(owners.Owners) == 0 && owners.Team == "" {
		return c.searchFilter(ctx, tid, s, scope, leads, maxMatches)
	}
	requested := append([]string(nil), owners.Owners...)
	if owners.Team != "" {
		if team == nil {
			return nil, true, errors.New("team filter needs the reporting tree wired")
		}
		nodes, err := team.Subtree(ctx, tenancy.ID(tid), owners.Team)
		if err != nil {
			return nil, true, fmt.Errorf("team: %w", err)
		}
		for _, n := range nodes {
			requested = append(requested, n.ID)
		}
	}
	if len(requested) == 0 {
		return nil, true, nil // a team of nobody asks for nobody
	}
	members, _, _ := scope.Narrow(requested, false)
	if len(members) == 0 {
		return nil, true, nil
	}
	if !s.asked() {
		ids, err = leads.LeadIDsAssignedTo(ctx, tenancy.ID(tid), members)
		if err != nil {
			return nil, true, fmt.Errorf("owned leads: %w", err)
		}
		return ids, true, nil
	}
	ids, err = c.matches(ctx, tid, s, members, maxMatches)
	if err != nil {
		return nil, true, err
	}
	return ids, true, nil
}

// The sorts of the quotation and order lists. The zero Sort reads as the default, newest placed first.
var defaultSalesSort = listquery.Sort{Key: "placed", Dir: listquery.Desc}

// SalesSortAmount is the sort key of a document's total.
const SalesSortAmount = "amount"

// salesCursor is the cursor of a page's last row under sort: its total or its placed instant, beside its id.
func salesCursor(sort listquery.Sort, id string, createdAt time.Time, totalPaise int64) pagination.Cursor {
	if sort == (listquery.Sort{}) {
		sort = defaultSalesSort
	}
	c := pagination.Cursor{Key: sort.String(), ID: id}
	if sort.Key == SalesSortAmount {
		c.Num = &totalPaise
	} else {
		c.SortValue = createdAt
	}
	return c
}
