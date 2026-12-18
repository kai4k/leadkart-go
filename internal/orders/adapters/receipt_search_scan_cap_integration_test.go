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
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receipts", Where: "tenant_id = $1", Args: []any{tid}}, pgtest.Rows{Table: "orders.orders", Where: "tenant_id = $1", Args: []any{tid}},
		pgtest.Rows{Table: "orders.receipt_order_effects", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// the customer 'rare' holds 20 receipts spread over the numbers; the others 5,000 customers; every receipt has a reference, so both key arms (number "RCT-" and reference "utr-") start 100,000 rows and each stops at the scan cap
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
	        earmark, earmark_reason, created_at, created_by_membership_id, reference)
	   SELECT gen_random_uuid(), $1, g, CASE WHEN g % 5000 = 7 THEN md5('rare')::uuid ELSE md5('cap' || (g % 5000))::uuid END, 100 + (g * 37) % 700, 'upi',
	          current_date - (g % 400), 100 + (g * 37) % 700, 'none', '', now() - (g || ' seconds')::interval, gen_random_uuid(), 'UTR-' || g
	   FROM generate_series(1, 100000) g`, tid)
	require.NoError(t, err)
	// the page's facts probe the orders and the receipt effects by key: tables the planner knows to be large, so the probe is an index one whatever ran before
	_, err = owner.Exec(ctx, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
	        grand_total_paise, number_seq, created_at, created_by_membership_id, seller_membership_id, company_state_code, place_of_supply, round_off_rule)
	   SELECT gen_random_uuid(), $1, gen_random_uuid(), md5('cap' || (g % 5000))::uuid, 'quotation_approved', '[]'::jsonb, 1000, 0, 1000, g + 1,
	          now() - (g || ' minutes')::interval, gen_random_uuid(), gen_random_uuid(), '29', '29', false
	   FROM generate_series(0, 19999) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
	   SELECT $1, gen_random_uuid(), gen_random_uuid(), 'applied', '', 'quotation_approved', now(), gen_random_uuid() FROM generate_series(0, 4999) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.orders`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipt_order_effects`)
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
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "number_prefix": "RCT-", "reference_prefix": "utr-", "customer_lead_id": rare.String(),
		"restrict_leads": false, "lead_ids": []string{}, "methods": []string{}, "statuses": []string{}, "probe_limit": query.MaxReceiptSearchKeys + 1,
		"scan_cap": query.MaxReceiptSearchScan, "exact_only": false})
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
	require.NotContains(t, string(raw), `"Seq Scan"`, "the count reads the key index, never the table: %s", raw)
	buffers := plan[0].Plan.Hit + plan[0].Plan.Read
	// two key arms (the number's and the reference's) each read at most the scan cap of index rows, however far the prefix reaches: the rows
	// each arm's index scan answered or dropped, measured; and the buffers of both, under what two capped arms read, not what the table holds
	for _, arm := range []string{"idx_orders_receipts_tenant_number", "idx_orders_receipts_tenant_reference"} {
		scanned := false
		pgtest.ParsePlan(t, string(raw)).Walk(func(n pgtest.PlanNode) { // each read of the arm (the count and the probe of its keys are apart)
			if n.IndexName == arm {
				scanned = true
				read := (n.ActualRows + n.RemovedByFilter + n.RemovedByRecheck) * max(n.ActualLoops, 1)
				require.LessOrEqual(t, read, float64(query.MaxReceiptSearchScan), "a read of %s took %.0f rows, over the scan cap: %s", arm, read, raw)
			}
		})
		require.True(t, scanned, "the count reads %s: %s", arm, raw)
	}
	// the scan cap is 5,000 rows a arm: its index pages and heap pages are some hundreds each; the whole prefix is the table's thousands
	require.Less(t, buffers, int64(2*2_500), "the count read %d buffers: %s", buffers, raw)
	pgtest.SortGate(t, pool, receiptScanCapGate(t, tid, rare))
}

// AC3b fix wave 4 (I2): every statement that reads a prefix under the scan cap walks the key index in key order and stops at the cap, never a
// Seq Scan, in custom and generic plans. The company is the one above (the prefix "RCT-" starts all 100,000 receipts, the shape in which the
// planner preferred a Seq Scan under an unordered LIMIT).
func receiptScanCapGate(t *testing.T, tid, rare uuid.UUID) []pgtest.SortGateRow {
	t.Helper()
	both := []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}
	base := func(desc bool) map[string]any {
		out := map[string]any{"tenant_id": tid.String(), "customer_lead_id": rare.String(), "restrict_leads": false, "lead_ids": []string{}, "methods": []string{}, "statuses": []string{},
			"search_lead_ids": nil, "number_prefix": "RCT-", "reference_prefix": "utr-", "key_limit": query.MaxReceiptSearchKeys, "scan_cap": query.MaxReceiptSearchScan, "exact_only": false,
			"row_limit": 51, "cursor_date": pagination.FirstPageTime(desc), "cursor_num": pagination.FirstPageNum(desc), "cursor_id": uuid.Max.String()}
		if !desc {
			out["cursor_id"] = uuid.Nil.String()
		}
		return out
	}
	rows := []pgtest.SortGateRow{{
		Name: "the count of a broad prefix", Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", "CountReceiptSearchKeys"), Tenant: tid.String(), Modes: both,
		Named: map[string]any{"tenant_id": tid.String(), "number_prefix": "RCT-", "reference_prefix": "utr-", "customer_lead_id": rare.String(),
			"restrict_leads": false, "lead_ids": []string{}, "methods": []string{}, "statuses": []string{}, "probe_limit": query.MaxReceiptSearchKeys + 1, "scan_cap": query.MaxReceiptSearchScan, "exact_only": false},
		WantIndexes: []string{"idx_orders_receipts_tenant_number", "idx_orders_receipts_tenant_reference"}, MinRows: 1,
	}}
	for _, s := range []struct {
		name, statement, customerIndex string
		desc                           bool
	}{
		{"date:desc", "ListReceiptsMatchingByDateDesc", "idx_orders_receipts_customer_date", true}, {"date:asc", "ListReceiptsMatchingByDateAsc", "idx_orders_receipts_customer_date", false},
		{"amount:desc", "ListReceiptsMatchingByAmountDesc", "idx_orders_receipts_customer_amount", true}, {"amount:asc", "ListReceiptsMatchingByAmountAsc", "idx_orders_receipts_customer_amount", false},
	} {
		rows = append(rows, pgtest.SortGateRow{
			Name: s.name + "/a broad prefix, a rare customer", Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", s.statement), Tenant: tid.String(), Modes: both, Named: base(s.desc),
			WantIndexes: []string{s.customerIndex, "idx_orders_receipts_tenant_number", "idx_orders_receipts_tenant_reference", "orders_pkey", "receipt_order_effects_pkey", "receipts_pkey"}, WantSorts: 1,
			SortBound: "the keys of both key arms, each stopped at scan_cap, and the page's", MinRows: 1,
			Search: &pgtest.CappedSearch{Arms: 2, ScanCap: query.MaxReceiptSearchScan, KeyLimit: query.MaxReceiptSearchKeys, MaxParties: query.MaxReceiptSearchCustomers},
		})
	}
	return rows
}

// AC3b fix wave 4 (M5): a complete number is always findable. Number 1000 is RCT-1000, and 6,000 numbers of 8 digits (10,000,000 ...) start with
// the same key text, over the scan cap: the broad read refuses, the exact key (probed once the range count is broad) answers. A text that is not a
// complete number of a visible receipt stays refused.
func TestReceiptSearch_ACompleteNumberIsFoundUnderABroadPrefix(t *testing.T) {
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
	   SELECT gen_random_uuid(), $1, CASE WHEN g = 0 THEN 1000 ELSE 10000000 + g END, md5('number' || (g % 50))::uuid, 500, 'upi',
	          current_date - (g % 400), 500, 'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(0, 6000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.receipts`)
	require.NoError(t, err)

	pool := ordersPool(t)
	reader := adapters.NewReceiptReader(pool, pg.NewTransactor(pool))
	list := func(prefix string, filter query.ReceiptFilter) ([]query.ReceiptRow, error) {
		filter.Search = &query.ReceiptSearch{NumberPrefix: prefix, ReferencePrefix: "no-such-reference"}
		return reader.ListReceiptsPage(ctx, tenant.ID(tid.String()), filter, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
	}
	rows, err := list("RCT-1000", query.ReceiptFilter{})
	require.NoError(t, err, "RCT-1000 is a complete number, whatever starts with it")
	require.Len(t, rows, 1)
	require.Equal(t, "RCT-1000", rows[0].Number)
	_, err = list("RCT-100", query.ReceiptFilter{})
	require.ErrorIs(t, err, query.ErrReceiptSearchTooBroad, "RCT-100 is no number: it starts every number there is")
	var customer uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('number' || 0)::uuid`).Scan(&customer))
	rows, err = list("RCT-1000", query.ReceiptFilter{CustomerLeadID: customer.String()})
	require.NoError(t, err)
	require.Len(t, rows, 1, "the number of the customer asked for")
	_, err = list("RCT-1000", query.ReceiptFilter{CustomerLeadID: uuid.NewString()})
	require.ErrorIs(t, err, query.ErrReceiptSearchTooBroad, "a number that is not the asked customer's is a broad prefix again")
}
