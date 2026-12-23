//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Review I1: a list page is a walk of keys and then a read of the page's rows. They run in one REPEATABLE READ snapshot, so a receipt
// cancelled between the two statements is still on the page as the walk saw it (an unapplied one the filter asked for), never a row that
// no longer matches its own filter.
func TestReceiptList_TheWalkAndThePageReadOneSnapshot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := uuid.New()
	_, seed := replicaOwner(t)
	require.NoError(t, seed.OrdersIZSeedSnapshotReceipts(ctx, tid.String()))

	cancelAll := func() {
		require.NoError(t, seed.OrdersIZCancelReceiptsOfTenant(ctx, tid.String()))
	}
	hook := pgtest.NewBeforeStatement("ListReceiptsByIDs", cancelAll)
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = hook
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	scan, err := reader.ListReceiptsPage(ctx, tenancy.ID(tid.String()), query.ReceiptFilter{Statuses: []string{"unapplied"}},
		listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 20)
	require.NoError(t, err)
	require.Len(t, scan.Rows, 5, "the walk saw the five unapplied receipts")
	for _, r := range scan.Rows {
		require.Nil(t, r.CancelledAt, "the page holds the walk's view: %s was cancelled after the walk", r.Number)
	}
	after, err := reader.ListReceiptsPage(ctx, tenancy.ID(tid.String()), query.ReceiptFilter{Statuses: []string{"unapplied"}},
		listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 20)
	require.NoError(t, err)
	require.Empty(t, after.Rows, "the next read sees the cancels")
}
