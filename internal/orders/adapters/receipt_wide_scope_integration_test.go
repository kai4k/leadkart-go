//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// AC3b fix wave 2 (F6), wave 4 (I1): a rep's scope, wide or narrow, is a residual of the company's walk and answers exactly its receipts, paged to the end through the short pages a spent scan budget gives. 1,200 receipts of 300 customers (ties in the sort keys on purpose):
// a scope of 200, of 201 and of all 300 customers, each
// paged to its end in every sort, equal to the scope's receipts sorted here.
func TestReceiptList_AWideScopeReadsWhatTheWalkPerCustomerReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := uuid.New()
	owner, q := replicaOwner(t)
	require.NoError(t, q.OrdersIZSeedWideReceipts(ctx, tid.String()))
	pgtest.Analyze(t, owner, "orders.receipts")

	customers := func(n int) []string {
		out := make([]string, 0, n)
		for k := range n {
			out = append(out, md5UUID("wide", k))
		}
		return out
	}
	type receipt struct {
		id         string
		customer   string
		amount     int64
		receivedOn string
	}
	all := func(scope []string) []receipt {
		rows, qerr := q.OrdersIZReadReceiptsOfCustomers(ctx, ownerseed.OrdersIZReadReceiptsOfCustomersParams{TenantID: tid.String(), Customers: scope})
		require.NoError(t, qerr)
		out := make([]receipt, 0, len(rows))
		for _, r := range rows {
			out = append(out, receipt{r.ID, r.CustomerLeadID, r.AmountPaise, r.ReceivedOn})
		}
		return out
	}

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	const page = 20
	for _, n := range []int{query.MaxReceiptSearchCustomers, query.MaxReceiptSearchCustomers + 1, 300} {
		scope := customers(n)
		for _, sort := range []listquery.Sort{{Key: "date", Dir: listquery.Desc}, {Key: "date", Dir: listquery.Asc},
			{Key: "amount", Dir: listquery.Desc}, {Key: "amount", Dir: listquery.Asc}} {
			want := all(scope)
			slices.SortFunc(want, func(a, b receipt) int {
				var c int
				if sort.Key == "date" {
					c = strings.Compare(a.receivedOn, b.receivedOn)
				} else {
					c = int(a.amount - b.amount)
				}
				if c == 0 {
					c = strings.Compare(a.id, b.id)
				}
				if sort.Dir == listquery.Desc {
					c = -c
				}
				return c
			})
			got := receiptIDsToEnd(t, reader, tid.String(), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, page)
			wantIDs := make([]string, len(want))
			for i, r := range want {
				wantIDs[i] = r.id
			}
			require.Equal(t, wantIDs, got, "a scope of %d customers, %s", n, sort)
		}
	}
}
