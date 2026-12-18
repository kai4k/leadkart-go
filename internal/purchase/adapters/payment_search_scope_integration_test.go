//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 2,000 supplier payments in one statement as the schema owner (foreign keys off: the search is
// under test); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// LF-SB: a typed text is a residual of the payments walk, never a refusal of its own. A company of 2,000 payments whose numbers
// all start PAY-, of which one supplier holds 3 (2 of them cash, 1 cancelled, 1 paid in November): a read filtered to that supplier,
// to a status, a method or a date range that leaves few gets its page, and the company-wide read of the same text fills its page of the walk.
func TestPaymentList_ATextThatStartsManyNumbersIsNoRefusal(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	supplier, other := uuid.New(), uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "purchase.supplier_payments", Where: "tenant_id = $1", Args: []any{tid}}, pgtest.Rows{Table: "purchase.suppliers", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// numbers 1000 to 2999 (PAY-1000 to PAY-2999); payments 1000, 1001, 1002 are the supplier's: 1000 and 1001 are cash, 1002 is neft and
	// cancelled, 1000 is paid on 2026-11-02, the others on 2026-12-01; 1700 is another supplier's cancelled one
	_, err = owner.Exec(ctx, `INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
	   SELECT s, $1, 'Supplier ' || left(s::text, 4), 'other', '29', true, 0, now(), now(), gen_random_uuid() FROM unnest(ARRAY[$2::uuid, $3::uuid]) s`, tid, supplier, other)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
	        on_account_paise, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
	   SELECT gen_random_uuid(), $1, g, CASE WHEN g IN (1000, 1001, 1002) THEN $2::uuid ELSE $3::uuid END, 500,
	          CASE WHEN g IN (1000, 1001) THEN 'cash' ELSE 'neft' END, '',
	          CASE WHEN g = 1000 THEN date '2026-11-02' ELSE date '2026-12-01' END, 500,
	          now() - (g || ' minutes')::interval, gen_random_uuid(),
	          CASE WHEN g IN (1002, 1700) THEN now() END, CASE WHEN g IN (1002, 1700) THEN 'entered twice' ELSE '' END,
	          CASE WHEN g IN (1002, 1700) THEN gen_random_uuid() END
	   FROM generate_series(1000, 2999) g`, tid, supplier, other)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE purchase.supplier_payments`)
	require.NoError(t, err)

	pool := purchasePool(t)
	reader := adapters.PaymentReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	list := func(f query.PaymentFilter) (query.PaymentScan, error) {
		f.Search = &query.PaymentSearch{NumberPrefix: "PAY-"}
		return reader.ListPage(ctx, tenant.ID(tid.String()), f, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 51)
	}
	day := func(s string) *time.Time {
		d, perr := time.Parse(time.DateOnly, s)
		require.NoError(t, perr)
		return &d
	}

	all, err := list(query.PaymentFilter{})
	require.NoError(t, err)
	require.Len(t, all.Rows, 51, "a text that starts 2,000 payments is no refusal: the walk fills the page")
	// a text that starts one number, the oldest payment of 2,000: the walk spends its scan budget on the first page and finds nothing, then answers the
	// short page with the key to resume after, the one the next page stands on
	sort := listquery.Sort{Key: "date", Dir: listquery.Desc}
	cursor, pages := pagination.Cursor{}, 0
	var found []query.PaymentRow
	for ; pages < 4; pages++ {
		scan, lerr := reader.ListPage(ctx, tenant.ID(tid.String()), query.PaymentFilter{Search: &query.PaymentSearch{NumberPrefix: "PAY-1000"}}, sort, cursor, 51)
		require.NoError(t, lerr)
		if pages == 0 {
			require.Empty(t, scan.Rows, "the first thousand payments hold no match")
			require.NotNil(t, scan.Resume, "the walk stopped at its scan budget: the page says where")
		}
		found = append(found, scan.Rows...)
		if scan.Resume == nil {
			break
		}
		cursor = pagination.Cursor{Key: sort.String(), ID: scan.Resume.ID, SortValue: scan.Resume.PaidOn}
	}
	require.Len(t, found, 1, "following the resume keys finds the one payment")
	require.EqualValues(t, 1000, found[0].Number)
	require.Equal(t, 1, pages, "two thousand entries are two budgets: the second read finds it")
	for name, tc := range map[string]struct {
		f    query.PaymentFilter
		want int
	}{
		"a supplier":              {query.PaymentFilter{SupplierID: supplier.String()}, 3},
		"a status":                {query.PaymentFilter{Statuses: []string{"cancelled"}}, 2},
		"a method of a supplier":  {query.PaymentFilter{Methods: []string{"cash"}, SupplierID: supplier.String()}, 2},
		"dates of a supplier":     {query.PaymentFilter{PaidTo: day("2026-11-30"), SupplierID: supplier.String()}, 1},
		"another supplier's date": {query.PaymentFilter{PaidTo: day("2026-11-30"), SupplierID: other.String()}, 0},
	} {
		got, err := list(tc.f)
		require.NoError(t, err, name)
		require.Len(t, got.Rows, tc.want, name)
	}
}
