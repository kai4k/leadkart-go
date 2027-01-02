// Package service builds the CRM module: what the hosts run and what the component tests drive
// (ADR 0062). The host passes the neighbours' bridges, a test passes fakes.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// Team is the reporting tree as CRM reads it (ADR 0075, 0076): the team tier of the lead scope, who
// has left, who stands in for them and who may be assigned.
type Team interface {
	command.TeamReader
	app.MemberDirectory
	jobs.RefreshDirectory
}

// Owners finds the members an imported row or a new member's contact details name.
type Owners interface {
	command.OwnerDirectory
	command.PersonMembershipReader
}

// Neighbours is what CRM asks of the other modules.
type Neighbours struct {
	Team        Team
	Owners      Owners
	HeldRows    command.HeldRowReader
	BusinessDay query.BusinessDayReader
	History     query.LeadHistoryReader
	Members     query.MemberNameReader
}

// NewApplication wires the CRM application over one pool and its transactor (ADR 0060).
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, n Neighbours) app.Application {
	leads := adapters.NewCrmLeadRepository(pool, tx)
	calls := adapters.NewCallLogRepository(pool, tx)
	notes := adapters.NewLeadNoteRepository(pool, tx)
	history := adapters.NewAssignmentHistoryRepository(pool, tx)
	reminders := adapters.NewReminderRepository(pool, tx)
	leadDirectory := adapters.NewLeadDirectory(pool, tx)

	newCrmLeadID := func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }
	newCallLogID := func() calllog.ID { return calllog.ID(ids.NewV7().String()) }
	newLeadNoteID := func() leadnote.ID { return leadnote.ID(ids.NewV7().String()) }
	newHistoryID := func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }
	newReminderID := func() reminder.ID { return reminder.ID(ids.NewV7().String()) }
	newBatchID := func() string { return ids.NewV7().String() }

	reads := adapters.NewLeadReads(pool, tx)
	contacts := adapters.NewLeadContactRepository(pool, tx)
	licences := adapters.NewLeadLicenceRepository(pool, tx)
	assignLead := command.NewAssignLeadHandler(leads, history, reminders, tx, n.Team, now, newHistoryID)
	importCustomers := command.NewImportCustomersHandler(tx, leads, leads, n.HeldRows, adapters.NewOutboxEnqueuer(), now, newCrmLeadID, ids.NewV7).
		WithOwners(n.Owners, history, newHistoryID)
	importLeads := command.NewImportLeadsHandler(tx, leads, leads, n.HeldRows, adapters.NewOutboxEnqueuer(), now, newCrmLeadID, ids.NewV7).
		WithOwners(n.Owners, history, newHistoryID)
	importFollowUps := command.NewImportFollowUpsHandler(tx, calls, leads, leads, n.HeldRows, adapters.NewOutboxEnqueuer(), now,
		func() calllog.ID { return calllog.ID(ids.NewV7().String()) }, ids.NewV7).WithMembers(n.Owners)
	distributionRules := adapters.NewDistributionRepository(pool, tx)
	leadSettings := adapters.NewLeadSettingsRepository(pool, tx)
	enquiries := adapters.NewWebEnquiryRepository(pool, tx)
	campaigns := adapters.NewCampaignRepository(pool, tx)
	newStringID := func() string { return ids.NewV7().String() }
	return app.Application{
		// the team tier of the lead scope walks the reporting n.Team (ADR 0075, 0076); the same
		// reader names who has left and who stands in for them
		LeadTeam:  n.Team,
		Directory: n.Team,
		Holdings:  adapters.NewHoldingsReader(pool, tx),
		Commands: app.Commands{
			IngestPurchasedLead:   command.NewIngestPurchasedLeadHandler(leads, leads, history, tx, n.Team, now, newCrmLeadID, newHistoryID),
			CreateLead:            command.NewCreateLeadHandler(leads, leads, history, leadSettings, tx, n.Team, now, newCrmLeadID, newHistoryID),
			UpdateLeadProfile:     command.NewUpdateLeadProfileHandler(leads, leads, leadSettings, tx, now),
			SaveLeadSettings:      command.NewSaveLeadSettingsHandler(leadSettings, newStringID, now),
			SubmitWebEnquiry:      command.NewSubmitWebEnquiryHandler(leadSettings, leads, leads, enquiries, tx, now, newCrmLeadID, newStringID),
			CreateCampaign:        command.NewCreateCampaignHandler(campaigns, now, func() campaign.ID { return campaign.ID(newStringID()) }),
			AddCampaignLeads:      command.NewAddCampaignLeadsHandler(campaigns, tx, now),
			CloseCampaign:         command.NewCloseCampaignHandler(campaigns, now),
			AssignLead:            assignLead,
			BulkAssignLeads:       command.NewBulkAssignLeadsHandler(assignLead, leads, tx, func() string { return ids.NewV7().String() }),
			BulkChangeStage:       command.NewBulkChangeStageHandler(command.NewChangeLeadStageHandler(leads, now), command.NewLoseLeadHandler(leads, now), command.NewConvertLeadHandler(leads, now), newBatchID),
			BulkChangeTemperature: command.NewBulkChangeTemperatureHandler(command.NewChangeLeadTemperatureHandler(leads, now), newBatchID),
			BulkAddReminders:      command.NewBulkAddReminderHandler(command.NewCreateReminderHandler(leads, reminders, tx, now, newReminderID)),
			ChangeLeadStage:       command.NewChangeLeadStageHandler(leads, now),
			ChangeLeadTemperature: command.NewChangeLeadTemperatureHandler(leads, now),
			LogCall:               command.NewLogCallHandler(leads, calls, tx, now, newCallLogID),
			AddLeadNote:           command.NewAddLeadNoteHandler(leads, notes, now, newLeadNoteID),
			ConvertLead:           command.NewConvertLeadHandler(leads, now),
			LoseLead:              command.NewLoseLeadHandler(leads, now),
			ReopenLead:            command.NewReopenLeadHandler(leads, now),
			LeadContacts:          command.NewLeadContacts(leads, contacts, now, func() contactperson.ID { return contactperson.ID(ids.NewV7().String()) }),
			LeadLicences:          command.NewLeadLicences(leads, licences, now),
			MergeLeads:            command.NewMergeLeadsHandler(leads, leads, tx, now),
			ConversionUndo:        command.NewConversionUndo(leads, now),
			CreateReminder:        command.NewCreateReminderHandler(leads, reminders, tx, now, newReminderID),
			MarkReminderSent:      command.NewMarkReminderSentHandler(reminders, leads, now),
			CancelReminder:        command.NewCancelReminderHandler(reminders, leads, now),
			RescheduleReminder:    command.NewRescheduleReminderHandler(reminders, leads, now),
			ImportCustomers:       &importCustomers,
			ImportLeads:           &importLeads,
			ImportFollowUps:       &importFollowUps,
			SetDistributionRules:  command.NewSetDistributionRulesHandler(distributionRules, n.Team, now),
		},
		Queries: app.Queries{
			GetLead:       query.NewGetLeadHandler(leads),
			LeadDepth:     query.NewLeadDepthReader(leads, contacts, licences, leads),
			ListLeads:     query.NewListLeadsHandler(leads, n.Team, n.BusinessDay, now),
			Reports:       query.NewReports(adapters.NewReportReader(pool, tx), n.Members, n.BusinessDay),
			ListFollowUps: query.NewListFollowUpsHandler(reminders, leadDirectory, leadDirectory, n.Team, n.BusinessDay, now),
			GetFollowUp:   query.NewGetFollowUpHandler(reminders, reads, leadDirectory),

			ListAssignmentHistory: query.NewListAssignmentHistoryHandler(history),
			ListCallLogs:          query.NewListCallLogsHandler(calls),
			ListLeadHistory:       query.NewListLeadHistoryHandler(n.History, leads),
			ListLeadNotes:         query.NewListLeadNotesHandler(notes),

			ListReminderAssignments: query.NewListReminderAssignmentsHandler(adapters.NewReminderAssignmentHistoryPG(pool, tx)),
			ListClosedLeadReminders: query.NewListClosedLeadRemindersHandler(reminders),

			LeadOwner:            query.NewLeadOwnerHandler(reads),
			LeadParty:            query.NewLeadPartyHandler(reads),
			LeadAssignments:      query.NewLeadAssignmentsHandler(reads),
			CustomersByKey:       query.NewCustomersByKeyHandler(reads),
			LeadOwnersAmong:      query.NewLeadOwnersAmongHandler(adapters.NewLeadOwners(pool, tx)),
			GetDistributionRules: query.NewGetDistributionRulesHandler(distributionRules),
			GetLeadSettings:      query.NewGetLeadSettingsHandler(leadSettings),
			GetWebForm:           query.NewGetWebFormHandler(leadSettings),
			ListWebEnquiries:     query.NewListWebEnquiriesHandler(enquiries),
			Campaigns:            query.NewCampaigns(campaigns, campaigns),
		},
	}
}
