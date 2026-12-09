// orders_import_wiring.go — the composition root of Orders' workbook kind (customer_accounts, ADR
// 0081): the import handler over CRM (through bridges.CustomerLeads), the imports module's ledger and
// the company's bulk import budget (importDeps, built once in main).
package main

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// withCustomerAccountsImport is orders with its customer_accounts import wired (POST
// /api/v1/orders/customer-accounts/bulk): the customers land as CRM leads through the bridge, in the
// chunk's transaction, with their accounts and the ledger's steps. Without the ledger or the budget it
// leaves orders as it is (the handler nil, so no route is served). now nil is time.Now.
func withCustomerAccountsImport(orders ordersapp.Application, pool *pgxpool.Pool, imports importDeps, now func() time.Time) ordersapp.Application {
	if imports.Ledger == nil || imports.Budget == nil {
		return orders
	}
	if now == nil {
		now = time.Now
	}
	tx := pg.NewTransactor(pool)
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	h := orderscommand.NewImportCustomerAccountsHandler(tx,
		bridges.CustomerLeads{Phones: crmquery.NewLeadsByPhoneHandler(leads), Import: crmcommand.NewImportCustomerLeadsHandler(leads, now)},
		ordersadapters.NewCustomerAccountRepository(pool, tx), imports.Ledger, ordersadapters.NewOutboxEnqueuer(), imports.Budget, now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	orders.Commands.ImportCustomerAccounts = &h
	return orders
}
