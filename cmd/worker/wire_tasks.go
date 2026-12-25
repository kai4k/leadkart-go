// wire_tasks.go — the worker side of the Tasks module (Phase C.2, BRD §6.8).
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/host/bridges"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	tasksjobs "github.com/leadkart/leadkart-go/internal/tasks/app/jobs"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
	tasksservice "github.com/leadkart/leadkart-go/internal/tasks/service"
)

// wireTasks wires Tasks' subscribers and its periodic scans. Writes ride the shared common.outbox; the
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
	tasksRemind := taskscommand.NewMarkRemindedHandler(tasksRepo, time.Now)
	if err := river.AddWorkerSafely(workers, tasksjobs.NewDueSoonScanWorker(tasksRepo, tasksRemind, logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register tasks due soon scan worker: %w", err)
	}
	members := bridges.NewTaskMembers(deps.Tree)
	seriesRepo := tasksadapters.NewTaskSeriesRepository(pool, tx)
	occur := taskscommand.NewOccurSeriesHandler(taskscommand.SeriesDeps{
		Repo: seriesRepo, Members: members, Now: time.Now,
		Offsets: bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)},
	})
	if err := river.AddWorkerSafely(workers, tasksjobs.NewSeriesScanWorker(seriesRepo, occur, logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register tasks series scan worker: %w", err)
	}
	return moduleWiring{
		handlers: tasksservice.NewEventHandlers(pool, tx, handover, members, logger),
		periodics: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(tasksjobs.OverdueScanInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return tasksjobs.OverdueScanJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(tasksjobs.DueSoonScanInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return tasksjobs.DueSoonScanJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(tasksjobs.SeriesScanInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return tasksjobs.SeriesScanJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
		},
	}, nil
}
