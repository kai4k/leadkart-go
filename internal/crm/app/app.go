// Package app holds the CRM Application facade.
//
// Per TDL Wild Workouts canonical layout: an Application{Commands,
// Queries} struct aggregates concrete handler structs as fields. HTTP +
// future gRPC + future CLI ports call `app.Commands.X.Handle(...)` /
// `app.Queries.Y.Handle(...)` directly — no service interface, no
// mediator.
//
// Composition root (cmd/api/main.go) builds the Application by wiring
// concrete adapters into each handler's constructor + assembling the
// facade. Tests typically construct a partial Application with fakes
// for the handlers under test.
package app

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// Application is the CRM facade. Every external port (HTTP, future
// gRPC, event subscribers) takes an Application and dispatches directly
// into its handler fields.
type Application struct {
	// LeadTeam answers who reports to a member, for the team tier of the lead scope
	// (crm.leads.read_team, ADR 0075). Bound at the composition root; nil is fine
	// where no caller can hold the team permission.
	LeadTeam command.TeamReader
	// Directory answers who has left the company and who stands in for a member (ADR 0076 H5): the
	// handover queue and the reminders of a leaver. Bound at the composition root.
	Directory MemberDirectory
	// Holdings counts what one member holds, for the handover summary.
	Holdings crmlead.HoldingsReader
	Commands Commands
	Queries  Queries
}

// MemberDirectory is the part of the reporting tree CRM needs beyond the scope: the members who
// have left (their leads are the handover queue; an inactive member keeps theirs, ADR 0079) and
// the effective manager of a member, the nearest active member above them, who stands in for a leaver until their records are
// reassigned.
type MemberDirectory interface {
	LeftMemberIDs(ctx context.Context, tenantID tenancy.ID) ([]string, error)
	EffectiveManager(ctx context.Context, tenantID tenancy.ID, memberID string) (string, error)
	// IsCurrentMember is a point lookup: whether memberID is still with the company, Active or
	// Inactive (false for a member who left and for an id that is not a member here). The assignee check of an
	// all-scope caller uses it instead of walking the target's subtree.
	IsCurrentMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error)
}

// Commands aggregates all CRM command handlers. One field per use case.
// New use cases extend this struct, never reach into a shared service
// abstraction.
type Commands struct {
	IngestPurchasedLead   command.IngestPurchasedLeadHandler
	CreateLead            command.CreateLeadHandler
	UpdateLeadProfile     command.UpdateLeadProfileHandler
	AssignLead            command.AssignLeadHandler
	BulkAssignLeads       command.BulkAssignLeadsHandler
	BulkChangeStage       command.BulkChangeStageHandler
	BulkChangeTemperature command.BulkChangeTemperatureHandler
	BulkAddReminders      command.BulkAddReminderHandler
	ChangeLeadStage       command.ChangeLeadStageHandler
	ChangeLeadTemperature command.ChangeLeadTemperatureHandler
	LogCall               command.LogCallHandler
	AddLeadNote           command.AddLeadNoteHandler
	ConvertLead           command.ConvertLeadHandler
	LoseLead              command.LoseLeadHandler
	ReopenLead            command.ReopenLeadHandler
	LeadContacts          command.LeadContacts
	LeadLicences          command.LeadLicences
	MergeLeads            command.MergeLeadsHandler
	ConversionUndo        command.ConversionUndo
	CreateReminder        command.CreateReminderHandler
	MarkReminderSent      command.MarkReminderSentHandler
	CancelReminder        command.CancelReminderHandler
	RescheduleReminder    command.RescheduleReminderHandler
	// SetDistributionRules, RouteLead, AssignRoutedLead and CreateFirstCallReminder are the company's distribution rules (marketplace 2.11).
	SetDistributionRules    command.SetDistributionRulesHandler
	RouteLead               command.RouteLeadHandler
	AssignRoutedLead        command.AssignRoutedLeadHandler
	CreateFirstCallReminder command.CreateFirstCallReminderHandler
	// The lead settings, the public enquiry form and campaigns (PBI-74).
	SaveLeadSettings command.SaveLeadSettingsHandler
	SubmitWebEnquiry command.SubmitWebEnquiryHandler
	CreateCampaign   command.CreateCampaignHandler
	AddCampaignLeads command.AddCampaignLeadsHandler
	CloseCampaign    command.CloseCampaignHandler
	// ImportCustomers is the customers kind of the workbook importer (D5); nil until the composition root wires it,
	// and an unwired CRM serves no such route.
	ImportCustomers *command.ImportCustomersHandler
	// ImportLeads is the leads kind of the importer; nil until the composition root wires it.
	ImportLeads *command.ImportLeadsHandler
	// ImportFollowUps is the lead_follow_ups kind of the importer; nil until the composition root wires it.
	ImportFollowUps *command.ImportFollowUpsHandler
}

// Queries aggregates all CRM query handlers. Read-side only — no state
// mutation.
type Queries struct {
	GetLead       query.GetLeadHandler
	ListLeads     query.ListLeadsHandler
	Reports       query.Reports
	ListFollowUps query.ListFollowUpsHandler
	// GetFollowUp is one reminder as its worklist row: the answer of a write to a reminder.
	GetFollowUp query.GetFollowUpHandler
	// LeadDepth reads a lead's contacts, licences and possible duplicates.
	LeadDepth query.LeadDepthReader
	// ListAssignmentHistory and ListCallLogs are the audit reads of one lead (ADR 0076 section 5.3).
	ListAssignmentHistory query.ListAssignmentHistoryHandler
	ListCallLogs          query.ListCallLogsHandler
	ListLeadHistory       query.ListLeadHistoryHandler
	// ListLeadNotes is a lead's append-only notes, newest first.
	ListLeadNotes query.ListLeadNotesHandler
	// GetDistributionRules is the company's distribution rules.
	GetDistributionRules query.GetDistributionRulesHandler
	GetLeadSettings      query.GetLeadSettingsHandler
	GetWebForm           query.GetWebFormHandler
	ListWebEnquiries     query.ListWebEnquiriesHandler
	Campaigns            query.Campaigns
	// ListReminderAssignments is the trail of reminders following their lead (ADR 0076 W7).
	ListReminderAssignments query.ListReminderAssignmentsHandler
	// ListClosedLeadReminders is a lead's sent and cancelled reminders, newest closed first.
	ListClosedLeadReminders query.ListClosedLeadRemindersHandler
	// The questions other modules ask of CRM's leads (conformance design 4.3); the composition root binds
	// their ports to these.
	LeadOwner       query.LeadOwnerHandler
	LeadParty       query.LeadPartyHandler
	LeadAssignments query.LeadAssignmentsHandler
	CustomersByKey  query.CustomersByKeyHandler
	LeadOwnersAmong query.LeadOwnersAmongHandler
}
