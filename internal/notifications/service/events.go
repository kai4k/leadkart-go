// events.go — the module's cross-module consumers (BRD §6.9, subscriber-decides fan-out): each
// maps a source event to recipient notifications.
//
//	crm.lead_assigned.v1        → new assignee
//	tasks.work_item_created.v1  → new task assignee
//	tasks.work_item_overdue.v1  → task assignee (cron-sourced)
//	orders.order_confirmed.v1   → order confirmer
//	orders.target_plan_set.v1   → the member whose target it is
package service

import (
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/notifications/app"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// Neighbours are the other modules' facts the notices need to find their recipients. The worker
// binds them to query bridges, tests to fakes.
type Neighbours struct {
	StockAlerts          command.StockAlertRecipientResolver
	Approvers            command.ApproverResolver
	EmailChangeApprovers command.EmailChangeApproverResolver
	ReceivableAlerts     command.ReceivableAlertRecipientResolver
	PurchaseAlerts       command.PurchaseAlertRecipientResolver
	MarketplaceAlerts    command.MarketplaceAlertRecipientResolver
	SignedInElsewhere    command.SignedInElsewhereResolver
	ActiveMembers        command.ActiveMemberChecker
	CompanyClock         command.CompanyOffsetReader
	LeadConverted        command.LeadConvertedRecipientResolver
	ReorderRecipients    command.ReorderRecipientResolver
	PeopleApprovers      command.PeopleApproverResolver
	LeadAssigners        command.LeadAssignerResolver
	CompanyAdmins        command.CompanyAdminResolver
	SavedSearches        command.SavedSearchMatcher
}

// NewEventHandlers builds every subscriber of the module over its application.
func NewEventHandlers(application app.Application, n Neighbours, log *slog.Logger) []cqrs.EventHandler {
	create := application.Commands.CreateNotification
	leadAssignedSub := notificationssubscribers.NewLeadAssignedSubscriber(create, log)
	workItemCreatedSub := notificationssubscribers.NewWorkItemCreatedSubscriber(create, log)
	workItemOverdueSub := notificationssubscribers.NewWorkItemOverdueSubscriber(create, log)
	orderConfirmedSub := notificationssubscribers.NewOrderConfirmedSubscriber(create, log)
	targetSetSub := notificationssubscribers.NewTargetSetSubscriber(create, log)
	// Stock alerts (expiring soon, expired on hand, below reorder) go to the people who
	// manage stock: the company administrators and the holders of inventory.stock.manage,
	// resolved through an Identity read the host binds (Notifications cannot read the identity schema).
	stockAlertSub := notificationssubscribers.NewStockAlertSubscriber(create,
		n.StockAlerts, log)
	// Discount and write-off approvals (design 2026-11-29): a new request goes to the nearest member
	// above the requester who may decide it (the reporting tree walked up, the holders of the kind's
	// approving permission with their ranks, the company's limits); a decision goes to the requester.
	approvalSub := notificationssubscribers.NewApprovalSubscriber(create, n.Approvers, log)
	// Sign-in email notices (ADR 0078): the member whose email changed or whose request was denied;
	// a new request to everyone who may decide it (the company's administrators above the
	// requester, or LeadKart staff; in LeadKart's own tenant only its super users), resolved
	// through Identity reads the host binds.
	emailChangeSub := notificationssubscribers.NewEmailChangeSubscriber(create, n.EmailChangeApprovers, log)
	// Receivable alerts (invoice due soon, overdue, a bounced cheque) go to accounts and to the
	// member who owns the customer lead: an Identity read and a CRM read, both bound by the host.
	receivableAlertSub := notificationssubscribers.NewReceivableAlertSubscriber(create,
		n.ReceivableAlerts, log)
	// Purchase alerts (the daily scan): a late order to the readers of purchase orders, a bill coming due
	// to the readers of supplier payments (and the company administrators).
	purchaseAlertSub := notificationssubscribers.NewPurchaseAlertSubscriber(create,
		n.PurchaseAlerts, log)

	// Lead allowance alerts (marketplace 2.14): a charge that leaves a fifth of the free allowance, none, or reaches the day's cap
	// tells the company's buyers and administrators.
	marketplaceAlertSub := notificationssubscribers.NewMarketplaceAlertSubscriber(create,
		n.MarketplaceAlerts, log)

	handlers := notificationssubscribers.Handlers(leadAssignedSub, workItemCreatedSub, workItemOverdueSub, orderConfirmedSub, stockAlertSub, notificationssubscribers.NewMemberHandoverSubscriber(create, log), targetSetSub, approvalSub,
		emailChangeSub)
	handlers = append(handlers, notificationssubscribers.MembersRegisteredHandlers(notificationssubscribers.NewMembersRegisteredSubscriber(create))...)
	handlers = append(handlers, notificationssubscribers.ReceivableAlertHandlers(receivableAlertSub)...)
	handlers = append(handlers, notificationssubscribers.PurchaseAlertHandlers(purchaseAlertSub)...)
	handlers = append(handlers, notificationssubscribers.MarketplaceAlertHandlers(marketplaceAlertSub)...)
	handlers = append(handlers, notificationssubscribers.NewLeadsHandlers(notificationssubscribers.NewNewLeadsSubscriber(create, n.LeadAssigners, log))...)
	handlers = append(handlers, notificationssubscribers.SavedSearchAlertHandlers(notificationssubscribers.NewSavedSearchAlertSubscriber(create, n.SavedSearches))...)
	handlers = append(handlers, notificationssubscribers.ImportFinishedHandlers(notificationssubscribers.NewImportFinishedSubscriber(create))...)
	handlers = append(handlers, notificationssubscribers.DrugLicenceExpiryHandlers(notificationssubscribers.NewDrugLicenceExpirySubscriber(create, n.CompanyAdmins, log))...)
	// One device per login (ADR 0079 amendment fix round 1): a sign-in that ends the login's earlier
	// session tells that company's admins and the member's manager; no other company.
	handlers = append(handlers, notificationssubscribers.SignedInElsewhereHandlers(
		notificationssubscribers.NewSignedInElsewhereSubscriber(create, n.SignedInElsewhere, log))...)
	// Follow-ups (Task 7): a due reminder tells the member who must act (the responsible, else the assignee) while
	// they are Active; a conversion tells the lead's owner and their direct manager, never the converter.
	handlers = append(handlers, notificationssubscribers.CrmFollowUpHandlers(
		notificationssubscribers.NewReminderDueSubscriber(create, n.ActiveMembers, n.ReorderRecipients, n.CompanyClock, log),
		notificationssubscribers.NewLeadConvertedSubscriber(create, n.LeadConverted, log))...)
	// Staff two-step sign-in: a second-factor reset and a recovery code used tell the person.
	handlers = append(handlers, notificationssubscribers.MfaNoticesHandlers(
		notificationssubscribers.NewMfaNoticesSubscriber(create, log))...)
	// Exports (ADR 0094): the member who asked is told the file is ready or failed.
	handlers = append(handlers, notificationssubscribers.ExportHandlers(
		notificationssubscribers.NewExportSubscriber(create))...)
	// People (PBI-31): leave, corrections, daily reports, reviews, and task review and reminders.
	handlers = append(handlers, notificationssubscribers.PeopleHandlers(
		notificationssubscribers.NewPeopleSubscriber(create, n.PeopleApprovers, log))...)
	handlers = append(handlers, notificationssubscribers.TaskReviewHandlers(
		notificationssubscribers.NewTaskReviewSubscriber(create))...)
	return handlers
}
