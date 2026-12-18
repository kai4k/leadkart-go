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

// AC3b part 3: the supplier payments list (ADR 0089) reads each sort through its own index, one statement family per read, and never sorts
// a multi-page set (sections 6 and 7). The gated company holds 15,000 payments over 200 suppliers: one big (half of them), one medium (a
// twenty-fifth), the rest small; beside it four companies of 3,750 payments and a tail of 5,000 small companies of one payment each, so one
// company or one supplier is a small part of the table, as in production. The reader plans custom (readList): the neutral arms fold, so
// the company's list (the first page and a later one) walks the sort's index with the keyset in its Index Cond and no sort, its cancelled
// payments (a rare status) their own partial index in the sort's order; a supplier's payments, and those of the suppliers a text names, are
// a seek walk per supplier down its (tenant, supplier, sort key, id) index with one bounded sort of the walked keys, at any supplier size;
// the number and reference key reads are each bounded by key_limit. Never a Seq Scan, never a Sort the gate does not bound (SortBound).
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
	// the most suppliers a typed text may name (query.MaxSearchSuppliers: a text that names more is refused, so no read walks more suppliers
	// than this, however many a company has): the walks of the largest set a read can hold
	capRows, err := owner.Query(ctx, `SELECT md5($1::text || 'c0s' || (2 * k + 1))::uuid::text FROM generate_series(0, $2::int - 1) k`, seed, query.MaxSearchSuppliers)
	require.NoError(t, err)
	atTheCap, err := pgx.CollectRows(capRows, pgx.RowTo[string])
	require.NoError(t, err)
	day := time.Now().UTC().Truncate(24 * time.Hour)

	base := func(desc bool, set map[string]any) map[string]any {
		out := map[string]any{"tenant_id": tid.String(), "methods": []string{}, "statuses": []string{}, "row_limit": 51,
			"cursor_date": pagination.FirstPageTime(desc), "cursor_num": pagination.FirstPageNum(desc), "cursor_id": uuid.Max.String()}
		if !desc {
			out["cursor_id"] = uuid.Nil.String()
		}
		maps.Copy(out, set)
		return out
	}
	// each page row's supplier name and the page's rows by key are probes after the cut
	probes := []string{"suppliers_pkey"}
	const onePage = "one page of each supplier's walk"
	const textBound = "at most scan_cap index rows of each key range (key_limit kept) and one page of each matched supplier's walk"
	for _, s := range []struct {
		name, suffix, index, cancelled, supplierIndex string
		desc                                          bool
		later                                         map[string]any
	}{
		{"date:desc", "ByDateDesc", "idx_purchase_payments_tenant_paid_on", "idx_purchase_payments_cancelled", "idx_purchase_payments_supplier_date", true,
			map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"date:asc", "ByDateAsc", "idx_purchase_payments_tenant_paid_on", "idx_purchase_payments_cancelled", "idx_purchase_payments_supplier_date", false,
			map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"amount:desc", "ByAmountDesc", "idx_purchase_payments_tenant_amount", "idx_purchase_payments_cancelled_amount", "idx_purchase_payments_supplier_amount", true,
			map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
		{"amount:asc", "ByAmountAsc", "idx_purchase_payments_tenant_amount", "idx_purchase_payments_cancelled_amount", "idx_purchase_payments_supplier_amount", false,
			map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
	} {
		var rows []pgtest.SortGateRow
		op := ">"
		if s.desc {
			op = "<"
		}
		keyset := "ROW(paid_on, id) " + op + " " // the walk's keyset in the Index Cond: the read stops at the page
		if strings.Contains(s.name, "amount") {
			keyset = "ROW(amount_paise, id) " + op + " "
		}
		// a walk or a seek walk is held to main's page harness (requirePage): its index (exactly), the keyset in the Index Cond, an Index
		// Scan in page order, a LIMIT 1 seek per supplier, a recursive walk of at most a page of steps, no residual Filter, the supplier's
		// name and the page's rows by key probes; the shapes that carry a residual filter (a status, a method, a date range) are LF-SB debt
		pageShape := func(statement, name string, index string, shape shape, terms ...string) func(testing.TB, pgtest.PlanMode, string) {
			r := reads{index: append([]string{byTenant, keyset}, terms...), "suppliers_pkey": {"id = "}}
			if shape == seek {
				r["supplier_payments_pkey"] = []string{"id = "}
			}
			tc := listCase{name: s.name + "/" + name, stmt: statement, reads: r, shape: shape}
			return func(t testing.TB, mode pgtest.PlanMode, plan string) {
				tc := tc
				tc.name += " (" + string(mode) + ")"
				requirePage(t, tc, plan)
			}
		}
		add := func(statement, name string, args map[string]any, indexes []string, sorts int, bound string) *pgtest.SortGateRow {
			if sorts > 0 {
				indexes = append(slices.Clone(indexes), "supplier_payments_pkey") // the page's rows read back by key
			}
			row := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/payments.sql", statement), Named: args,
				Tenant: tid.String(), Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: append(slices.Clone(indexes), probes...), WantSorts: sorts, SortBound: bound, MinRows: 1}
			if sorts > 0 {
				row.SortRows = pgtest.SortRowsCeiling
			}
			rows = append(rows, row)
			return &rows[len(rows)-1]
		}
		// a typed text: two key arms (number, reference) under the scan cap and the named suppliers' walks
		search := func(r *pgtest.SortGateRow, parties int) {
			r.SortRows = 0
			r.Search = &pgtest.CappedSearch{Arms: 2, ScanCap: query.MaxSearchScan, KeyLimit: query.MaxSearchKeys, Parties: parties, MaxParties: query.MaxSearchSuppliers}
		}
		company, ofSuppliers, matching := "ListSupplierPayments"+s.suffix, "ListSupplierPaymentsOfSuppliers"+s.suffix, "ListSupplierPaymentsMatching"+s.suffix
		// the company's list: one walk of the sort's index, no Sort; its cancelled ones their own index in the same order
		add(company, "the company's list as it opens", base(s.desc, nil), []string{s.index}, 0, "").PlanChecks = append([]func(testing.TB, pgtest.PlanMode, string){}, pageShape(company, "opens", s.index, walk))
		add(company, "a later page", base(s.desc, s.later), []string{s.index}, 0, "").PlanChecks = append([]func(testing.TB, pgtest.PlanMode, string){}, pageShape(company, "later", s.index, walk))
		add(company, "cancelled ones", base(s.desc, map[string]any{"statuses": []string{"cancelled"}}), []string{s.cancelled}, 0, "").PlanChecks = append([]func(testing.TB, pgtest.PlanMode, string){}, pageShape(company, "cancelled", s.cancelled, walk))
		add(company, "unapplied and partly applied", base(s.desc, map[string]any{"statuses": []string{"unapplied", "partly_applied"}}), []string{s.index}, 0, "")
		add(company, "one method", base(s.desc, map[string]any{"methods": []string{"cash"}}), []string{s.index}, 0, "")
		add(company, "half the year's payments", base(s.desc, map[string]any{"paid_from": day.AddDate(0, 0, -150), "paid_to": day}), []string{s.index}, 0, "")
		// a supplier's: a seek walk down its index whatever its size
		for _, c := range []struct {
			name string
			id   string
			set  map[string]any
		}{
			{"a small supplier", small, nil},
			{"a medium supplier", medium, nil},
			{"the big supplier", big, nil},
			{"the big supplier's later page", big, s.later},
			{"the big supplier's cancelled ones", big, map[string]any{"statuses": []string{"cancelled"}}},
			{"the big supplier, one method, half the year", big, map[string]any{"methods": []string{"cash"}, "paid_from": day.AddDate(0, 0, -150), "paid_to": day}},
		} {
			add(ofSuppliers, c.name, base(s.desc, mergeSet(c.set, map[string]any{"supplier_ids": []string{c.id}})), []string{s.supplierIndex}, 1, onePage)
		}
		// a typed text: the number and reference key reads (at most key_limit each) and the named suppliers' walks
		textIndexes := []string{"idx_purchase_payments_tenant_number", "idx_purchase_payments_tenant_reference", s.supplierIndex}
		text := func(q string, set map[string]any) map[string]any {
			return base(s.desc, mergeSet(set, map[string]any{"number_prefix": strings.ToUpper(q), "reference_prefix": strings.ToLower(q), "key_limit": query.MaxSearchKeys, "scan_cap": query.MaxSearchScan, "exact_only": false, "search_supplier_ids": []string{}}))
		}
		search(add(matching, "a number", text(byNumber, nil), textIndexes, 1, textBound), 0)
		search(add(matching, "a reference", text(byReference, nil), textIndexes, 1, textBound), 0)
		search(add(matching, "a small supplier by name", text("supplier", map[string]any{"search_supplier_ids": []string{small}}), textIndexes, 1, textBound), 1)
		search(add(matching, "suppliers by name", text("supplier", map[string]any{"search_supplier_ids": named}), textIndexes, 2, textBound), len(named))
		search(add(matching, "suppliers by name, the big one among them", text("supplier", map[string]any{"search_supplier_ids": append(slices.Clone(named), big)}), textIndexes, 2, textBound), len(named)+1)
		search(add(matching, "suppliers by name, at the cap of suppliers a text may name", text("supplier", map[string]any{"search_supplier_ids": atTheCap}), textIndexes, 1, textBound), len(atTheCap))
		search(add(matching, "a number of one supplier", text(byNumber, map[string]any{"supplier_id": big}), textIndexes, 1, textBound), 0)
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
