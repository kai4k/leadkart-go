// activity.go — Analytics' read of Identity: the members of the reporting tree the activity targets
// are set for.
package bridges

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"time"

	analyticsquery "github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// ActivityMembers answers activitytarget.MemberLister from Identity's TargetPeopleHandler.
type ActivityMembers struct {
	People identityquery.TargetPeopleHandler
}

var _ activitytarget.MemberLister = ActivityMembers{}

// Members satisfies activitytarget.MemberLister.
func (b ActivityMembers) Members(ctx context.Context, tenantID tenancy.ID, ids []string, all bool) ([]activitytarget.Member, error) {
	asked := make([]memberid.ID, len(ids))
	for i, id := range ids {
		asked[i] = memberid.ID(id)
	}
	got, err := b.People.Handle(ctx, identityquery.TargetPeopleQuery{TenantID: tenantID, IDs: asked, All: all})
	if err != nil {
		return nil, err
	}
	out := make([]activitytarget.Member, len(got))
	for i, p := range got {
		out[i] = activitytarget.Member{
			MembershipID: p.MembershipID.String(), PersonID: p.PersonID.String(), Name: p.Name, Active: p.Active,
			ReportsTo: p.ReportsTo.String(), Rank: p.Rank, JoinedAt: p.JoinedAt, LeftAt: p.LeftAt,
		}
	}
	return out, nil
}

// ActivitySalesTargets answers each member's sales target over the months of from to to, from the Orders targets board.
func ActivitySalesTargets(targets ordersquery.GetTargetsHandler) func(context.Context, tenancy.ID, leadscope.Scope, time.Time, time.Time) (map[string]analyticsquery.SalesTarget, error) {
	return func(ctx context.Context, tenantID tenancy.ID, scope leadscope.Scope, from, to time.Time) (map[string]analyticsquery.SalesTarget, error) {
		view, err := targets.Handle(ctx, ordersquery.GetTargetsQuery{
			TenantID: tenantID, Scope: scope, From: from.Format("2006-01"), To: to.Format("2006-01"),
		})
		if err != nil {
			return nil, err
		}
		out := make(map[string]analyticsquery.SalesTarget, len(view.Nodes))
		for _, n := range view.Nodes {
			out[n.MembershipID] = analyticsquery.SalesTarget{Own: n.TargetPaise, Team: n.TeamTargetPaise}
		}
		return out, nil
	}
}
