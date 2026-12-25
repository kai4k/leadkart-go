// wire_people.go — the worker side of the People module.
package main

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/host"
	peopleservice "github.com/leadkart/leadkart-go/internal/people/service"
)

func wirePeople(deps hostDeps) moduleWiring {
	application := peopleservice.NewApplication(deps.Pool, deps.Tx, peopleservice.Neighbours{
		Team:      deps.Tree,
		Directory: host.NewStaffDirectory(host.Deps{Pool: deps.Pool, Tx: deps.Tx}),
		Now:       time.Now,
	})
	return moduleWiring{handlers: peopleservice.NewEventHandlers(application)}
}
