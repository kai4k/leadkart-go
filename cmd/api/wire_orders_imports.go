// wire_orders_imports.go — Orders' workbook kinds (customer_accounts and opening_receivables, ADR 0081):
// the handlers over Orders' own repositories, with the two readers they need from other modules.
//
// The readers are not bound here yet: the customers' key reader is CRM's query and the held-row reader the
// Import inbox's, both bound by the composition root (conformance Task X1). Until then they are the
// bridges' unbound readers, which answer bridges.ErrImportReaderUnbound, so a request that reaches one is
// a 500, never a wrong answer.

package main

import (
	"time"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// withOrdersImports is orders with its workbook kinds wired (POST /api/v1/orders/customer-accounts/bulk and
// /api/v1/orders/opening-receivables/bulk).
func withOrdersImports(orders ordersapp.Application, deps hostDeps) ordersapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	if now == nil { // a fixture built without a clock
		now = time.Now
	}
	accounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	policy := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	newID := func() string { return ids.NewV7().String() }
	customerAccounts := orderscommand.NewImportCustomerAccountsHandler(tx, bridges.UnboundCustomerKeys{}, accounts, bridges.UnboundHeldRows{},
		ordersadapters.NewOutboxEnqueuer(), now, ids.NewV7)
	openingReceivables := orderscommand.NewImportOpeningReceivablesHandler(tx, ordersadapters.NewOpeningReceivableRepository(pool, tx), accounts,
		policy, bridges.UnboundHeldRows{}, ordersadapters.NewOutboxEnqueuer(), now, newID, ids.NewV7)
	orders.Commands.ImportCustomerAccounts = &customerAccounts
	orders.Commands.ImportOpeningReceivables = &openingReceivables
	return orders
}
