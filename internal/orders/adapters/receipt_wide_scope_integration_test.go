//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 1,200 receipts in one statement as the schema owner (foreign keys off: the walk, not the order
// graph, is under test); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// AC3b fix wave 2 (F6): a rep's scope past adapters.ScopeWalkMaxCustomers is read by the company's walk with the scope as a residual,
// and answers exactly what the customer-by-customer walk answers. 1,200 receipts of 300 customers (ties in the sort keys on purpose):
// a scope of ScopeWalkMaxCustomers customers (one walk each) and one of ScopeWalkMaxCustomers + 1 and of all 300 (the company's walk), each
// paged to its end in every sort, equal to the scope's receipts sorted here.
func TestReceiptList_AWideScopeReadsWhatTheWalkPerCustomerReads(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, 5000 + g, md5('wide' || (g % 300))::uuid, 100 + (g * 37) % 700, 'upi', current_date - (g % 40), 100 + (g * 37) % 700,
	          'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
	   FROM generate_series(0, 1199) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)

	customers := func(n int) []string {
		rows, qerr := owner.Query(ctx, `SELECT md5('wide' || k)::uuid::text FROM generate_series(0, $1::int - 1) k`, n)
		require.NoError(t, qerr)
		out, cerr := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, cerr)
		return out
	}
	type receipt struct {
		id         string
		customer   string
		amount     int64
		receivedOn string
	}
	all := func(scope []string) []receipt {
		rows, qerr := owner.Query(ctx, `SELECT id::text, customer_lead_id::text, amount_paise, received_on::text FROM orders.receipts
			WHERE tenant_id = $1 AND customer_lead_id = ANY($2::uuid[])`, tid, scope)
		require.NoError(t, qerr)
		out, cerr := pgx.CollectRows(rows, func(r pgx.CollectableRow) (receipt, error) {
			var x receipt
			return x, r.Scan(&x.id, &x.customer, &x.amount, &x.receivedOn)
		})
		require.NoError(t, cerr)
		return out
	}

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	const page = 20
	for _, n := range []int{adapters.ScopeWalkMaxCustomers, adapters.ScopeWalkMaxCustomers + 1, 300} {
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
			var got []string
			cursor := pagination.Cursor{}
			for {
				rows, lerr := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, sort, cursor, page)
				require.NoError(t, lerr)
				for _, r := range rows {
					got = append(got, r.ID)
				}
				if len(rows) < page {
					break
				}
				last := rows[len(rows)-1]
				cursor = pagination.Cursor{ID: last.ID, SortValue: last.ReceivedOn}
				if sort.Key == "amount" {
					amount := last.AmountPaise
					cursor = pagination.Cursor{ID: last.ID, Num: &amount}
				}
			}
			wantIDs := make([]string, len(want))
			for i, r := range want {
				wantIDs[i] = r.id
			}
			require.Equal(t, wantIDs, got, fmt.Sprintf("a scope of %d customers, %s", n, sort))
		}
	}
}
