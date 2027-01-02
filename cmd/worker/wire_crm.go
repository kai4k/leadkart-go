// wire_crm.go — the worker side of the CRM module: the purchased-lead ingest, the callback reminders,
// the reminders' custody (ADR 0076 L4), the lead hand-over (ADR 0077) and the daily scans.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmjobs "github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	crmservice "github.com/leadkart/leadkart-go/internal/crm/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// wireCrm wires CRM's subscribers and jobs; handover is CRM's part of the leaver hand-over, built by
// the hand-over wiring.
func wireCrm(deps hostDeps, workers *river.Workers, handover *crmsubscribers.MemberHandoverSubscriber) (moduleWiring, error) {
	pool, tx, logger, reminderTree := deps.Pool, deps.Tx, deps.Log, deps.Tree
	crmLeads := crmadapters.NewCrmLeadRepository(pool, tx)
	crmReminders := crmadapters.NewReminderRepository(pool, tx)
	crmMatureScanner := crmadapters.NewMatureLeadScannerPG(pool, tx)
	crmCreateReminder := crmcommand.NewCreateReminderHandler(crmLeads, crmReminders, tx, time.Now,
		func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) })
	reminderCustody := crmadapters.NewReminderCustodyPG(pool, tx)

	// CRM mature-lead daily scan (BRD §4.7) — flags converted leads
	// with no reorder activity in the configured window.
	if err := river.AddWorkerSafely(workers, crmjobs.NewMatureLeadScanWorker(
		crmMatureScanner,
		bridges.NewCrmLastOrders(ordersquery.NewLastOrderDatesHandler(ordersadapters.NewLastOrderDatesReader(pool, tx))),
		crmCreateReminder, crmcommand.NewRepeatReminderHandler(crmReminders, time.Now),
		bridges.NewCompanyAlertRecipients(tx), logger, time.Now,
	).WithCustody(reminderTree)); err != nil {
		return moduleWiring{}, fmt.Errorf("register crm mature-lead scan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, crmjobs.NewReminderDueScanWorker(
		crmadapters.NewReminderDueScannerPG(pool, tx), crmReminders, logger, time.Now,
	)); err != nil {
		return moduleWiring{}, fmt.Errorf("register crm reminder due scan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, crmjobs.NewReminderCustodyWorker(
		reminderCustody, reminderTree, logger,
	)); err != nil {
		return moduleWiring{}, fmt.Errorf("register crm reminder custody worker: %w", err)
	}
	return moduleWiring{
		handlers: crmservice.NewEventHandlers(pool, tx, time.Now, crmservice.Neighbours{
			Team: reminderTree, Owners: bridges.NewOwnerDirectory(tx), HeldRows: deps.HeldRows,
		}, handover, logger),
		periodics: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(crmjobs.MatureLeadScanInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return crmjobs.MatureLeadScanJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(crmjobs.ReminderDueScanInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return crmjobs.ReminderDueScanJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(crmjobs.ReminderCustodyInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return crmjobs.ReminderCustodyJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: true},
			),
		},
	}, nil
}
