// wire_tasks.go — the worker side of the Tasks module (Phase C.2, BRD §6.8).
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	tasksjobs "github.com/leadkart/leadkart-go/internal/tasks/app/jobs"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
	tasksservice "github.com/leadkart/leadkart-go/internal/tasks/service"
)

// wireTasks wires Tasks' subscribers and its overdue scan. Writes ride the shared common.outbox; the
// single Watermill Forwarder relays them. Tasks no longer makes lead follow-ups (CRM reminders own them, D3); it consumes CRM's lead_assigned
// event to move a lead's open work items and the Orders cheque events; handover is Tasks' part of the leaver
// hand-over, built by the hand-over wiring.
func wireTasks(deps hostDeps, workers *river.Workers, handover *taskssubscribers.MemberHandoverSubscriber) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	tasksRepo := tasksadapters.NewWorkItemRepository(pool, tx)
	tasksMarkOverdue := taskscommand.NewMarkOverdueHandler(tasksRepo, time.Now)

	// Tasks module river job (Phase C.2 — BRD §6.8): the overdue scan. Finished work items are kept.
	if err := river.AddWorkerSafely(workers, tasksjobs.NewOverdueScanWorker(tasksRepo, tasksMarkOverdue, logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register tasks overdue scan worker: %w", err)
	}
	return moduleWiring{
		handlers: tasksservice.NewEventHandlers(pool, tx, handover, logger),
		periodics: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(tasksjobs.OverdueScanInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return tasksjobs.OverdueScanJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
		},
	}, nil
}
