package service

import (
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
)

// NewEventHandlers wires what CRM does when an event arrives: the purchased-lead ingest, the callback
// reminders, the reminders' custody (ADR 0076 L4) and distribution. handover is CRM's part of the
// leaver hand-over (ADR 0077), built by the hand-over wiring.
func NewEventHandlers(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, n Neighbours, handover *subscribers.MemberHandoverSubscriber, logger *slog.Logger) []cqrs.EventHandler {
	crmLeads := adapters.NewCrmLeadRepository(pool, tx)
	crmReminders := adapters.NewReminderRepository(pool, tx)
	newCrmLeadID := func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }
	newCrmReminderID := func() reminder.ID { return reminder.ID(ids.NewV7().String()) }
	crmCreateReminder := command.NewCreateReminderHandler(crmLeads, crmReminders, tx, now, newCrmReminderID)
	crmHistory := adapters.NewAssignmentHistoryRepository(pool, tx)
	newCrmHistoryID := func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }
	crmIngest := subscribers.NewPurchasedLeadIngestor(
		command.NewIngestPurchasedLeadHandler(crmLeads, crmLeads, crmHistory, tx, n.Team, now, newCrmLeadID, newCrmHistoryID))
	crmImportCustomers := command.NewImportCustomersHandler(tx, crmLeads, crmLeads, n.HeldRows, adapters.NewOutboxEnqueuer(), now, newCrmLeadID, ids.NewV7).
		WithOwners(n.Owners, crmHistory, newCrmHistoryID)
	// Lane OW: an imported customer waiting on its owner is given to that member once the member is in the company
	// (or re-addressed: a staff email change fans out over the person's companies).
	crmOwnerRelink := subscribers.NewOwnerRelinkSubscriber(
		command.NewClaimOwnersHandler(tx, crmLeads, n.Owners, crmHistory, now, newCrmHistoryID, ids.NewV7).WithPersons(n.Owners))
	crmImportLeads := command.NewImportLeadsHandler(tx, crmLeads, crmLeads, n.HeldRows, adapters.NewOutboxEnqueuer(), now, newCrmLeadID, ids.NewV7).
		WithOwners(n.Owners, crmHistory, newCrmHistoryID)
	crmImportFollowUps := command.NewImportFollowUpsHandler(tx, adapters.NewCallLogRepository(pool, tx), crmLeads, crmLeads, n.HeldRows, adapters.NewOutboxEnqueuer(), now,
		func() calllog.ID { return calllog.ID(ids.NewV7().String()) }, ids.NewV7).WithMembers(n.Owners)
	crmHeldRowsReleased := subscribers.NewHeldRowsReleasedSubscriber(crmImportCustomers, logger).WithLeads(crmImportLeads).WithFollowUps(crmImportFollowUps)
	// A lead's imported row names its next step (a note, a follow-up date): the lead's note and one reminder follow the chunk event.
	crmImportedLeadSteps := subscribers.NewImportedLeadStepsSubscriber(command.NewApplyImportedLeadStepsHandler(
		crmLeads, adapters.NewLeadNoteRepository(pool, tx), crmCreateReminder, now, func() leadnote.ID { return leadnote.ID(ids.NewV7().String()) }))
	// Distribution rules (marketplace 2.11): a new lead with no assignee is routed by the company's rules, the pick assigns it, and an
	// assigned lead gets a first-call reminder when the company set the hours.
	crmDistribution := adapters.NewDistributionRepository(pool, tx)
	crmAssignLead := command.NewAssignLeadHandler(crmLeads, crmHistory, crmReminders, tx, n.Team, now, newCrmHistoryID)
	crmRouteLead := command.NewRouteLeadHandler(tx, crmDistribution, crmDistribution, crmDistribution, crmDistribution, adapters.NewOutboxEnqueuer(), now)
	crmRouteRegistered := subscribers.NewRouteRegisteredLeadsSubscriber(crmRouteLead)
	crmAssignRouted := subscribers.NewAssignRoutedLeadSubscriber(command.NewAssignRoutedLeadHandler(crmAssignLead, crmDistribution, crmRouteLead))
	crmFirstCall := subscribers.NewFirstCallReminderSubscriber(command.NewCreateFirstCallReminderHandler(
		crmDistribution, crmDistribution, crmDistribution, crmCreateReminder, command.FirstCallReminderID))
	crmCallback := subscribers.NewCallbackReminderCreator(crmCreateReminder)
	crmLeadProjection := subscribers.NewLeadProjectionSubscriber(adapters.NewLeadProjectionPG(pool, tx))
	// Losing a lead ends its follow-ups: each pending reminder is cancelled, one per transaction (fix wave I6).
	crmLostLeadReminders := subscribers.NewLeadLostSubscriber(command.NewCancelLostLeadRemindersHandler(crmReminders, now))
	// The owner of a lead on its pending reminders (the follow-ups worklist's read model, fix wave 2): re-projected on every owner change.
	// A merged lead's reminders follow it to the winner; a conversion undo waits for Orders to close the account.
	crmDepth := subscribers.NewLeadDepthSubscriber(command.NewLeadFollowUps(crmLeads, crmReminders, now), command.NewConversionUndo(crmLeads, now))
	crmImportedLicences := subscribers.NewImportedLicencesSubscriber(command.NewLeadLicences(crmLeads, adapters.NewLeadLicenceRepository(pool, tx), now))
	crmReminderLeadOwner := subscribers.NewReminderLeadOwnerSubscriber(adapters.NewReminderLeadOwnerPG(pool, tx))
	// ADR 0076 L4: a leaver's reminders are owned by their effective manager, on the row. The scan writes
	// it at creation, the membership events refresh it the moment a member leaves or returns, and the
	// hourly custody sweep repairs the rest. All three read the shared tree reader.
	reminderCustody := adapters.NewReminderCustodyPG(pool, tx)
	crmMembershipCustody := subscribers.NewMembershipCustodySubscriber(jobs.NewCustodyRefresher(reminderCustody, n.Team))

	return append(subscribers.LeadDepthHandlers(crmDepth, crmImportedLicences), append(append(subscribers.Handlers(crmIngest, crmCallback, crmMembershipCustody, handover), subscribers.HeldRowsReleasedHandlers(crmHeldRowsReleased)...),
		append(subscribers.OwnerRelinkHandlers(crmOwnerRelink), append(subscribers.LeadProjectionHandlers(crmLeadProjection),
			append(subscribers.LeadLostHandlers(crmLostLeadReminders), append(subscribers.ReminderLeadOwnerHandlers(crmReminderLeadOwner), append(subscribers.ImportedLeadStepsHandlers(crmImportedLeadSteps), subscribers.DistributionHandlers(crmRouteRegistered, crmAssignRouted, crmFirstCall)...)...)...)...)...)...)...)
}
