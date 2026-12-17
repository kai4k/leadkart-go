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
)

// AC3b part 3: the supplier payments list (ADR 0089) reads each sort through its own index, one statement per sort. Five
// companies of 6,000 payments each over 200 suppliers (one large, half of company 0's payments), beside a tail of 5,000 small
// companies of one payment each, so one company or one supplier is a small part of the table, as in production. The reader
// plans custom (readList): the neutral arms fold, so the company's list (the first page and a later one) walks the sort's
// index with the keyset in its Index Cond and no sort, and each filter an index does not serve (status, method, a date
// range) is a residual of that walk. One supplier's payments read that supplier's index and sort what it returns, bounded by
// the supplier's payments; a text search is a bitmap over the number, reference and supplier indexes, one sort of the few
// matches. The supplier's name is one probe of the suppliers' primary key per page row. Never a Seq Scan.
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
		// supplier s of company s % 5; the big one of company 0 is md5(seed || 'big')
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 's' || g)::uuid, md5($1::text || (g % 5))::uuid, 'Supplier ' || g, 'other', '29', true, 0, now(), now(), gen_random_uuid()
		   FROM generate_series(0, 999) g
		 UNION ALL
		   SELECT md5($1::text || 'big')::uuid, md5($1::text || 0)::uuid, 'Big supplier', 'other', '29', true, 0, now(), now(), gen_random_uuid()`,
		// payment g of company g % 5; in company 0 half go to the big supplier. One in fifty cancelled; one in four fully on
		// account, one in four fully applied, the rest partly
		`INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise, created_at,
		        created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		   SELECT md5($1::text || 'p' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1,
		          CASE WHEN g % 5 = 0 AND (g / 5) % 2 = 0 THEN md5($1::text || 'big')::uuid ELSE md5($1::text || 's' || (g % 1000))::uuid END,
		          100 + (g * 37) % 5000, (ARRAY['neft', 'rtgs', 'upi', 'cheque', 'cash'])[1 + g % 5], CASE WHEN g % 7 = 0 THEN 'UTR-' || g ELSE '' END,
		          current_date - (g % 300),
		          CASE WHEN g % 4 = 0 OR g % 50 = 3 THEN 100 + (g * 37) % 5000 WHEN g % 4 = 1 THEN 0 ELSE 50 END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 50 = 3 THEN now() END, CASE WHEN g % 50 = 3 THEN 'entered twice' ELSE '' END, CASE WHEN g % 50 = 3 THEN gen_random_uuid() END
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
	var big, small string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'big')::uuid::text, md5($1::text || 's' || 5)::uuid::text`, seed).Scan(&big, &small))
	byNumber, byReference := "pay-3901", "UTR-3920" // one payment of the seeded company each: its number, its reference
	named := []string{small, big}                   // the suppliers whose name matched the typed text
	day := time.Now().UTC().Truncate(24 * time.Hour)

	base := func(desc bool, set map[string]any) map[string]any {
		out := map[string]any{"tenant_id": tid.String(), "methods": []string{}, "statuses": []string{},
			"searching": false, "number_prefix": "", "reference_prefix": "", "search_supplier_ids": nil, "row_limit": 51,
			"cursor_date": pagination.FirstPageTime(desc), "cursor_num": pagination.FirstPageNum(desc), "cursor_id": uuid.Max.String()}
		if !desc {
			out["cursor_id"] = uuid.Nil.String()
		}
		maps.Copy(out, set)
		return out
	}
	probes := []string{"suppliers_pkey"}
	// A text search is an OR of three arms (number, reference, suppliers): a bitmap over their indexes, then one sort of the few matches.
	searchIndexes := []string{"idx_purchase_payments_tenant_number", "idx_purchase_payments_tenant_reference", "idx_purchase_payments_tenant_supplier_created"}
	for _, s := range []struct {
		name, statement, index, cancelled string
		desc                              bool
		later                             map[string]any
	}{
		{"date:desc", "ListSupplierPaymentsByDateDesc", "idx_purchase_payments_tenant_paid_on", "idx_purchase_payments_cancelled", true, map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"date:asc", "ListSupplierPaymentsByDateAsc", "idx_purchase_payments_tenant_paid_on", "idx_purchase_payments_cancelled", false, map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"amount:desc", "ListSupplierPaymentsByAmountDesc", "idx_purchase_payments_tenant_amount", "idx_purchase_payments_cancelled", true, map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
		{"amount:asc", "ListSupplierPaymentsByAmountAsc", "idx_purchase_payments_tenant_amount", "idx_purchase_payments_cancelled", false, map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
	} {
		st := pgtest.ShippedStatement(t, "sql/payments.sql", s.statement)
		var rows []pgtest.SortGateRow
		for _, c := range []struct {
			name    string
			args    map[string]any
			indexes []string // besides the probes
			sorts   int
			bound   string
		}{
			{"the company's list as it opens", base(s.desc, nil), []string{s.index}, 0, ""},
			{"a later page", base(s.desc, s.later), []string{s.index}, 0, ""},
			{"one supplier", base(s.desc, map[string]any{"supplier_id": small}), []string{"idx_purchase_payments_tenant_supplier_created"}, 1, "one supplier's payments"},
			{"cancelled ones", base(s.desc, map[string]any{"statuses": []string{"cancelled"}}), []string{s.cancelled}, 1, "the company's cancelled payments"},
			{"unapplied and partly applied", base(s.desc, map[string]any{"statuses": []string{"unapplied", "partly_applied"}}), []string{s.index}, 0, ""},
			{"one method", base(s.desc, map[string]any{"methods": []string{"cash"}}), []string{s.index}, 0, ""},
			{"half the year's payments", base(s.desc, map[string]any{"paid_from": day.AddDate(0, 0, -150), "paid_to": day}), []string{s.index}, 0, ""},
			{"a number", base(s.desc, map[string]any{"searching": true, "number_prefix": strings.ToUpper(byNumber), "reference_prefix": strings.ToLower(byNumber)}), searchIndexes, 1, "the payments the text matches"},
			{"a reference", base(s.desc, map[string]any{"searching": true, "number_prefix": strings.ToUpper(byReference), "reference_prefix": strings.ToLower(byReference)}), searchIndexes, 1, "the payments the text matches"},
			{"a small supplier by name", base(s.desc, map[string]any{"searching": true, "number_prefix": "SUPPLIER", "reference_prefix": "supplier", "search_supplier_ids": []string{small}}), searchIndexes, 1, "the payments the text matches"},
			// the text names the large supplier too, half of the company's payments: the sort's index is walked in order and stops at the page
			{"a large supplier by name", base(s.desc, map[string]any{"searching": true, "number_prefix": "SUPPLIER", "reference_prefix": "supplier", "search_supplier_ids": named}), []string{s.index}, 0, ""},
		} {
			rows = append(rows, pgtest.SortGateRow{Name: s.name + "/" + c.name, Statement: st, Named: c.args, Tenant: tid.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: append(slices.Clone(c.indexes), probes...), WantSorts: c.sorts, SortBound: c.bound})
		}
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, purchasePool(t), rows)
		})
	}
}
