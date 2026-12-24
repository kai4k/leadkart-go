package host

import (
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	searchquery "github.com/leadkart/leadkart-go/internal/search/app/query"
)

// recordSearchGroups is global record search's groups, in the order the answer shows them. A test tree
// built without Purchase has no suppliers group.
func recordSearchGroups(crm crmapp.Application, orders ordersapp.Application, inventory inventoryapp.Application, purchase *purchaseapp.Application) []searchquery.Group {
	sales := bridges.OrdersSearch{
		Customers: orders.Queries.ListCustomerAccounts, Orders: orders.Queries.ListOrdersPage,
		Quotations: orders.Queries.ListQuotationsPage, Invoices: orders.Queries.ListInvoices,
		Cheques: orders.Queries.ListCheques, Team: orders.LeadTeam,
	}
	groups := []searchquery.Group{
		bridges.LeadSearchGroup(crm.Queries.ListLeads, crm.LeadTeam),
		sales.CustomerGroup(), sales.OrderGroup(), sales.QuotationGroup(), sales.InvoiceGroup(),
		bridges.ProductSearchGroup(inventory.Queries.ListProductsPage),
		bridges.BatchSearchGroup(inventory.Queries.ListBatchRegister),
	}
	if purchase != nil {
		groups = append(groups, bridges.SupplierSearchGroup(purchase.Queries.ListSuppliers))
	}
	return append(groups, sales.ChequeGroup())
}
