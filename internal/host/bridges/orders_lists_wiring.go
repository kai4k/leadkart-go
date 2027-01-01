package bridges

import (
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	ordersservice "github.com/leadkart/leadkart-go/internal/orders/service"
)

// NewOrdersNeighbours binds what Orders asks of other modules to their queries. The API and the worker both
// build Orders over it.
func NewOrdersNeighbours(tx *pg.Transactor, now func() time.Time, team ordersservice.Team, heldRows HeldRows) ordersservice.Neighbours {
	pool := tx.Pool()
	// Inventory knows which batches an order holds and when they expire; Orders cannot read its schema.
	heldStock := inventoryadapters.NewStockMovementRepository(pool, tx)
	inventoryPolicy := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	return ordersservice.Neighbours{
		Team:           team,
		MemberNames:    NewMemberNames(tx),
		ProductFacts:   ProductFacts{Query: inventoryquery.NewGetProductHandler(inventoryadapters.NewProductReader(pool, tx), inventoryPolicy, now)},
		TargetPeople:   NewTargetPeople(tx),
		Leads:          NewLeadAssignments(tx),
		Customers:      crmadapters.NewLeadDirectory(pool, tx),
		CustomerKeys:   NewCustomerKeys(tx),
		Stock:          HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(heldStock, inventoryPolicy, now)},
		HeldGaps:       HeldStockInvoiceGap{Held: inventoryquery.NewOrderHoldInvoiceGapHandler(heldStock)},
		Prices:         CatalogPrices{Prices: inventoryquery.NewProductPricesHandler(inventoryadapters.NewProductReader(pool, tx), inventoryPolicy, now)},
		BatchProducts:  BatchProducts{Batch: inventoryquery.NewGetBatchHandler(inventoryadapters.NewBatchRepository(pool, tx), inventoryPolicy, now)},
		TargetProducts: NewTargetProducts(tx),
		SupplyStates:   NewSupplyStates(tx),
		InvoiceParties: NewInvoiceParties(tx),
		BankAccounts: BankAccount{
			Get:   companysettingsquery.NewGetBankAccountHandler(companysettingsadapters.NewBankAccountRepository(pool, tx)),
			Print: companysettingsquery.NewPrintBankAccountHandler(companysettingsadapters.NewBankAccountRepository(pool, tx)),
		},
		HeldRows:     heldRows,
		CompanyGSTIN: CompanyGSTIN{Query: identityquery.NewCompanyGSTHandler(identityadapters.NewTenantRepository(pool, tx))},
	}
}

// NewOrdersLists is the Orders, Due, Customers and Invoices lists, served by the API and exported by the worker.
func NewOrdersLists(tx *pg.Transactor, now func() time.Time, team ordersservice.Team) ordersapp.Application {
	return ordersservice.NewLists(ordersservice.Platform{Pool: tx.Pool(), Tx: tx, Now: now, Log: slog.Default()},
		NewOrdersNeighbours(tx, now, team, HeldRows{}))
}
