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

// AC3b fix wave 2, F1: the search_too_broad count is of the payments the read asks for. A company of 2,000 payments whose numbers
// all start PAY-, of which one supplier holds 3 (2 of them cash, 1 cancelled, 1 paid in November): a read filtered to that supplier,
// to a status, a method or a date range that leaves few gets its page, and the company-wide read of the same text is refused.
func TestPaymentList_SearchTooBroadCountsWhatTheReadAsksFor(t *testing.T) {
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
	list := func(f query.PaymentFilter) ([]query.PaymentRow, error) {
		f.Search = &query.PaymentSearch{NumberPrefix: "PAY-"}
		return reader.ListPage(ctx, tenant.ID(tid.String()), f, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 51)
	}
	day := func(s string) *time.Time {
		d, perr := time.Parse(time.DateOnly, s)
		require.NoError(t, perr)
		return &d
	}

	_, err = list(query.PaymentFilter{})
	require.ErrorIs(t, err, query.ErrSearchTooBroad, "the company-wide read of a text that starts 2,000 payments is refused")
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
		rows, err := list(tc.f)
		require.NoError(t, err, name)
		require.Len(t, rows, tc.want, name)
	}
}
