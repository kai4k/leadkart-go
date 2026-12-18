//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 30,000 supplier payments, their suppliers and a tail of 5,000 small companies in bulk
// statements as the schema owner (foreign keys off: the plan, not the supplier graph, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// AC3b part 3, LF-SB: the supplier payments list (ADR 0089) reads each sort as a walk of its own ordered index under the list scan budget
// (PROGRAM.md, LIST SCAN BUDGET): a recursive LIMIT 1 seek per index entry, the filters the index does not serve (status, method, a typed text,
// and the dates of an amount sort) residual on the row each seek returns, at most scan_budget + 1 entries read, never a Sort. The gated company
// holds 15,000 payments over 200 suppliers: one big (half of them), one medium (a twenty-fifth), the rest small; beside it four companies of
// 3,750 payments and a tail of 5,000 small companies of one payment each, so one company or one supplier is a small part of the table, as in
// production. The reader plans custom (readList): the walk selector folds, so the company's list walks the sort's index, a supplier's its
// (tenant, supplier, sort key, id) index and the cancelled ones their partial index, each with the keyset in its Index Cond. The gate counts
// the reads exactly (pgtest.ReadsUnder) and holds them to the statement's own step count.
func TestPaymentList_UsesItsIndexPerSort(t *testing.T) {
	const seed = "pyl"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	companies := pgtest.Rows{Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}}
	paymentRows, supplierRows := companies, companies
	paymentRows.Table, supplierRows.Table = "purchase.supplier_payments", "purchase.suppliers"
	sharedPG.GiveBack(t, paymentRows, supplierRows, tail.Rows("purchase.supplier_payments"))
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// the gated company's 200 small suppliers, its medium one and its big one
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'c0s' || g)::uuid, md5($1::text || 0)::uuid, 'Supplier ' || g, 'other', '29', true, 0, now(), now(), gen_random_uuid()
		   FROM generate_series(0, 199) g
		 UNION ALL
		   SELECT md5($1::text || 'big')::uuid, md5($1::text || 0)::uuid, 'Big supplier', 'other', '29', true, 0, now(), now(), gen_random_uuid()
		 UNION ALL
		   SELECT md5($1::text || 'medium')::uuid, md5($1::text || 0)::uuid, 'Medium supplier', 'other', '29', true, 0, now(), now(), gen_random_uuid()`,
		// payment g of the gated company when g < 15,000 (half to the big supplier, a twenty-fifth to the medium one, the rest over 200), else
		// of one of the four others. One in thirty-three cancelled, the big supplier's among them (inside the gated company too); one in four fully on account, one in four fully
		// applied, the rest partly
		`INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise, created_at,
		        created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		   SELECT md5($1::text || 'p' || g)::uuid, md5($1::text || CASE WHEN g < 15000 THEN 0 ELSE 1 + g % 4 END)::uuid, g + 1,
		          CASE WHEN g >= 15000 THEN md5($1::text || 'o' || (g % 50))::uuid
		               WHEN g % 2 = 0 THEN md5($1::text || 'big')::uuid
		               WHEN g % 25 = 1 THEN md5($1::text || 'medium')::uuid
		               ELSE md5($1::text || 'c0s' || (g % 200))::uuid END,
		          100 + (g * 37) % 5000, (ARRAY['neft', 'rtgs', 'upi', 'cheque', 'cash'])[1 + g % 5], CASE WHEN g % 7 = 0 THEN 'UTR-' || g ELSE '' END,
		          current_date - (g % 300),
		          CASE WHEN g % 4 = 0 OR (g % 50 = 3 OR g % 100 = 10) THEN 100 + (g * 37) % 5000 WHEN g % 4 = 1 THEN 0 ELSE 50 END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN (g % 50 = 3 OR g % 100 = 10) THEN now() END, CASE WHEN (g % 50 = 3 OR g % 100 = 10) THEN 'entered twice' ELSE '' END, CASE WHEN (g % 50 = 3 OR g % 100 = 10) THEN gen_random_uuid() END
		   FROM generate_series(0, 29999) g`,
		`ANALYZE purchase.suppliers`,
		`ANALYZE purchase.supplier_payments`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.Seeded(t, owner, "purchase.suppliers")                 // the seed above analysed it
	pgtest.SeedTail(t, owner, tail, "purchase.supplier_payments") // and analysed

	tid := tenant.ID(pgtest.Company(seed, 0))
	// the seed holds what the shapes below claim: a gated company of over 10,000 payments, cancelled ones inside it, a rare status
	var inCompany, cancelled int
	require.NoError(t, owner.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'cancelled') FROM purchase.supplier_payments WHERE tenant_id = $1`, tid.String()).Scan(&inCompany, &cancelled))
	require.GreaterOrEqual(t, inCompany, 10_000)
	require.Greater(t, cancelled, 50)
	require.Less(t, cancelled*10, inCompany)
	var big, medium, small string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'big')::uuid::text, md5($1::text || 'medium')::uuid::text, md5($1::text || 'c0s' || 5)::uuid::text`, seed).Scan(&big, &medium, &small))
	byNumber, byReference := "pay-3901", "UTR-3920" // payments of the seeded company each: its number, its reference
	named := []string{small, medium}                // the suppliers whose name matched the typed text
	// the most suppliers a typed text may name (query.MaxSearchSuppliers: a text that names more is refused): the largest set a read can hold
	capRows, err := owner.Query(ctx, `SELECT md5($1::text || 'c0s' || (2 * k + 1))::uuid::text FROM generate_series(0, $2::int - 1) k`, seed, query.MaxSearchSuppliers)
	require.NoError(t, err)
	atTheCap, err := pgx.CollectRows(capRows, pgx.RowTo[string])
	require.NoError(t, err)
	day := time.Now().UTC().Truncate(24 * time.Hour)

	for _, s := range []struct {
		name, statement, index, cancelled, supplierIndex, keyset string
		desc                                                     bool
		later                                                    map[string]any
	}{
		{"date:desc", "WalkSupplierPaymentsByDateDesc", "idx_purchase_payments_tenant_paid_on", "idx_purchase_payments_cancelled", "idx_purchase_payments_supplier_date", "ROW(paid_on, id) <", true,
			map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"date:asc", "WalkSupplierPaymentsByDateAsc", "idx_purchase_payments_tenant_paid_on", "idx_purchase_payments_cancelled", "idx_purchase_payments_supplier_date", "ROW(paid_on, id) >", false,
			map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"amount:desc", "WalkSupplierPaymentsByAmountDesc", "idx_purchase_payments_tenant_amount", "idx_purchase_payments_cancelled_amount", "idx_purchase_payments_supplier_amount", "ROW(amount_paise, id) <", true,
			map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
		{"amount:asc", "WalkSupplierPaymentsByAmountAsc", "idx_purchase_payments_tenant_amount", "idx_purchase_payments_cancelled_amount", "idx_purchase_payments_supplier_amount", "ROW(amount_paise, id) >", false,
			map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
	} {
		amount := strings.Contains(s.name, "amount")
		// base binds the walk's arguments at their neutral value; a row sets what it asks for. has_residual is what the reader computes: any filter
		// the index does not serve (the date range is the index's own on a date sort)
		base := func(set map[string]any) map[string]any {
			out := map[string]any{"walk_tenant": tid.String(), "walk": "all", "statuses": []string{}, "methods": []string{}, "searching": false,
				"number_prefix": "", "reference_prefix": "", "search_supplier_ids": []string{}, "scan_budget": pagination.ScanBudget, "page_size": 51,
				"cursor_date": pagination.FirstPageTime(s.desc), "cursor_num": pagination.FirstPageNum(s.desc), "cursor_id": uuid.Max.String()}
			if !s.desc {
				out["cursor_id"] = uuid.Nil.String()
			}
			maps.Copy(out, set)
			_, dated := out["paid_from"]
			out["has_residual"] = len(out["statuses"].([]string)) > 0 || len(out["methods"].([]string)) > 0 || out["searching"] == true || (amount && dated)
			return out
		}
		var rows []pgtest.SortGateRow
		// add is one row of the gate: the walk of an index, held to the scan budget and to its own step count. A walk with no residual is held to its
		// page (page_size: a page and its look-ahead row), whatever budget it may spend; a row whose seed spends the budget proves the seed reaches it,
		// and one whose seed matches proves the walk found something within it (matched, not the row it stopped at).
		add := func(name, index string, set map[string]any, spends bool) {
			named := base(set)
			r := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/payments.sql", s.statement), Named: named, Tenant: tid.String(),
				Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{index}, ScanBudget: pagination.ScanBudget, StepsColumn: "scanned",
				PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
					t.Helper()
					found := false
					pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
						found = found || (n.IndexName == index && strings.Contains(n.IndexCond, s.keyset))
					})
					if !found {
						t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", s.keyset, index, plan)
					}
				}}}
			if named["has_residual"] == false {
				r.PageReads = named["page_size"].(int)
			}
			if spends {
				r.ScanAtLeast = pagination.ScanBudget
			} else {
				r.MinMatched = 1
			}
			rows = append(rows, r)
		}
		half := map[string]any{"paid_from": day.AddDate(0, 0, -150), "paid_to": day}
		supplier := func(id string, set map[string]any) map[string]any {
			return mergeSet(set, map[string]any{"walk": "supplier", "walk_supplier": id})
		}
		text := func(q string, ids []string, set map[string]any) map[string]any {
			return mergeSet(set, map[string]any{"searching": true, "number_prefix": strings.ToUpper(q), "reference_prefix": strings.ToLower(q), "search_supplier_ids": ids})
		}
		// the company's list: one walk of the sort's index; its cancelled ones their own index in the same order
		add("the company's list as it opens", s.index, nil, false)
		add("a later page", s.index, s.later, false)
		add("cancelled ones", s.cancelled, map[string]any{"walk": "cancelled"}, false)
		add("unapplied and partly applied", s.index, map[string]any{"statuses": []string{"unapplied", "partly_applied"}}, false)
		add("one method", s.index, map[string]any{"methods": []string{"cash"}}, false)
		add("half the year's payments", s.index, half, false)
		add("cancelled and applied", s.index, map[string]any{"statuses": []string{"cancelled", "applied"}}, false)
		// a supplier's: a walk down its index whatever its size
		add("a small supplier", s.supplierIndex, supplier(small, nil), false)
		add("a medium supplier", s.supplierIndex, supplier(medium, nil), false)
		add("the big supplier", s.supplierIndex, supplier(big, nil), false)
		add("the big supplier's later page", s.supplierIndex, supplier(big, s.later), false)
		add("the big supplier's cancelled ones", s.supplierIndex, supplier(big, map[string]any{"statuses": []string{"cancelled"}}), true)
		add("the big supplier, one method, half the year", s.supplierIndex, supplier(big, mergeSet(half, map[string]any{"methods": []string{"cash"}})), false)
		// a typed text: the number and reference prefixes and the suppliers named are one residual of the company's walk
		add("a number", s.index, text(byNumber, nil, nil), true)
		add("a reference", s.index, text(byReference, nil, nil), true)
		add("a small supplier by name", s.index, text("supplier", []string{small}, nil), true)
		// oldest first the walk starts on the company's first payments, none of these two suppliers': it reads the whole budget before it reaches one
		add("suppliers by name", s.index, text("supplier", named, nil), s.name == "date:asc")
		add("suppliers by name, the big one among them", s.index, text("supplier", append(slices.Clone(named), big), nil), false)
		add("suppliers by name, at the cap of suppliers a text may name", s.index, text("supplier", atTheCap, nil), false)
		add("a number of one supplier", s.supplierIndex, supplier(big, text(byNumber, nil, nil)), true)
		add("a text that matches nothing", s.index, text("zz-nothing", nil, nil), true)
		// the rows of a page are read by id
		ids := make([]string, 51)
		for i := range ids {
			ids[i] = uuid.NewString()
		}
		rows = append(rows, pgtest.SortGateRow{Name: s.name + "/the page's rows by id", Statement: pgtest.ShippedStatement(t, "sql/payments.sql", "ListSupplierPaymentsByIDs"),
			Named: map[string]any{"tenant_id": tid.String(), "ids": ids}, Tenant: tid.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"supplier_payments_pkey", "suppliers_pkey"}})
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, purchasePool(t), rows)
		})
	}
}

// mergeSet is the keys of set over those of more.
func mergeSet(set, more map[string]any) map[string]any {
	out := maps.Clone(more)
	maps.Copy(out, set)
	return out
}
