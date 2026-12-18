//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 100,000 payments in one statement as the schema owner (foreign keys off: the key reads, not the
// supplier graph, are under test); the repository inserts one aggregate at a time.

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
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// AC3b fix wave 3 (N3), the payments' side of TestReceiptSearch_AKeyReadStopsAtTheScanCap: a search's key reads stop at query.MaxSearchScan index
// rows of the typed prefix, the supplier and other filters applying to those rows outside the read. 100,000 payments (PAY-1 .. PAY-100000), a
// supplier of 20 of them.
func TestPaymentSearch_AKeyReadStopsAtTheScanCap(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "purchase.supplier_payments", Where: "tenant_id = $1", Args: []any{tid}},
		pgtest.Rows{Table: "purchase.suppliers", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// the 5,000 suppliers the payments name (the rare one among them), analysed: the payments' supplier lookup is a probe of the key of a table of
	// this size, never the tiny table another test happened to leave
	_, err = owner.Exec(ctx, `INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
	   SELECT CASE WHEN g = 7 THEN md5('rare')::uuid ELSE md5('cap' || g)::uuid END, $1, 'Supplier ' || g, 'other', '29', true, 0, now(), now(), gen_random_uuid()
	   FROM generate_series(0, 4999) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise,
	        created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, g, CASE WHEN g % 5000 = 7 THEN md5('rare')::uuid ELSE md5('cap' || (g % 5000))::uuid END, 100 + (g * 37) % 700, 'neft', 'UTR-' || g,
	          current_date - (g % 400), 100 + (g * 37) % 700, now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(1, 100000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE purchase.suppliers`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE purchase.supplier_payments`)
	require.NoError(t, err)
	var rare uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rare')::uuid`).Scan(&rare))

	pool := purchasePool(t)
	reader := adapters.PaymentReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	list := func(prefix string) error {
		_, lerr := reader.ListPage(ctx, tenant.ID(tid.String()), query.PaymentFilter{SupplierID: rare.String(),
			Search: &query.PaymentSearch{NumberPrefix: prefix, ReferencePrefix: "no-such-reference"}}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
		return lerr
	}
	require.ErrorIs(t, list("PAY-"), query.ErrSearchTooBroad, "a prefix of 100,000 numbers, the rare supplier's 20 among them")
	require.NoError(t, list("PAY-123"), "PAY-123 starts 111 numbers: under the cap, however rare the supplier")

	st := pgtest.ShippedStatement(t, "sql/payments.sql", "CountPaymentSearchKeys")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "number_prefix": "PAY-", "reference_prefix": "utr-", "supplier_id": rare.String(),
		"methods": []string{}, "statuses": []string{}, "probe_limit": query.MaxSearchKeys + 1, "scan_cap": query.MaxSearchScan, "exact_only": false})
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
	for _, arm := range []string{"idx_purchase_payments_tenant_number", "idx_purchase_payments_tenant_reference"} {
		scanned := false
		pgtest.ParsePlan(t, string(raw)).Walk(func(n pgtest.PlanNode) { // each read of the arm
			if n.IndexName == arm {
				scanned = true
				read := (n.ActualRows + n.RemovedByFilter + n.RemovedByRecheck) * max(n.ActualLoops, 1)
				require.LessOrEqual(t, read, float64(query.MaxSearchScan), "a read of %s took %.0f rows, over the scan cap: %s", arm, read, raw)
			}
		})
		require.True(t, scanned, "the count reads %s: %s", arm, raw)
	}
	// the scan cap is 5,000 rows a arm: its index pages and heap pages are some hundreds each; the whole prefix is the table's thousands
	require.Less(t, buffers, int64(2*2_500), "the count read %d buffers: %s", buffers, raw)
	pgtest.SortGate(t, pool, paymentScanCapGate(t, tid, rare))
}

// AC3b fix wave 4 (I2): every statement that reads a prefix under the scan cap walks the key index in key order and stops at the cap, never a
// Seq Scan, in custom and generic plans, on the company above (the prefix "PAY-" starts all 100,000 payments).
func paymentScanCapGate(t *testing.T, tid, rare uuid.UUID) []pgtest.SortGateRow {
	t.Helper()
	both := []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}
	base := func(desc bool) map[string]any {
		out := map[string]any{"tenant_id": tid.String(), "supplier_id": rare.String(), "methods": []string{}, "statuses": []string{}, "search_supplier_ids": []string{},
			"number_prefix": "PAY-", "reference_prefix": "utr-", "key_limit": query.MaxSearchKeys, "scan_cap": query.MaxSearchScan, "exact_only": false, "row_limit": 51,
			"cursor_date": pagination.FirstPageTime(desc), "cursor_num": pagination.FirstPageNum(desc), "cursor_id": uuid.Max.String()}
		if !desc {
			out["cursor_id"] = uuid.Nil.String()
		}
		return out
	}
	rows := []pgtest.SortGateRow{{
		Name: "the count of a broad prefix", Statement: pgtest.ShippedStatement(t, "sql/payments.sql", "CountPaymentSearchKeys"), Tenant: tid.String(), Modes: both,
		Named: map[string]any{"tenant_id": tid.String(), "number_prefix": "PAY-", "reference_prefix": "utr-", "supplier_id": rare.String(),
			"methods": []string{}, "statuses": []string{}, "probe_limit": query.MaxSearchKeys + 1, "scan_cap": query.MaxSearchScan, "exact_only": false},
		WantIndexes: []string{"idx_purchase_payments_tenant_number", "idx_purchase_payments_tenant_reference"}, MinRows: 1,
	}}
	for _, s := range []struct {
		name, statement, supplierIndex string
		desc                           bool
	}{
		{"date:desc", "ListSupplierPaymentsMatchingByDateDesc", "idx_purchase_payments_supplier_date", true},
		{"date:asc", "ListSupplierPaymentsMatchingByDateAsc", "idx_purchase_payments_supplier_date", false},
		{"amount:desc", "ListSupplierPaymentsMatchingByAmountDesc", "idx_purchase_payments_supplier_amount", true},
		{"amount:asc", "ListSupplierPaymentsMatchingByAmountAsc", "idx_purchase_payments_supplier_amount", false},
	} {
		rows = append(rows, pgtest.SortGateRow{
			Name: s.name + "/a broad prefix, a rare supplier", Statement: pgtest.ShippedStatement(t, "sql/payments.sql", s.statement), Tenant: tid.String(), Modes: both, Named: base(s.desc),
			WantIndexes: []string{"idx_purchase_payments_tenant_number", "idx_purchase_payments_tenant_reference", s.supplierIndex, "supplier_payments_pkey", "suppliers_pkey"}, WantSorts: 1,
			SortBound: "the keys of both key arms, each stopped at scan_cap, and the page's", MinRows: 1,
			Search: &pgtest.CappedSearch{Arms: 2, ScanCap: query.MaxSearchScan, KeyLimit: query.MaxSearchKeys, MaxParties: query.MaxSearchSuppliers},
		})
	}
	return rows
}

// AC3b fix wave 4 (M5), the payments' side of TestReceiptSearch_ACompleteNumberIsFoundUnderABroadPrefix: PAY-1000 is a complete number although
// 6,000 numbers of 8 digits start with the same key text, over the scan cap.
func TestPaymentSearch_ACompleteNumberIsFoundUnderABroadPrefix(t *testing.T) {
	ctx := t.Context()
	tid := uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "purchase.supplier_payments", Where: "tenant_id = $1", Args: []any{tid}},
		pgtest.Rows{Table: "purchase.suppliers", Where: "tenant_id = $1", Args: []any{tid}})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
	   SELECT md5('number' || g)::uuid, $1, 'Supplier ' || g, 'other', '29', true, 0, now(), now(), gen_random_uuid() FROM generate_series(0, 49) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise,
	        created_at, created_by_membership_id)
	   SELECT gen_random_uuid(), $1, CASE WHEN g = 0 THEN 1000 ELSE 10000000 + g END, md5('number' || (g % 50))::uuid, 500, 'neft', '',
	          current_date - (g % 400), 500, now() - (g || ' seconds')::interval, gen_random_uuid()
	   FROM generate_series(0, 6000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE purchase.supplier_payments`)
	require.NoError(t, err)

	pool := purchasePool(t)
	reader := adapters.PaymentReader{Reader: adapters.NewReader(pool, pg.NewTransactor(pool))}
	list := func(prefix string) ([]query.PaymentRow, error) {
		return reader.ListPage(ctx, tenant.ID(tid.String()), query.PaymentFilter{Search: &query.PaymentSearch{NumberPrefix: prefix, ReferencePrefix: "no-such-reference"}},
			listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
	}
	rows, err := list("PAY-1000")
	require.NoError(t, err, "PAY-1000 is a complete number, whatever starts with it")
	require.Len(t, rows, 1)
	require.EqualValues(t, 1000, rows[0].Number)
	_, err = list("PAY-100")
	require.ErrorIs(t, err, query.ErrSearchTooBroad, "PAY-100 is no number: it starts every number there is")
}
