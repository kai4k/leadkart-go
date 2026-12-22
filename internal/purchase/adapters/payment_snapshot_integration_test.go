//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// Review I1: a payments page is a walk of keys and then a read of the page's rows, in one REPEATABLE READ snapshot: a payment
// cancelled between the two statements is still on the page as the walk saw it (an unapplied one the filter asked for).
func TestPaymentList_TheWalkAndThePageReadOneSnapshot(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	on := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ids := []payment.ID{b.paid(b.supplier, 1, 3_000, on), b.paid(b.supplier, 2, 4_000, on), b.paid(b.supplier, 3, 5_000, on)}

	cancelAll := func() {
		for _, id := range ids {
			require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
				return adapters.NewPaymentRepository(purchasePool(t), b.tx).UpdateByID(ctx, b.tid, id, func(p *payment.Payment) (bool, error) {
					return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow())
				})
			}))
		}
	}
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = pgtest.NewBeforeStatement("ListSupplierPaymentsByIDs", cancelAll)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	reader := adapters.PaymentReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	filter, sort := query.PaymentFilter{Statuses: []string{"unapplied"}}, listquery.Sort{Key: "date", Dir: listquery.Desc}
	scan, err := reader.ListPage(ctx, b.tid, filter, sort, pagination.Cursor{}, 20)
	require.NoError(t, err)
	require.Len(t, scan.Rows, 3, "the walk saw the three unapplied payments")
	for _, r := range scan.Rows {
		require.Nil(t, r.CancelledAt, "the page holds the walk's view: payment %d was cancelled after the walk", r.Number)
	}
	after, err := reader.ListPage(ctx, b.tid, filter, sort, pagination.Cursor{}, 20)
	require.NoError(t, err)
	require.Empty(t, after.Rows, "the next read sees the cancels")
}
