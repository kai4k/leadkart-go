//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:raw-sql-justified — seeds five receipts as the schema owner (foreign keys off: the snapshot, not the order graph, is under test) and cancels them between two statements of one read.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Review I1: a list page is a walk of keys and then a read of the page's rows. They run in one REPEATABLE READ snapshot, so a receipt
// cancelled between the two statements is still on the page as the walk saw it (an unapplied one the filter asked for), never a row that
// no longer matches its own filter.
func TestReceiptList_TheWalkAndThePageReadOneSnapshot(t *testing.T) {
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
	   SELECT gen_random_uuid(), $1, 7000 + g, gen_random_uuid(), 500, 'upi', current_date - g, 500,
	          'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
	   FROM generate_series(0, 4) g`, tid)
	require.NoError(t, err)

	cancelAll := func() {
		_, cerr := owner.Exec(ctx, `UPDATE orders.receipts SET cancelled_at = now(), cancel_reason = 'entered twice', cancelled_by_membership_id = gen_random_uuid() WHERE tenant_id = $1`, tid)
		require.NoError(t, cerr)
	}
	hook := pgtest.NewBeforeStatement("ListReceiptsByIDs", cancelAll)
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = hook
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	scan, err := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{Statuses: []string{"unapplied"}},
		listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 20)
	require.NoError(t, err)
	require.Len(t, scan.Rows, 5, "the walk saw the five unapplied receipts")
	for _, r := range scan.Rows {
		require.Nil(t, r.CancelledAt, "the page holds the walk's view: %s was cancelled after the walk", r.Number)
	}
	after, err := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{Statuses: []string{"unapplied"}},
		listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 20)
	require.NoError(t, err)
	require.Empty(t, after.Rows, "the next read sees the cancels")
}
