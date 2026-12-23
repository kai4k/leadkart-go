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
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
)

// wireCrm wires CRM's subscribers and jobs; handover is CRM's part of the leaver hand-over, built by
// the hand-over wiring.
func wireCrm(deps hostDeps, workers *river.Workers, handover *crmsubscribers.MemberHandoverSubscriber) (moduleWiring, error) {
	pool, tx, logger, reminderTree := deps.Pool, deps.Tx, deps.Log, deps.Tree
	crmLeads := crmadapters.NewCrmLeadRepository(pool, tx)
	crmReminders := crmadapters.NewReminderRepository(pool, tx)
	crmMatureScanner := crmadapters.NewMatureLeadScannerPG(pool, tx)
	newCrmLeadID := func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }
	newCrmReminderID := func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) }
	crmCreateReminder := crmcommand.NewCreateReminderHandler(crmLeads, crmReminders, tx, time.Now, newCrmReminderID)
	crmHistory := crmadapters.NewAssignmentHistoryRepository(pool, tx)
	newCrmHistoryID := func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }
	crmIngest := crmsubscribers.NewPurchasedLeadIngestor(
		crmcommand.NewIngestPurchasedLeadHandler(crmLeads, crmLeads, crmHistory, tx, reminderTree, time.Now, newCrmLeadID, newCrmHistoryID))
	ownerDirectory := bridges.NewOwnerDirectory(tx)
	crmImportCustomers := crmcommand.NewImportCustomersHandler(tx, crmLeads, crmLeads, deps.HeldRows, crmadapters.NewOutboxEnqueuer(), time.Now, newCrmLeadID, ids.NewV7).
		WithOwners(ownerDirectory, crmHistory, newCrmHistoryID)
	// Lane OW: an imported customer waiting on its owner is given to that member once the member is in the company
	// (or re-addressed: a staff email change fans out over the person's companies).
	crmOwnerRelink := crmsubscribers.NewOwnerRelinkSubscriber(
		crmcommand.NewClaimOwnersHandler(tx, crmLeads, ownerDirectory, crmHistory, time.Now, newCrmHistoryID, ids.NewV7).WithPersons(ownerDirectory))
	crmImportLeads := crmcommand.NewImportLeadsHandler(tx, crmLeads, crmLeads, deps.HeldRows, crmadapters.NewOutboxEnqueuer(), time.Now, newCrmLeadID, ids.NewV7).
		WithOwners(ownerDirectory, crmHistory, newCrmHistoryID)
	crmImportFollowUps := crmcommand.NewImportFollowUpsHandler(tx, crmadapters.NewCallLogRepository(pool, tx), crmLeads, crmLeads, deps.HeldRows, crmadapters.NewOutboxEnqueuer(), time.Now,
		func() calllog.ID { return calllog.ID(ids.NewV7().String()) }, ids.NewV7).WithMembers(ownerDirectory)
	crmHeldRowsReleased := crmsubscribers.NewHeldRowsReleasedSubscriber(crmImportCustomers, logger).WithLeads(crmImportLeads).WithFollowUps(crmImportFollowUps)
	// A lead's imported row names its next step (a note, a follow-up date): the lead's note and one reminder follow the chunk event.
	crmImportedLeadSteps := crmsubscribers.NewImportedLeadStepsSubscriber(crmcommand.NewApplyImportedLeadStepsHandler(
		crmLeads, crmadapters.NewLeadNoteRepository(pool, tx), crmCreateReminder, time.Now, func() leadnote.ID { return leadnote.ID(ids.NewV7().String()) }))
	// Distribution rules (marketplace 2.11): a new lead with no assignee is routed by the company's rules, the pick assigns it, and an
	// assigned lead gets a first-call reminder when the company set the hours.
	crmDistribution := crmadapters.NewDistributionRepository(pool, tx)
	crmAssignLead := crmcommand.NewAssignLeadHandler(crmLeads, crmHistory, crmReminders, tx, reminderTree, time.Now, newCrmHistoryID)
	crmRouteRegistered := crmsubscribers.NewRouteRegisteredLeadsSubscriber(crmcommand.NewRouteLeadHandler(
		tx, crmDistribution, crmDistribution, crmDistribution, crmDistribution, crmadapters.NewOutboxEnqueuer(), time.Now))
	crmAssignRouted := crmsubscribers.NewAssignRoutedLeadSubscriber(crmcommand.NewAssignRoutedLeadHandler(crmAssignLead, crmDistribution))
	crmFirstCall := crmsubscribers.NewFirstCallReminderSubscriber(crmcommand.NewCreateFirstCallReminderHandler(
		crmDistribution, crmDistribution, crmDistribution, crmCreateReminder, crmcommand.FirstCallReminderID))
	crmCallback := crmsubscribers.NewCallbackReminderCreator(crmCreateReminder)
	crmLeadProjection := crmsubscribers.NewLeadProjectionSubscriber(crmadapters.NewLeadProjectionPG(pool, tx))
	// Losing a lead ends its follow-ups: each pending reminder is cancelled, one per transaction (fix wave I6).
	crmLostLeadReminders := crmsubscribers.NewLeadLostSubscriber(crmcommand.NewCancelLostLeadRemindersHandler(crmReminders, time.Now))
	// The owner of a lead on its pending reminders (the follow-ups worklist's read model, fix wave 2): re-projected on every owner change.
	crmReminderLeadOwner := crmsubscribers.NewReminderLeadOwnerSubscriber(crmadapters.NewReminderLeadOwnerPG(pool, tx))
	// ADR 0076 L4: a leaver's reminders are owned by their effective manager, on the row. The scan writes
	// it at creation, the membership events refresh it the moment a member leaves or returns, and the
	// hourly custody sweep repairs the rest. All three read the shared tree reader.
	reminderCustody := crmadapters.NewReminderCustodyPG(pool, tx)
	crmMembershipCustody := crmsubscribers.NewMembershipCustodySubscriber(crmjobs.NewCustodyRefresher(reminderCustody, reminderTree))

	// CRM mature-lead daily scan (BRD §4.7) — flags converted leads
	// with no reorder activity in the configured window.
	if err := river.AddWorkerSafely(workers, crmjobs.NewMatureLeadScanWorker(
		crmMatureScanner, crmCreateReminder, logger, time.Now,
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
		handlers: append(append(crmsubscribers.Handlers(crmIngest, crmCallback, crmMembershipCustody, handover), crmsubscribers.HeldRowsReleasedHandlers(crmHeldRowsReleased)...),
			append(crmsubscribers.OwnerRelinkHandlers(crmOwnerRelink), append(crmsubscribers.LeadProjectionHandlers(crmLeadProjection),
				append(crmsubscribers.LeadLostHandlers(crmLostLeadReminders), append(crmsubscribers.ReminderLeadOwnerHandlers(crmReminderLeadOwner), append(crmsubscribers.ImportedLeadStepsHandlers(crmImportedLeadSteps), crmsubscribers.DistributionHandlers(crmRouteRegistered, crmAssignRouted, crmFirstCall)...)...)...)...)...)...),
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
