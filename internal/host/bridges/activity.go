// activity.go — Analytics' read of Identity: the members of the reporting tree the activity targets
// are set for.
package bridges

import (
	"context"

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
			MembershipID: p.MembershipID.String(), Name: p.Name, Active: p.Active,
			ReportsTo: p.ReportsTo.String(), Rank: p.Rank,
		}
	}
	return out, nil
}
