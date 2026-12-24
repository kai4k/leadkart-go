package bridges

import (
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// NewOrdersLists builds the Orders, Due, Customers and Invoices lists with their scope. The API serves them and
// the worker writes their export files, so both take them from here; only those four queries are set.
func NewOrdersLists(tx *pg.Transactor, now func() time.Time, team ordersquery.TeamReader) ordersapp.Application {
	pool := tx.Pool()
	customers := ordersquery.WithCustomers(crmadapters.NewLeadDirectory(pool, tx))
	businessDay := ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)) // placed_from / placed_to in the company's day
	leads := NewLeadAssignments(tx)
	measure := ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())
	return ordersapp.Application{
		LeadTeam: team,
		Leads:    leads,
		Queries: ordersapp.Queries{
			ListOrdersPage: ordersquery.NewListOrdersPageHandler(ordersadapters.NewOrderReader(pool, tx), leads, customers, businessDay,
				ordersquery.WithMemberNames(NewMemberNames(tx)), ordersquery.WithClock(now), ordersquery.WithTeam(team), measure),
			ListReceivables: ordersquery.NewListReceivablesPageHandler(ordersadapters.NewReceivableStore(pool, tx), leads, customers, businessDay,
				ordersquery.WithTeam(team), measure),
			ListCustomerAccounts: ordersquery.NewListCustomerAccountsHandler(ordersadapters.NewCustomerAccountRepository(pool, tx), leads, customers, businessDay,
				ordersquery.WithTeam(team)),
			ListInvoices: ordersquery.NewListInvoicesPageHandler(ordersadapters.NewInvoiceListReader(pool, tx), leads, customers, businessDay,
				ordersquery.WithClock(now), measure),
		},
	}
}
