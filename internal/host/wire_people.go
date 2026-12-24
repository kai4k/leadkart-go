// wire_people.go — the composition root of the People module (roadmap P-1 to P-4).

package host

import (
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peopleservice "github.com/leadkart/leadkart-go/internal/people/service"
)

// WirePeople wires the People module over its real neighbours.
func WirePeople(deps Deps) peopleapp.Application {
	return peopleservice.NewApplication(deps.Pool, deps.Tx, peopleservice.Neighbours{
		Team: NewProductionHierarchyReader(deps.Tx),
		Now:  deps.Now,
	})
}
