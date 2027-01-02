// wire_notifications.go — the worker side of the Notifications module: the module builds its own
// consumers (internal/notifications/service); the worker binds its neighbours to query bridges.
package main

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/host/bridges"
	notificationsservice "github.com/leadkart/leadkart-go/internal/notifications/service"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

func wireNotifications(deps hostDeps) moduleWiring {
	pool, tx := deps.Pool, deps.Tx
	application := notificationsservice.NewApplication(pool, tx, time.Now)
	return moduleWiring{handlers: notificationsservice.NewEventHandlers(application, notificationsservice.Neighbours{
		StockAlerts:          bridges.NewStockAlertRecipients(tx),
		Approvers:            bridges.NewApprovers(tx, deps.Tree),
		EmailChangeApprovers: bridges.NewEmailChangeApprovers(tx),
		ReceivableAlerts:     bridges.NewReceivableAlertRecipients(tx),
		PurchaseAlerts:       bridges.NewPurchaseAlertRecipients(tx),
		MarketplaceAlerts:    bridges.NewMarketplaceAlertRecipients(tx),
		SignedInElsewhere:    bridges.NewSignedInElsewhere(tx),
		ActiveMembers:        bridges.NewActiveMembers(tx),
		CompanyClock:         bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)},
		LeadConverted:        bridges.NewLeadConvertedRecipients(tx, deps.Tree),
		ReorderRecipients:    bridges.NewReorderRecipients(tx, deps.Tree),
		PeopleApprovers:      bridges.NewPeopleApprovers(tx),
		LeadAssigners:        bridges.NewCompanyAlertRecipients(tx),
		CompanyAdmins:        bridges.NewCompanyAlertRecipients(tx),
		SavedSearches:        bridges.NewSavedSearchAlertMatches(tx, platformports.ParseBrowseFilter),
	}, deps.Log)}
}
