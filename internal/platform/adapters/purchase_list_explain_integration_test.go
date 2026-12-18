//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — seeds 3,000 leads, 3,000 purchases and 2,000 ledger entries in a few statements as the
//   schema owner, copied from one real row each, for realistic statistics; the repositories write one row at a time.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestPurchaseListStatements_WalkTheirIndex plans each shipped statement of My purchases and of the allowance statement as
// the readers run them (custom plans) beside a realistic table: a company with 2,000 purchases of every state among 1,000 of
// others and 2,000 ledger lines among the declined. Each reads the company's own index in order, with no Seq Scan and no Sort,
// with no filter, a state or kind filter and a search, beside the lead's key and the policy's one by lead: no index is added for these lists.
func TestPurchaseListStatements_WalkTheirIndex(t *testing.T) {
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the tables
	w := newPurchaseWorld(t) // the real rows to copy: a company's purchases and ledger lines
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "platform.lead_account_entries", Where: "true"},
		pgtest.Rows{Table: "platform.lead_purchases", Where: "true"},
		pgtest.Rows{Table: "platform.platform_leads", Where: "true"},
		pgtest.Rows{Table: "platform.unverified_contacts", Where: "true"},
		pgtest.Rows{Table: "platform.lead_accounts", Where: "true"})
	owner := ownerConn(t)
	tenant := w.tenant.String()
	execAll(t, owner, tenant, bulkLeadStatements(3000)...)
	execAll(t, owner, tenant,
		// the company's 2,000 purchases of every state, and 1,000 of other companies
		`INSERT INTO platform.lead_purchases
		   SELECT (jsonb_populate_record(NULL::platform.lead_purchases, to_jsonb(t) || jsonb_build_object(
		     'id', md5('p-' || g)::uuid, 'lead_id', md5('l-' || g)::uuid,
		     'tenant_id', CASE WHEN g <= 2000 THEN $1::uuid ELSE md5('other-' || g % 7)::uuid END,
		     'state', CASE WHEN g % 7 = 0 THEN 'failed' WHEN g % 11 = 0 THEN 'pending' ELSE 'confirmed' END,
		     'failure_code', CASE WHEN g % 7 = 0 THEN 'allowance_exhausted' ELSE '' END,
		     'pricing_mode', CASE WHEN g % 7 = 0 OR g % 11 = 0 THEN NULL ELSE 'complimentary' END,
		     'amount_paisa', CASE WHEN g % 7 = 0 OR g % 11 = 0 THEN NULL ELSE 0 END,
		     'confirmed_at', CASE WHEN g % 7 = 0 OR g % 11 = 0 THEN NULL ELSE timestamptz '2026-12-01' - (g || ' minutes')::interval END,
		     'failed_at', CASE WHEN g % 7 = 0 THEN timestamptz '2026-12-01' - (g || ' minutes')::interval END,
		     'purchased_at', timestamptz '2026-12-01' - (g || ' minutes')::interval,
		     'requested_at', timestamptz '2026-12-01' - (g || ' minutes')::interval))).*
		   FROM platform.lead_purchases t, generate_series(1, 3000) g
		   WHERE t.id = (SELECT id FROM platform.lead_purchases ORDER BY purchased_at LIMIT 1)`,
		// the company's 2,000 ledger lines: free uses, charges and declined requests
		`INSERT INTO platform.lead_account_entries
		   SELECT (jsonb_populate_record(NULL::platform.lead_account_entries, to_jsonb(t) || jsonb_build_object(
		     'id', md5('e-' || g)::uuid, 'tenant_id', $1::uuid, 'purchase_id', md5('p-' || g)::uuid,
		     'kind', CASE WHEN g % 10 = 0 THEN 'declined' WHEN g % 3 = 0 THEN 'charge' ELSE 'complimentary_use' END,
		     'code', CASE WHEN g % 10 = 0 THEN 'allowance_exhausted' ELSE '' END,
		     'amount_paisa', CASE WHEN g % 10 <> 0 AND g % 3 = 0 THEN 50000 ELSE 0 END,
		     'at', timestamptz '2026-12-01' - (g || ' minutes')::interval))).*
		   FROM platform.lead_account_entries t, generate_series(1, 2000) g
		   WHERE t.id = (SELECT id FROM platform.lead_account_entries ORDER BY at LIMIT 1)`)
	sharedPG.Analyze(t, "platform.unverified_contacts", "platform.platform_leads", "platform.lead_purchases", "platform.lead_account_entries")

	conn, err := platformPool(t).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	desc := map[string]any{"cursor_time": pagination.FirstPageTime(true), "cursor_id": uuid.Max.String()}
	asc := map[string]any{"cursor_time": pagination.FirstPageTime(false), "cursor_id": pagination.FirstPageIDAsc}
	type variant struct {
		name string
		with map[string]any
	}
	purchaseVariants := []variant{
		{"unfiltered", nil}, {"state", map[string]any{"states": []string{"confirmed"}}},
		{"tier", map[string]any{"tiers": []string{"standard"}}}, {"search", map[string]any{"q_tokens": []string{"pun"}}},
	}
	entryVariants := []variant{{"unfiltered", nil}, {"kind", map[string]any{"kinds": []string{"charge"}}}}
	var rows []pgtest.SortGateRow
	add := func(file, stmt string, cursor map[string]any, index []string, v variant) {
		named := map[string]any{"tenant": tenant, "page_size": int32(51)}
		for _, m := range []map[string]any{cursor, v.with} {
			for k, val := range m {
				named[k] = val
			}
		}
		rows = append(rows, pgtest.SortGateRow{
			Name: stmt + "/" + v.name, Statement: pgtest.ShippedStatement(t, file, stmt), Named: named, Tenant: tenant,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: index,
		})
	}
	for _, v := range purchaseVariants {
		add("sql/purchases_read.sql", "ListTenantPurchasesNewest", desc, []string{"idx_lp_lead", "idx_lp_tenant_purchased", "platform_leads_pkey"}, v)
		add("sql/purchases_read.sql", "ListTenantPurchasesOldest", asc, []string{"idx_lp_lead", "idx_lp_tenant_purchased", "platform_leads_pkey"}, v)
	}
	for _, v := range entryVariants {
		add("sql/lead_account_entries.sql", "ListAccountEntriesNewest", desc, []string{"idx_lae_tenant_at", "idx_lp_lead", "lead_purchases_pkey", "platform_leads_pkey"}, v)
		add("sql/lead_account_entries.sql", "ListAccountEntriesOldest", asc, []string{"idx_lae_tenant_at", "idx_lp_lead", "lead_purchases_pkey", "platform_leads_pkey"}, v)
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}
