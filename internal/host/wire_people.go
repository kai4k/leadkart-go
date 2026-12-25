// wire_people.go — the composition root of the People module (roadmap P-1 to P-4).

package host

import (
	analyticsadapters "github.com/leadkart/leadkart-go/internal/analytics/adapters"
	analyticsquery "github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peopleservice "github.com/leadkart/leadkart-go/internal/people/service"
)

// WirePeople wires the People module over its real neighbours.
func WirePeople(deps Deps) peopleapp.Application {
	tasks := WireTasks(deps)
	return peopleservice.NewApplication(deps.Pool, deps.Tx, peopleservice.Neighbours{
		Team:      NewProductionHierarchyReader(deps.Tx),
		Directory: NewStaffDirectory(deps),
		Counts:    NewPeopleDayCounts(deps),
		Tasks:     bridges.PeopleTaskCounts{Assigned: tasks.Queries.CountsByAssignee, Review: tasks.Queries.CountToReview},
		Now:       deps.Now,
	})
}

// NewPeopleDayCounts is People's read of Analytics' activity figures.
func NewPeopleDayCounts(deps Deps) bridges.PeopleDayCounts {
	return bridges.PeopleDayCounts{Totals: analyticsquery.NewMemberDayTotalsHandler(
		analyticsadapters.NewFactStore(deps.Pool, deps.Tx), commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)}
}

// NewStaffDirectory is People's read of Identity's members and ranks.
func NewStaffDirectory(deps Deps) bridges.Staff {
	return bridges.Staff{
		Users:  identityquery.NewListUsersHandler(identityadapters.NewMembershipRepository(deps.Pool, deps.Tx), identityadapters.NewPersonRepository(deps.Pool, deps.Tx)),
		People: identityquery.NewTargetPeopleHandler(identityadapters.NewMemberRolesPG(deps.Pool, deps.Tx)),
	}
}
