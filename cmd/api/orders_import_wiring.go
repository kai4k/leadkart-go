// orders_import_wiring.go — the composition root of Orders' workbook kinds (customer_accounts and
// opening_bills, ADR 0081): the import handlers over CRM (through bridges.CustomerLeads) and Purchase
// (through bridges.OpeningPayables), the imports module's ledger and the company's bulk import budget
// (importDeps, built once in main).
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
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// withOrdersImports is orders with its workbook kinds wired (POST /api/v1/orders/customer-accounts/bulk
// and /api/v1/orders/opening-bills/bulk). Without the ledger or the budget it leaves orders as it is
// (the handlers nil, so no import route is served). now nil is time.Now.
func withOrdersImports(orders ordersapp.Application, pool *pgxpool.Pool, imports importDeps, now func() time.Time) ordersapp.Application {
	if imports.Ledger == nil || imports.Budget == nil {
		return orders
	}
	if now == nil {
		now = time.Now
	}
	tx := pg.NewTransactor(pool)
	orders = withCustomerAccountsImport(orders, pool, tx, imports, now)
	return withOpeningBillsImport(orders, pool, tx, imports, now)
}

// withCustomerAccountsImport wires the customer_accounts kind: the customers land as CRM leads through
// the bridge, in the chunk's transaction, with their accounts and the ledger's steps.
func withCustomerAccountsImport(orders ordersapp.Application, pool *pgxpool.Pool, tx *pg.Transactor, imports importDeps, now func() time.Time) ordersapp.Application {
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	h := orderscommand.NewImportCustomerAccountsHandler(tx,
		bridges.CustomerLeads{Phones: crmquery.NewLeadsByPhoneHandler(leads), Import: crmcommand.NewImportCustomerLeadsHandler(leads, now)},
		ordersadapters.NewCustomerAccountRepository(pool, tx), imports.Ledger, ordersadapters.NewOutboxEnqueuer(), imports.Budget, now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	orders.Commands.ImportCustomerAccounts = &h
	return orders
}

// withOpeningBillsImport wires the opening_bills kind: customers' open bills land as Orders opening
// receivables, suppliers' as Purchase opening payables through the bridge, in the chunk's transaction
// with the ledger's steps. A missing due date is worked out from the customer account's terms (else the
// company default, from Orders' policy replica) or the supplier's.
func withOpeningBillsImport(orders ordersapp.Application, pool *pgxpool.Pool, tx *pg.Transactor, imports importDeps, now func() time.Time) ordersapp.Application {
	openingPayables := purchaseadapters.NewOpeningPayableRepository(pool, tx)
	payables := bridges.OpeningPayables{
		Import: purchasecommand.NewImportOpeningPayablesHandler(openingPayables, now,
			func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }),
		Terms:  purchasequery.NewSupplierTermsHandler(purchaseadapters.NewReader(pool, tx)),
		Posted: purchasequery.NewOpeningPayableIDsHandler(openingPayables),
	}
	h := orderscommand.NewImportOpeningBillsHandler(tx, ordersadapters.NewOpeningReceivableRepository(pool, tx),
		ordersadapters.NewCustomerAccountRepository(pool, tx), ordersadapters.NewPolicyReplicaRepository(pool, tx), payables,
		imports.Ledger, ordersadapters.NewOutboxEnqueuer(), imports.Budget, now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	orders.Commands.ImportOpeningBills = &h
	return orders
}
