//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the saga stall counts (leadkart.saga.stalled) are planned as the
// platform, with realistic statistics, under a custom and a generic plan.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — seeds thousands of documents per table in one statement as the schema owner (FK
// triggers off: the plan, not the document graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Each count reads only the documents still pending, from its partial index, without touching the table: an
// Index Only Scan, never a scan of the history (5 companies of 5,000 settled documents each, a few pending
// among them, beside 5,000 companies of one document).
func TestSagaStallPG_PlanReadsOnlyThePendingIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tables := []string{"goods_receipts", "debit_notes"}
	tail := pgtest.Tail{Seed: "st", From: 5, To: 5004, Each: 1, Like: pgtest.Company("st", 0)}
	var seeded []pgtest.Rows
	for _, table := range tables {
		seeded = append(seeded, pgtest.Rows{Table: "purchase." + table, Where: `tenant_id IN (SELECT md5('st' || g)::uuid FROM generate_series(0, 4) g)`}, tail.Rows("purchase."+table))
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// one document in 500 still pending, half of those past the stall bound
	for _, q := range []string{
		`INSERT INTO purchase.goods_receipts (id, tenant_id, number_seq, supplier_id, supplier_ref, received_on, billing, lines, version, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('st' || (g % 5))::uuid, g, md5('sup' || (g % 200))::uuid, 'CH-' || g, current_date, 'unbilled', '[]'::jsonb, 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 500 = 0 THEN 'pending' ELSE 'received' END, now() - ((g % 10) || ' minutes')::interval - (g || ' seconds')::interval
		   FROM generate_series(1, 25000) g`,
		`INSERT INTO purchase.debit_notes (id, tenant_id, number_seq, supplier_id, reason, lines, taxable_paise, amount_paise, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('st' || (g % 5))::uuid, g, md5('sup' || (g % 200))::uuid,
		          CASE WHEN g % 500 = 0 THEN 'expired' ELSE 'short' END, '[]'::jsonb, 100, 100,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 500 = 0 THEN 'pending' ELSE 'issued' END, now() - ((g % 10) || ' minutes')::interval - (g || ' seconds')::interval
		   FROM generate_series(1, 25000) g`,
	} {
		_, err = owner.Exec(ctx, q)
		require.NoError(t, err)
	}
	prefixed := make([]string, len(tables))
	for i, table := range tables {
		prefixed[i] = "purchase." + table
	}
	pgtest.SeedTail(t, owner, tail, prefixed...)
	for _, table := range prefixed { // an index-only read needs the visibility map a live table's vacuum keeps
		_, err = owner.Exec(ctx, `VACUUM ANALYZE `+table)
		require.NoError(t, err)
	}

	cutoff := time.Now().Add(-5 * time.Minute).UTC()
	for _, c := range []struct{ name, index string }{
		{"CountStalledGoodsReceipts", "idx_purchase_grn_pending_requested"},
		{"CountStalledDebitNotes", "idx_purchase_dn_pending_requested"},
	} {
		st := pgtest.ShippedStatement(t, "sql/saga_stall.sql", c.name)
		args := st.Args(t, nil, map[string]any{"cutoff": cutoff})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionPlatformLocal(t, ctx, dbtx)
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			require.Equal(t, []string{c.index}, pgtest.IndexNames(got), "%s %s plan reads another index:\n%s", c.name, mode, got)
			require.Contains(t, got, `"Node Type": "Index Only Scan"`, "%s %s plan reads the table:\n%s", c.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table:\n%s", c.name, mode, got)
		}
	}
}
