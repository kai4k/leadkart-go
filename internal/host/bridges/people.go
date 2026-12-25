// people.go — People's read of the company's members and their ranks (Identity).
package bridges

import (
	"context"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// Staff answers attendance.Directory from Identity's member list and target-people ranks.
type Staff struct {
	Users  identityquery.ListUsersHandler
	People identityquery.TargetPeopleHandler
}

var _ attendance.Directory = Staff{}

// Members satisfies attendance.Directory.
//
// shortcut: reads every member of the company per register or correction read; keep a People replica
// of members when companies pass a few thousand.
func (s Staff) Members(ctx context.Context, tenantID tenancy.ID) ([]attendance.Member, error) {
	users, err := s.Users.Handle(ctx, identityquery.ListUsersQuery{TenantID: tenantID})
	if err != nil {
		return nil, err
	}
	out := make([]attendance.Member, len(users))
	for i, u := range users {
		out[i] = attendance.Member{
			ID: u.MembershipID, Name: strings.TrimSpace(u.FirstName + " " + u.LastName), Designation: u.Designation,
			Department: u.Department, Status: u.Status, ReportsTo: u.ReportsTo,
			JoinedAt: u.JoinedAt, LeftAt: u.LeftAt, JoinedOn: u.JoinedOn,
		}
	}
	return out, nil
}

// Ranks satisfies attendance.Directory.
func (s Staff) Ranks(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]int, error) {
	out := map[string]int{}
	if len(ids) == 0 {
		return out, nil
	}
	asked := make([]memberid.ID, len(ids))
	for i, id := range ids {
		asked[i] = memberid.ID(id)
	}
	got, err := s.People.Handle(ctx, identityquery.TargetPeopleQuery{TenantID: tenantID, IDs: asked})
	if err != nil {
		return nil, err
	}
	for _, p := range got {
		out[p.MembershipID.String()] = p.Rank
	}
	return out, nil
}
