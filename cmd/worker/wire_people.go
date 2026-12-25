// wire_people.go — the worker side of the People module.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	peopleadapters "github.com/leadkart/leadkart-go/internal/people/adapters"
	"github.com/leadkart/leadkart-go/internal/people/app"
	peoplejobs "github.com/leadkart/leadkart-go/internal/people/app/jobs"
	peopleservice "github.com/leadkart/leadkart-go/internal/people/service"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	tasksquery "github.com/leadkart/leadkart-go/internal/tasks/app/query"
)

// workerPeople is the People application as the worker's jobs and file builds read it.
func workerPeople(deps hostDeps) app.Application {
	staff := host.NewStaffDirectory(host.Deps{Pool: deps.Pool, Tx: deps.Tx})
	// The team page is not served here.
	tasksRepo := tasksadapters.NewWorkItemRepository(deps.Pool, deps.Tx)
	return peopleservice.NewApplication(deps.Pool, deps.Tx, peopleservice.Neighbours{
		Team:      deps.Tree,
		Directory: staff,
		Counts:    host.NewPeopleDayCounts(host.Deps{Pool: deps.Pool, Tx: deps.Tx}),
		Tasks: bridges.PeopleTaskCounts{
			Assigned: tasksquery.NewCountsByAssigneeHandler(tasksRepo),
			Review:   tasksquery.NewCountToReviewHandler(tasksRepo),
		},
		Now: time.Now,
	})
}

func wirePeople(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	staff := host.NewStaffDirectory(host.Deps{Pool: deps.Pool, Tx: deps.Tx})
	application := workerPeople(deps)
	// people: daily leave grant and carry forward.
	grants := peoplejobs.NewLeaveGrantWorker(peopleadapters.NewLeaveTypeRepository(deps.Pool, deps.Tx), staff, application.Commands.GrantLeave, deps.Log)
	if err := river.AddWorkerSafely(workers, grants); err != nil {
		return moduleWiring{}, fmt.Errorf("register people leave grant worker: %w", err)
	}
	// people: the daily report reminder.
	due := peoplejobs.NewReportDueWorker(peopleadapters.NewReportRepository(deps.Pool, deps.Tx), application.Commands.RemindReportsDue, deps.Log)
	if err := river.AddWorkerSafely(workers, due); err != nil {
		return moduleWiring{}, fmt.Errorf("register people report due worker: %w", err)
	}
	return moduleWiring{
		handlers:  peopleservice.NewEventHandlers(application),
		periodics: []*river.PeriodicJob{peoplejobs.LeaveGrantPeriodicJob(), peoplejobs.ReportDuePeriodicJob()},
	}, nil
}
