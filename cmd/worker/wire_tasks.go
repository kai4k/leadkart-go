// wire_tasks.go — the worker side of the Tasks module (Phase C.2, BRD §6.8).
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	tasksjobs "github.com/leadkart/leadkart-go/internal/tasks/app/jobs"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
)

// wireTasks wires Tasks' subscribers and its overdue scan. Writes ride the shared common.outbox; the
// single Watermill Forwarder relays them. Tasks consumes CRM's call_logged + lead_converted events
// for follow-up auto-creation and source auto-completion; handover is Tasks' part of the leaver
// hand-over, built by the hand-over wiring.
func wireTasks(deps hostDeps, workers *river.Workers, handover *taskssubscribers.MemberHandoverSubscriber) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	tasksRepo := tasksadapters.NewWorkItemRepository(pool, tx)
	newWorkItemID := func() workitem.ID { return workitem.ID(ids.NewV7().String()) }
	tasksAutoCreateFromCallLog := taskscommand.NewAutoCreateFromCallLogHandler(tasksRepo, time.Now, newWorkItemID)
	tasksAutoCreateFollowUp := taskscommand.NewAutoCreateFollowUpHandler(tasksRepo, time.Now, newWorkItemID)
	tasksAutoComplete := taskscommand.NewAutoCompleteBySourceHandler(tasksRepo, time.Now)
	tasksMarkOverdue := taskscommand.NewMarkOverdueHandler(tasksRepo, time.Now)
	tasksCallLoggedSub := taskssubscribers.NewCallLoggedSubscriber(tasksAutoCreateFromCallLog, tasksAutoComplete, logger)
	tasksLeadConvertedSub := taskssubscribers.NewLeadConvertedSubscriber(tasksAutoCreateFollowUp, logger, time.Now)
	// ADR 0076 W7: a reassigned lead's open tasks move with it (crm.lead_assigned.v1).
	tasksLeadAssignedSub := taskssubscribers.NewLeadAssignedSubscriber(taskscommand.NewMoveLeadWorkItemsHandler(tasksRepo, tasksadapters.NewLeadOwnershipPG(pool, tx), time.Now), logger)
	// A Section 138 bounce asks the member who recorded it for the demand notice; a served notice
	// opens the payment window (orders.cheque_bounced.v1, orders.cheque_notice_sent.v1).
	tasksChequeSub := taskssubscribers.NewChequeSubscriber(taskscommand.NewAutoCreateChequeFollowUpHandler(tasksRepo, time.Now, newWorkItemID), tasksAutoComplete, logger)

	// Tasks module river job (Phase C.2 — BRD §6.8): the overdue scan. Finished work items are kept.
	if err := river.AddWorkerSafely(workers, tasksjobs.NewOverdueScanWorker(tasksRepo, tasksMarkOverdue, logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register tasks overdue scan worker: %w", err)
	}
	handlers := taskssubscribers.Handlers(tasksCallLoggedSub, tasksLeadConvertedSub, tasksLeadAssignedSub, handover)
	handlers = append(handlers, taskssubscribers.ChequeHandlers(tasksChequeSub)...)
	return moduleWiring{
		handlers: handlers,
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
