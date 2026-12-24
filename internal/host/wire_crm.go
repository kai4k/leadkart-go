// wire_crm.go — the composition root of the CRM module (ADR 0060).

package host

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// ----- CRM wiring ------------------------------------------------------------

// WireCrm wires the CRM module per ADR 0060. Reuses the same
// pgxpool + transactor as Identity / Platform — single DB,
// schema-per-module per ADR 0001.
func WireCrm(deps Deps) crmapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now

	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	calls := crmadapters.NewCallLogRepository(pool, tx)
	notes := crmadapters.NewLeadNoteRepository(pool, tx)
	history := crmadapters.NewAssignmentHistoryRepository(pool, tx)
	reminders := crmadapters.NewReminderRepository(pool, tx)
	leadDirectory := crmadapters.NewLeadDirectory(pool, tx)

	newCrmLeadID := func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }
	newCallLogID := func() calllog.ID { return calllog.ID(ids.NewV7().String()) }
	newLeadNoteID := func() leadnote.ID { return leadnote.ID(ids.NewV7().String()) }
	newHistoryID := func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }
	newReminderID := func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) }
	newBatchID := func() string { return ids.NewV7().String() }

	reads := crmadapters.NewLeadReads(pool, tx)
	tree := NewProductionHierarchyReader(tx)
	assignLead := crmcommand.NewAssignLeadHandler(leads, history, reminders, tx, tree, now, newHistoryID)
	importCustomers := crmcommand.NewImportCustomersHandler(tx, leads, leads, deps.HeldRows, crmadapters.NewOutboxEnqueuer(), now, newCrmLeadID, ids.NewV7).
		WithOwners(bridges.NewOwnerDirectory(tx), history, newHistoryID)
	importLeads := crmcommand.NewImportLeadsHandler(tx, leads, leads, deps.HeldRows, crmadapters.NewOutboxEnqueuer(), now, newCrmLeadID, ids.NewV7).
		WithOwners(bridges.NewOwnerDirectory(tx), history, newHistoryID)
	importFollowUps := crmcommand.NewImportFollowUpsHandler(tx, calls, leads, leads, deps.HeldRows, crmadapters.NewOutboxEnqueuer(), now,
		func() calllog.ID { return calllog.ID(ids.NewV7().String()) }, ids.NewV7).WithMembers(bridges.NewOwnerDirectory(tx))
	distributionRules := crmadapters.NewDistributionRepository(pool, tx)
	return crmapp.Application{
		// the team tier of the lead scope walks the reporting tree (ADR 0075, 0076); the same
		// reader names who has left and who stands in for them
		LeadTeam:  tree,
		Directory: tree,
		Holdings:  crmadapters.NewHoldingsReader(pool, tx),
		Commands: crmapp.Commands{
			IngestPurchasedLead:   crmcommand.NewIngestPurchasedLeadHandler(leads, leads, history, tx, tree, now, newCrmLeadID, newHistoryID),
			CreateLead:            crmcommand.NewCreateLeadHandler(leads, leads, history, tx, tree, now, newCrmLeadID, newHistoryID),
			UpdateLeadProfile:     crmcommand.NewUpdateLeadProfileHandler(leads, leads, tx, now),
			AssignLead:            assignLead,
			BulkAssignLeads:       crmcommand.NewBulkAssignLeadsHandler(assignLead, leads, tx, func() string { return ids.NewV7().String() }),
			BulkChangeStage:       crmcommand.NewBulkChangeStageHandler(crmcommand.NewChangeLeadStageHandler(leads, now), crmcommand.NewLoseLeadHandler(leads, now), crmcommand.NewConvertLeadHandler(leads, now), newBatchID),
			BulkChangeTemperature: crmcommand.NewBulkChangeTemperatureHandler(crmcommand.NewChangeLeadTemperatureHandler(leads, now), newBatchID),
			BulkAddReminders:      crmcommand.NewBulkAddReminderHandler(crmcommand.NewCreateReminderHandler(leads, reminders, tx, now, newReminderID)),
			ChangeLeadStage:       crmcommand.NewChangeLeadStageHandler(leads, now),
			ChangeLeadTemperature: crmcommand.NewChangeLeadTemperatureHandler(leads, now),
			LogCall:               crmcommand.NewLogCallHandler(leads, calls, tx, now, newCallLogID),
			AddLeadNote:           crmcommand.NewAddLeadNoteHandler(leads, notes, now, newLeadNoteID),
			ConvertLead:           crmcommand.NewConvertLeadHandler(leads, now),
			LoseLead:              crmcommand.NewLoseLeadHandler(leads, now),
			ReopenLead:            crmcommand.NewReopenLeadHandler(leads, now),
			CreateReminder:        crmcommand.NewCreateReminderHandler(leads, reminders, tx, now, newReminderID),
			MarkReminderSent:      crmcommand.NewMarkReminderSentHandler(reminders, leads, now),
			CancelReminder:        crmcommand.NewCancelReminderHandler(reminders, leads, now),
			RescheduleReminder:    crmcommand.NewRescheduleReminderHandler(reminders, leads, now),
			ImportCustomers:       &importCustomers,
			ImportLeads:           &importLeads,
			ImportFollowUps:       &importFollowUps,
			SetDistributionRules:  crmcommand.NewSetDistributionRulesHandler(distributionRules, tree, now),
		},
		Queries: crmapp.Queries{
			GetLead:       crmquery.NewGetLeadHandler(leads),
			ListLeads:     crmquery.NewListLeadsHandler(leads, tree, bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)}, now),
			ListFollowUps: crmquery.NewListFollowUpsHandler(reminders, leadDirectory, leadDirectory, tree, bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)}, now),
			GetFollowUp:   crmquery.NewGetFollowUpHandler(reminders, reads, leadDirectory),

			ListAssignmentHistory: crmquery.NewListAssignmentHistoryHandler(history),
			ListCallLogs:          crmquery.NewListCallLogsHandler(calls),
			ListLeadHistory: crmquery.NewListLeadHistoryHandler(bridges.LeadHistory{Feed: identityquery.NewListAuditEventsByTenantHandler(
				identityadapters.NewAuditReaderPG(pool, tx), identityquery.WithActors(identityadapters.NewActorDirectoryPG(pool, tx)))}),
			ListLeadNotes: crmquery.NewListLeadNotesHandler(notes),

			ListReminderAssignments: crmquery.NewListReminderAssignmentsHandler(crmadapters.NewReminderAssignmentHistoryPG(pool, tx)),
			ListClosedLeadReminders: crmquery.NewListClosedLeadRemindersHandler(reminders),

			LeadOwner:            crmquery.NewLeadOwnerHandler(reads),
			LeadParty:            crmquery.NewLeadPartyHandler(reads),
			LeadAssignments:      crmquery.NewLeadAssignmentsHandler(reads),
			CustomersByKey:       crmquery.NewCustomersByKeyHandler(reads),
			LeadOwnersAmong:      crmquery.NewLeadOwnersAmongHandler(crmadapters.NewLeadOwners(pool, tx)),
			GetDistributionRules: crmquery.NewGetDistributionRulesHandler(distributionRules),
		},
	}
}
