// wire_people.go — the worker side of the People module.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/host"
	peopleadapters "github.com/leadkart/leadkart-go/internal/people/adapters"
	peoplejobs "github.com/leadkart/leadkart-go/internal/people/app/jobs"
	peopleservice "github.com/leadkart/leadkart-go/internal/people/service"
)

func wirePeople(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	staff := host.NewStaffDirectory(host.Deps{Pool: deps.Pool, Tx: deps.Tx})
	application := peopleservice.NewApplication(deps.Pool, deps.Tx, peopleservice.Neighbours{
		Team:      deps.Tree,
		Directory: staff,
		Now:       time.Now,
	})
	// people: daily leave grant and carry forward.
	grants := peoplejobs.NewLeaveGrantWorker(peopleadapters.NewLeaveTypeRepository(deps.Pool, deps.Tx), staff, application.Commands.GrantLeave, deps.Log)
	if err := river.AddWorkerSafely(workers, grants); err != nil {
		return moduleWiring{}, fmt.Errorf("register people leave grant worker: %w", err)
	}
	return moduleWiring{
		handlers:  peopleservice.NewEventHandlers(application),
		periodics: []*river.PeriodicJob{peoplejobs.LeaveGrantPeriodicJob()},
	}, nil
}
