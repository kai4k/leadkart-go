package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

// maxPeopleApprovers bounds one request's notices.
const maxPeopleApprovers = 20

// PeopleApprovers binds Notifications' approvers of a People request to Identity's ranked holders.
type PeopleApprovers struct {
	Holders identityquery.RankedHoldersHandler
	People  identityquery.TargetPeopleHandler
}

var _ notificationscommand.PeopleApproverResolver = PeopleApprovers{}

// PeopleApprovers are the administrators and holders of the permission who outrank the requester (a lower number).
func (r PeopleApprovers) PeopleApprovers(ctx context.Context, tenantID tenancy.ID, perm string, requester memberid.ID) ([]memberid.ID, error) {
	people, err := r.People.Handle(ctx, identityquery.TargetPeopleQuery{TenantID: tenantID, IDs: []memberid.ID{requester}})
	if err != nil || len(people) == 0 {
		return nil, err
	}
	holders, err := r.Holders.Handle(ctx, identityquery.RankedHoldersQuery{
		TenantID: tenantID, Permissions: []string{permission.IdentityPermissions.Meta.TenantAdmin, perm},
	})
	if err != nil {
		return nil, err
	}
	var out []memberid.ID
	for _, h := range holders {
		if h.Rank < people[0].Rank && h.ID != requester && len(out) < maxPeopleApprovers {
			out = append(out, h.ID)
		}
	}
	return out, nil
}
