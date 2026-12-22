//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; the import log's router stops with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.
//
// arch-test:http-justified — the http.Client is the CLI's own (client.New), pointed at the fixture's
// httptest.NewServer over the real public chain (newE2EChainFixtureOf); only its password sign-in is
// answered in-process (operatorSignIn), every other request crosses the full middleware chain.
//
// arch-test:raw-sql-reason — which openings the receivable scan stamped is read off Orders' own
// tables as the database owner: no API answers an alert stamp by the opening's kind.

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersjobs "github.com/leadkart/leadkart-go/internal/orders/app/jobs"
)

// Lane OA (owner 2026-12-14): an Open bills sheet with on-account receipts and payments, with a number and
// without, and bills without a number, lands through the real API. The receivables run past one chunk
// (Customers = bulkimport.MaxRows), and the numbered receipt is repeated under another key as the last row,
// in the second chunk. The dry run answers every row as the commit does; the on-account entries land as
// credits (kind on_account), the bills without a number incomplete with bill_number missing (both of one
// customer), and the repeat is to fix, clashes_with on bill_number naming the first row on both passes (the
// commit names its record too). The receivable scan then alerts the overdue opening bills, never an
// on-account receipt (a payment against one: TestE2E_OpeningReceivablePayments_RefusesAnOnAccountReceipt).
func TestE2E_WorkbookImport_OnAccountEntriesAndBillsWithoutANumber(t *testing.T) {
	t.Parallel()
	f, company := newWorkbookWorld(t)
	runImportLog(t, f, companyPolicyHandlers(f.Pool)...)
	tx := pg.NewTransactor(f.Pool)
	inventory := inventoryadapters.NewPolicyReplicaRepository(f.Pool, tx)
	waitFor(t, "the seeded policy in Inventory's replica", func() bool {
		v, err := inventory.ReadPolicy(t.Context(), tenant.ID(company.TenantID))
		return err == nil && v.Version == 1 && len(v.Policy.Tax.GSTRates) == 4
	})
	path := workbooktest.Write(t, workbooktest.Build(20261215, workbooktest.Size{
		Suppliers: 2, Products: 2, BatchesPerProduct: 1, Customers: bulkimport.MaxRows, BillsPerParty: 1, OnAccount: true,
	}))
	im := newImporter(t, f, company, path)
	bills := im.sheet(t, "Open bills")
	receivables := kindOf(t, bills, string(bulkimport.KindOpeningReceivables))
	var taken []string
	for _, r := range bills.Rows {
		if takes(receivables, r) {
			taken = append(taken, r.Members["source_key"])
		}
	}
	if first, repeat := slices.Index(taken, workbooktest.KeyOnAccountReceipt), slices.Index(taken, workbooktest.KeyOnAccountRepeat); first < 0 ||
		first >= bulkimport.MaxRows || repeat < bulkimport.MaxRows {
		t.Fatalf("the receipt is receivable %d and its repeat %d of %d: want the first in the first chunk, the repeat in the second", first+1, repeat+1, len(taken))
	}

	dry, dryLanded := im.run(t, true)
	commit, landed := im.run(t, false)
	for _, s := range im.book.Sheets {
		for _, k := range s.Sheet.Kinds {
			line := lineOf(s.Sheet.Name, k.Kind)
			if dry[line] != commit[line] {
				t.Errorf("%s: the dry run answered %+v, the commit %+v", line, dry[line], commit[line])
			}
			wantForetold(t, line, dryLanded.answersOf(t, s, k), landed.answersOf(t, s, k))
		}
	}

	noNumber := completeness.GapsOf(completeness.KindOpeningReceivable, []string{"bill_number"})
	notApplicable := []completeness.Note{{Field: "due_date", Code: "not_applicable", Original: "2026-04-14"},
		{Field: "bill_amount", Code: "not_applicable", Original: "900"}}
	for _, w := range []struct {
		kind  bulkimport.Kind
		key   string
		state bulkimport.State
		gaps  []completeness.Gap
		notes []completeness.Note
	}{
		{bulkimport.KindOpeningReceivables, workbooktest.KeyOnAccountReceipt, bulkimport.StateCreated, nil, nil},
		{bulkimport.KindOpeningReceivables, workbooktest.KeyOnAccountReceiptNoNumber, bulkimport.StateCreated, nil, nil},
		{bulkimport.KindOpeningReceivables, workbooktest.KeyBillNoNumber, bulkimport.StateIncomplete, noNumber, nil},
		{bulkimport.KindOpeningReceivables, workbooktest.KeyBillNoNumberAgain, bulkimport.StateIncomplete, noNumber, nil},
		{bulkimport.KindOpeningPayables, workbooktest.KeyOnAccountPayment, bulkimport.StateCreated, nil, notApplicable},
		{bulkimport.KindOpeningPayables, workbooktest.KeyOnAccountPaymentNoNumber, bulkimport.StateCreated, nil, nil},
		{bulkimport.KindOpeningPayables, workbooktest.KeySupplierBillNoNumber, bulkimport.StateIncomplete, noNumber, nil},
	} {
		for pass, rows := range map[string]landedRows{"dry run": dryLanded, "commit": landed} {
			answers := rows[string(w.kind)][w.key]
			if len(answers) != 1 {
				t.Fatalf("%s of %s %s: %d answers, want 1", pass, w.kind, w.key, len(answers))
			}
			l := answers[0]
			if l.State != w.state || !slices.EqualFunc(l.MissingFields, w.gaps, gapEqual) || !slices.Equal(l.Notes, w.notes) || len(l.Reasons) != 0 {
				t.Errorf("%s of %s %s = %+v, want %s missing %v noted %v", pass, w.kind, w.key, l, w.state, w.gaps, w.notes)
			}
		}
	}
	first := bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: workbooktest.KeyOnAccountReceipt}
	for pass, rows := range map[string]landedRows{"dry run": dryLanded, "commit": landed} {
		answers := rows[string(bulkimport.KindOpeningReceivables)][workbooktest.KeyOnAccountRepeat]
		l := answers[len(answers)-1]
		i := slices.IndexFunc(l.Reasons, func(r bulkimport.Reason) bool {
			return r.Code == bulkimport.CodeClashesWith && r.Field == "bill_number"
		})
		if l.State != bulkimport.StateToFix || i < 0 || l.Reasons[i].Ref == nil || *l.Reasons[i].Ref != first {
			t.Errorf("%s of %s = %+v, want to_fix clashes_with on bill_number naming %+v", pass, workbooktest.KeyOnAccountRepeat, l, first)
			continue
		}
		if made := l.Reasons[i].RecordID != ""; made != (pass == "commit") {
			t.Errorf("%s of %s names record %q: only the commit names the record it made", pass, workbooktest.KeyOnAccountRepeat, l.Reasons[i].RecordID)
		}
	}

	// The scan alerts on the company's business day: the opening bills are long overdue, an on-account
	// receipt never is.
	orders := ordersadapters.NewPolicyReplicaRepository(f.Pool, tx)
	waitFor(t, "the seeded policy in Orders' replica", func() bool {
		v, err := orders.ReadPolicy(t.Context(), tenant.ID(company.TenantID))
		return err == nil && v.Version >= 1
	})
	scanner := ordersjobs.NewScanner(ordersadapters.NewReceivableScanRepository(f.Pool, tx), orders, silentLogger(), time.Now)
	if n, err := scanner.ScanTenant(t.Context(), uuid.MustParse(company.TenantID)); err != nil || n == 0 {
		t.Fatalf("the receivable scan raised %d alerts, %v: want the overdue opening bills alerted", n, err)
	}
	alerted := map[string]int{}
	ownerDo(t, f.Pool, func(conn *pgx.Conn) error {
		rows, err := conn.Query(t.Context(), `SELECT o.kind, count(r.alert_tier)::int
			FROM orders.opening_receivables o
			LEFT JOIN orders.receivables r ON r.tenant_id = o.tenant_id AND r.document_kind = 'opening' AND r.document_id = o.id
			WHERE o.tenant_id = $1 GROUP BY o.kind`, company.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			var n int
			if err := rows.Scan(&kind, &n); err != nil {
				return err
			}
			alerted[kind] = n
		}
		return rows.Err()
	})
	if _, ok := alerted["on_account"]; !ok || alerted["on_account"] != 0 || alerted["bill"] == 0 {
		t.Errorf("alerted openings by kind = %v, want the bills alerted and never an on-account receipt", alerted)
	}

}

// gapEqual is two gaps naming the same field and blocks.
func gapEqual(a, b completeness.Gap) bool {
	return a.Field == b.Field && slices.Equal(a.Blocks, b.Blocks)
}
