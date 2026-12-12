// wire_notifications.go — the worker side of the Notifications module (BRD §6.9, subscriber-decides
// fan-out): cross-module consumers map source events to recipient notifications.
package main

import (
	"time"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// wireNotifications wires the Notifications subscribers:
//
//	crm.lead_assigned.v1        → new assignee
//	tasks.work_item_created.v1  → new task assignee
//	tasks.work_item_overdue.v1  → task assignee (cron-sourced)
//	orders.order_confirmed.v1   → order confirmer
//	orders.target_plan_set.v1   → the member whose target it is
func wireNotifications(deps hostDeps) moduleWiring {
	pool, tx, logger, reminderTree := deps.Pool, deps.Tx, deps.Log, deps.Tree
	notificationsRepo := notificationsadapters.NewNotificationRepository(pool, tx)
	newNotificationID := func() notification.ID { return notification.ID(ids.NewV7().String()) }
	notificationsCreate := notificationscommand.NewCreateNotificationHandler(notificationsRepo, time.Now, newNotificationID)
	notificationsLeadAssignedSub := notificationssubscribers.NewLeadAssignedSubscriber(notificationsCreate, logger)
	notificationsWorkItemCreatedSub := notificationssubscribers.NewWorkItemCreatedSubscriber(notificationsCreate, logger)
	notificationsWorkItemOverdueSub := notificationssubscribers.NewWorkItemOverdueSubscriber(notificationsCreate, logger)
	notificationsOrderConfirmedSub := notificationssubscribers.NewOrderConfirmedSubscriber(notificationsCreate, logger)
	notificationsTargetSetSub := notificationssubscribers.NewTargetSetSubscriber(notificationsCreate, logger)
	// Stock alerts (expiring soon, expired on hand, below reorder) go to the people who
	// manage stock: the company administrators and the holders of inventory.stock.manage,
	// resolved through an Identity read bound here (Notifications cannot read the identity schema).
	notificationsStockAlertSub := notificationssubscribers.NewStockAlertSubscriber(notificationsCreate,
		bridges.StockAlertRecipients{Holders: adapters.NewPermissionHolderReader(pool, tx)}, logger)
	// Discount and write-off approvals (design 2026-11-29): a new request goes to the nearest member
	// above the requester who may decide it (the reporting tree walked up, the holders of the kind's
	// approving permission with their ranks, the company's limits); a decision goes to the requester.
	notificationsApprovalSub := notificationssubscribers.NewApprovalSubscriber(notificationsCreate, bridges.Approvers{
		Tree: reminderTree, Holders: adapters.NewPermissionHolderReader(pool, tx), Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx),
	}, logger)
	// Sign-in email notices (ADR 0078): the member whose email changed or whose request was denied;
	// a new request to everyone who may decide it (the company's administrators above the
	// requester, or LeadKart staff; in LeadKart's own tenant only its super users), resolved
	// through Identity reads bound here.
	emailChangeHolders := adapters.NewPermissionHolderReader(pool, tx)
	notificationsEmailChangeSub := notificationssubscribers.NewEmailChangeSubscriber(notificationsCreate, bridges.EmailChangeApprovers{
		Holders: emailChangeHolders, Tenants: adapters.NewTenantRepository(pool, tx), SuperUsers: emailChangeHolders,
	}, logger)
	// Receivable alerts (invoice due soon, overdue, a bounced cheque) go to accounts and to the
	// member who owns the customer lead: an Identity read and a CRM read, both bound here.
	notificationsReceivableAlertSub := notificationssubscribers.NewReceivableAlertSubscriber(notificationsCreate,
		bridges.ReceivableAlertRecipients{Holders: adapters.NewPermissionHolderReader(pool, tx), Leads: bridges.LeadOwner{Tx: tx}}, logger)
	// Purchase alerts (the daily scan): a late order to the readers of purchase orders, a bill coming due
	// to the readers of supplier payments (and the company administrators).
	notificationsPurchaseAlertSub := notificationssubscribers.NewPurchaseAlertSubscriber(notificationsCreate,
		bridges.PurchaseAlertRecipients{Holders: adapters.NewPermissionHolderReader(pool, tx)}, logger)

	handlers := notificationssubscribers.Handlers(notificationsLeadAssignedSub, notificationsWorkItemCreatedSub, notificationsWorkItemOverdueSub, notificationsOrderConfirmedSub, notificationsStockAlertSub, notificationssubscribers.NewMemberHandoverSubscriber(notificationsCreate, logger), notificationsTargetSetSub, notificationsApprovalSub,
		notificationsEmailChangeSub)
	handlers = append(handlers, notificationssubscribers.ReceivableAlertHandlers(notificationsReceivableAlertSub)...)
	handlers = append(handlers, notificationssubscribers.PurchaseAlertHandlers(notificationsPurchaseAlertSub)...)
	handlers = append(handlers, notificationssubscribers.MembersImportedHandlers(notificationssubscribers.NewMembersImportedSubscriber(notificationsCreate, logger))...)
	// One device per login (ADR 0079 amendment fix round 1): a sign-in that ends the login's earlier
	// session tells that company's admins and the member's manager; no other company.
	signedInElsewhere := bridges.SignedInElsewhere{
		Memberships: adapters.NewMembershipRepository(pool, tx),
		Persons:     adapters.NewPersonRepository(pool, tx),
		Holders:     adapters.NewPermissionHolderReader(pool, tx),
	}
	handlers = append(handlers, notificationssubscribers.SignedInElsewhereHandlers(
		notificationssubscribers.NewSignedInElsewhereSubscriber(notificationsCreate, signedInElsewhere, logger))...)
	return moduleWiring{handlers: handlers}
}
