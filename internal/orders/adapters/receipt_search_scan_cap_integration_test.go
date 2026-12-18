//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 100,000 receipts in one statement as the schema owner (foreign keys off: the key reads, not the order
// graph, are under test); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// AC3b fix wave 3 (N3): a search's key reads stop at query.MaxReceiptSearchScan index rows of the typed prefix; the scope, customer and other
// filters apply to those rows outside the read. A company of 100,000 receipts (RCT-1 .. RCT-100000) and a customer of 20 of them:
//   - the prefix "RCT-" starts all 100,000: with a filter that keeps 20, the count used to walk the whole prefix for them (every heap page
//     of the table); it now reads at most the scan cap and refuses the search as too broad, since the range may hold more matches;
//   - a prefix that starts fewer rows than the cap still finds its matches, however rare the filter's.
func TestReceiptSearch_AKeyReadStopsAtTheScanCap(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// the customer 'rare' holds 20 receipts spread over the numbers; the others 5,000 customers
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, g, CASE WHEN g % 5000 = 7 THEN md5('rare')::uuid ELSE md5('cap' || (g % 5000))::uuid END, 100 + (g * 37) % 700, 'upi',
	          current_date - (g % 400), 100 + (g * 37) % 700, 'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(1, 100000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	var rare uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rare')::uuid`).Scan(&rare))

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	list := func(prefix string) error {
		_, lerr := reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), query.ReceiptFilter{CustomerLeadID: rare.String(),
			Search: &query.ReceiptSearch{NumberPrefix: prefix, ReferencePrefix: "no-such-reference"}}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
		return lerr
	}
	require.ErrorIs(t, list("RCT-"), query.ErrReceiptSearchTooBroad, "a prefix of 100,000 numbers, the rare customer's 20 among them")
	require.NoError(t, list("RCT-123"), "RCT-123 starts 111 numbers: under the cap, however rare the customer")

	// the count's own reads: under the cap's bound of buffers, not the table's
	st := pgtest.ShippedStatement(t, "sql/receipts.sql", "CountReceiptSearchKeys")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "number_prefix": "RCT-", "reference_prefix": "no-such-reference", "customer_lead_id": rare.String(),
		"restrict_leads": false, "lead_ids": []string{}, "methods": []string{}, "statuses": []string{}, "probe_limit": query.MaxReceiptSearchKeys + 1,
		"scan_cap": query.MaxReceiptSearchScan})
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx, tx, tid.String())
	var raw []byte
	require.NoError(t, tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+st.SQL, args...).Scan(&raw))
	require.NoError(t, tx.Rollback(ctx))
	var plan []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`  //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
			Read int64 `json:"Shared Read Blocks"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
		} `json:"Plan"` //nolint:tagliatelle // EXPLAIN names its keys
	}
	require.NoError(t, json.Unmarshal(raw, &plan))
	buffers := plan[0].Plan.Hit + plan[0].Plan.Read
	// the scan cap is 5,000 rows: its index pages and heap pages are some hundreds; the whole prefix is the table's thousands
	require.Less(t, buffers, int64(2_500), "the count read %d buffers: %s", buffers, raw)
}
