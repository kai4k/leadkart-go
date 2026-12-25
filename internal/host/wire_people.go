// wire_people.go — the composition root of the People module (roadmap P-1 to P-4).

package host

import (
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peopleservice "github.com/leadkart/leadkart-go/internal/people/service"
)

// WirePeople wires the People module over its real neighbours.
func WirePeople(deps Deps) peopleapp.Application {
	return peopleservice.NewApplication(deps.Pool, deps.Tx, peopleservice.Neighbours{
		Team:      NewProductionHierarchyReader(deps.Tx),
		Directory: NewStaffDirectory(deps),
		Now:       deps.Now,
	})
}

// NewStaffDirectory is People's read of Identity's members and ranks.
func NewStaffDirectory(deps Deps) bridges.Staff {
	return bridges.Staff{
		Users:  identityquery.NewListUsersHandler(identityadapters.NewMembershipRepository(deps.Pool, deps.Tx), identityadapters.NewPersonRepository(deps.Pool, deps.Tx)),
		People: identityquery.NewTargetPeopleHandler(identityadapters.NewMemberRolesPG(deps.Pool, deps.Tx)),
	}
}
