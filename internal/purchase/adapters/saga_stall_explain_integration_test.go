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
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// Each count reads only the documents still pending, from its partial index, without touching the table: an
// Index Only Scan, never a scan of the history (5 companies of 5,000 settled documents each, a few pending
// among them, beside 5,000 companies of one document).
func TestSagaStallPG_PlanReadsOnlyThePendingIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	lines := reachableLines(t)
	tables := []string{"goods_receipts", "debit_notes"}
	tail := pgtest.Tail{Seed: "st", From: 5, To: 5004, Each: 1, Like: pgtest.Company("st", 0)}
	var seeded []pgtest.Rows
	for _, table := range tables {
		seeded = append(seeded, pgtest.Rows{Table: "purchase." + table, Where: `tenant_id IN (SELECT md5('st' || g)::uuid FROM generate_series(0, 4) g)`}, tail.Rows("purchase."+table))
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// one document in 500 still pending, half of those past the stall bound; each carries the lines the product
	// writes (review ops M-6), built by the aggregates: a medicine line (taken into a batch once received) and an
	// expiry return of the batch
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO purchase.goods_receipts (id, tenant_id, number_seq, supplier_id, supplier_ref, received_on, billing, lines, version, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('st' || (g % 5))::uuid, g, md5('sup' || (g % 200))::uuid, 'CH-' || g, current_date, 'unbilled',
		          CASE WHEN g % 500 = 0 THEN $1::jsonb ELSE $2::jsonb END, 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 500 = 0 THEN 'pending' ELSE 'received' END, now() - ((g % 10) || ' minutes')::interval - (g || ' seconds')::interval
		   FROM generate_series(1, 25000) g`, []any{lines.pendingReceipt, lines.receivedReceipt}},
		{`INSERT INTO purchase.debit_notes (id, tenant_id, number_seq, supplier_id, reason, lines, taxable_paise, cgst_paise, sgst_paise, amount_paise, unapplied_paise, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('st' || (g % 5))::uuid, g, md5('sup' || (g % 200))::uuid,
		          'expired', $1::jsonb, $2, $3, $4, $5, CASE WHEN g % 500 = 0 THEN 0 ELSE $6::bigint END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 500 = 0 THEN 'pending' ELSE 'issued' END, now() - ((g % 10) || ' minutes')::interval - (g || ' seconds')::interval
		   FROM generate_series(1, 25000) g`, []any{lines.note, lines.noteTaxable, lines.noteCGST, lines.noteSGST, lines.noteAmount, lines.noteCredit}},
	} {
		_, err = owner.Exec(ctx, q.sql, q.args...)
		require.NoError(t, err)
	}
	// only reachable documents (review ops M-6): every receipt took goods on a line, every note debits a line,
	// and a pending note returns goods (its line names the batch)
	var unreachable int
	require.NoError(t, owner.QueryRow(ctx, `SELECT
	    (SELECT count(*) FROM purchase.goods_receipts WHERE tenant_id IN (SELECT md5('st' || g)::uuid FROM generate_series(0, 4) g)
	       AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(lines) l WHERE (l->>'received_qty')::bigint > 0))
	  + (SELECT count(*) FROM purchase.debit_notes WHERE tenant_id IN (SELECT md5('st' || g)::uuid FROM generate_series(0, 4) g)
	       AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(lines) l WHERE (l->>'qty')::bigint > 0
	                       AND (status <> 'pending' OR l ? 'batch_id')))`).Scan(&unreachable))
	require.Zero(t, unreachable, "the plan gate seeds documents the product never writes")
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

// seededLines are the JSON lines (and the note's amounts) the plan gate's documents carry.
type seededLines struct {
	pendingReceipt, receivedReceipt, note                   []byte
	noteTaxable, noteCGST, noteSGST, noteAmount, noteCredit int64
}

// reachableLines builds the lines through the aggregates, so the seeded documents are ones the product writes: a
// receipt's medicine line before and after Inventory took it into a batch, and the expiry return of that batch.
func reachableLines(t *testing.T) seededLines {
	t.Helper()
	tid, actor, supplier := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String()), ids.NewV7().String()
	now := time.Now().UTC()
	grn, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: tid, NumberSeq: 1, Actor: actor,
		SupplierID: supplier, SupplierRef: "CH-1", ReceivedOn: now, Now: now,
		Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineProduct, ItemID: ids.NewV7().String(), Description: "Paracetamol 650 mg",
			HSN: "30049099", GSTRateBps: 500, BatchNumber: "PCM-2611", MfgDate: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
			ExpiryDate: time.Date(2028, 10, 31, 0, 0, 0, 0, time.UTC), MRPPaise: 3_500, RatePaise: 2_100, ReceivedQty: 200, FreeQty: 20}}})
	require.NoError(t, err)
	pending, err := json.Marshal(grn.Lines())
	require.NoError(t, err)
	batchID := ids.NewV7().String()
	require.NoError(t, grn.Confirm([]goodsreceipt.BatchOfLine{{LineNo: 1, BatchID: batchID}}, now))
	received, err := json.Marshal(grn.Lines())
	require.NoError(t, err)
	l := grn.Lines()[0]
	note, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: tid, NumberSeq: 1, Actor: actor,
		SupplierID: supplier, Reason: debitnote.ReasonExpired, Now: now,
		Lines: []debitnote.LineInput{{ProductID: l.ItemID, BatchID: batchID, GRNID: grn.ID().String(), GRNLineNo: 1,
			Description: l.Description, HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: 20, RatePaise: l.RatePaise, CGSTPaise: 1_050, SGSTPaise: 1_050}}})
	require.NoError(t, err)
	noteLines, err := json.Marshal(note.Lines())
	require.NoError(t, err)
	cgst, sgst, _ := note.Heads()
	taxable, amount := note.Taxable(), note.Amount()
	require.NoError(t, note.Issue(now)) // Inventory took the batch back: the note holds its credit
	return seededLines{pendingReceipt: pending, receivedReceipt: received, note: noteLines, noteTaxable: taxable, noteCGST: cgst, noteSGST: sgst,
		noteAmount: amount, noteCredit: note.UnappliedPaise()}
}
