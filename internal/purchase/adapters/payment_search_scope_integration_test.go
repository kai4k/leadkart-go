//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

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
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// LF-SB: a typed text is a residual of the payments walk, never a refusal of its own. A company of 2,000 payments whose numbers
// all start PAY-, of which one supplier holds 3 (2 of them cash, 1 cancelled, 1 paid in November): a read filtered to that supplier,
// to a status, a method or a date range that leaves few gets its page, and the company-wide read of the same text fills its page of the walk.
func TestPaymentList_ATextThatStartsManyNumbersIsNoRefusal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := uuid.New()
	supplier, other := uuid.New(), uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeds := ownerseed.New(owner)
	require.NoError(t, seeds.SetSessionReplicaRole(ctx))
	// numbers 1000 to 2999 (PAY-1000 to PAY-2999); payments 1000, 1001, 1002 are the supplier's: 1000 and 1001 are cash, 1002 is neft and
	// cancelled, 1000 is paid on 2026-11-02, the others on 2026-12-01; 1700 is another supplier's cancelled one
	keys := struct{ tid, supplier, other string }{tid.String(), supplier.String(), other.String()}
	require.NoError(t, seeds.SeedSearchSuppliers(ctx, ownerseed.SeedSearchSuppliersParams{TenantID: keys.tid, SupplierID: keys.supplier, OtherID: keys.other}))
	require.NoError(t, seeds.SeedSearchPayments(ctx, ownerseed.SeedSearchPaymentsParams{TenantID: keys.tid, SupplierID: keys.supplier, OtherID: keys.other}))
	pgtest.Analyze(t, owner, "purchase.supplier_payments")

	pool := purchasePool(t)
	reader := adapters.PaymentReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	list := func(f query.PaymentFilter) (query.PaymentScan, error) {
		f.Search = &query.PaymentSearch{NumberPrefix: "PAY-"}
		return reader.ListPage(ctx, tenancy.ID(tid.String()), f, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 51)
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
		scan, lerr := reader.ListPage(ctx, tenancy.ID(tid.String()), query.PaymentFilter{Search: &query.PaymentSearch{NumberPrefix: "PAY-1000"}}, sort, cursor, 51)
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
