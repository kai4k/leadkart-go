//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-justified — the proofs read rows of three modules (Orders opening receivables,
// Purchase opening payables, the imports ledger and inbox) as the database owner, and install a
// failing trigger on purchase.opening_payables: a real failure of the supplier side, to prove a
// chunk's receivables and payables share one transaction.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The workbook's Open bills sheet (workbook importer Task 10) through the real public chain and
// Postgres: POST /api/v1/orders/opening-bills/bulk posts customers' open bills as Orders opening
// receivables and suppliers' as Purchase opening payables, after the Customers and Suppliers sheets
// landed their parties.

const openingBillsBulkPath = "/api/v1/orders/opening-bills/bulk"

// openingBillsWorld is a fresh company with CRM, Orders, Purchase and the imports module wired as
// cmd/api wires them, whose customer C1 (an account on 30 days) and supplier S1 (15 days) earlier
// imports landed.
type openingBillsWorld struct {
	*customersWorld
	customerC1, supplierS1 string
}

func newOpeningBillsWorld(t *testing.T, prefix string) *openingBillsWorld {
	t.Helper()
	var orders ordersapp.Application
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, w identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		imports := wireImports(depsOf(pool, time.Now))
		deps := importDeps{Ledger: importLedger(imports), Budget: w.BulkImport}
		orders = wireOrders(depsOf(pool, nil), deps)
		return wireCrm(depsOf(pool, time.Now)), orders, []serverOption{withImports(imports), withPurchase(wirePurchase(depsOf(pool, time.Now), deps))}
	})
	cw := &customersWorld{f: f, owner: f.registerAndLogin(t, prefix), orders: orders,
		headers: map[string]string{"X-Forwarded-For": "198.51.100.18"}}
	w := &openingBillsWorld{customersWorld: cw}
	customers := cw.commit(t, uuid.New(), orderscommand.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", TermsDays: "30"})
	suppliers := sendSuppliers(t, f, cw.owner.AccessToken, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: uuid.New(), FileName: "suppliers.xlsx", LastChunk: true,
		Rows: []purchasecommand.ImportSupplierRow{{Key: "S1", Name: "Medisun Labs", State: "27", PaymentTermsDays: "15"}},
	})
	if customers.Results[0].ID == "" || suppliers.Results[0].ID == "" {
		t.Fatalf("parties did not land: customers %+v, suppliers %+v", customers.Results, suppliers.Results)
	}
	w.customerC1, w.supplierS1 = customers.Results[0].ID, suppliers.Results[0].ID
	return w
}

func (w *openingBillsWorld) send(t *testing.T, dryRun bool, importID uuid.UUID, rows ...orderscommand.ImportOpeningBillRow) httpResp {
	t.Helper()
	h := map[string]string{"X-Command-Id": uuid.NewString()}
	for k, v := range w.headers {
		h[k] = v
	}
	return w.f.doWithHeaders(t, http.MethodPost, openingBillsBulkPath, w.owner.AccessToken, bulkimport.LandingRequest[orderscommand.ImportOpeningBillRow]{
		DryRun: dryRun, ImportID: importID, FileName: "open-bills.xlsx", LastChunk: true, Rows: rows,
	}, h)
}

func (w *openingBillsWorld) commit(t *testing.T, importID uuid.UUID, rows ...orderscommand.ImportOpeningBillRow) landedAnswer {
	t.Helper()
	r := w.send(t, false, importID, rows...)
	w.f.wantStatus(t, "commit", r, http.StatusOK)
	return decodeInto[landedAnswer](t, r.body)
}

// mixedChunk is a customer's bill, a supplier's bill, a customer's opening credit and a bill of a
// customer no import landed.
func mixedChunk() []orderscommand.ImportOpeningBillRow {
	return []orderscommand.ImportOpeningBillRow{
		{Key: "C1|INV-88", PartyKind: "Customer", PartyKey: "C1", BillNumber: "INV-88", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"},
		{Key: "S1|PB-7", PartyKind: "Supplier", PartyKey: "S1", BillNumber: "PB-7", BillDate: "2026-03-01", OpenAmount: "1200"},
		{Key: "C1#difference", PartyKind: "Customer", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-12-09", OpenAmount: "-500"},
		{Key: "C9|INV-1", PartyKind: "Customer", PartyKey: "C9", BillNumber: "INV-1", BillDate: "2026-04-01", OpenAmount: "100"},
	}
}

// A dry run answers every row and writes nothing; the commit posts the customer's bill and credit as
// opening receivables (the bill due after the account's 30 days) and the supplier's bill as an opening
// payable (due after its 15 days), holds the bill of the customer no import landed (waiting for it), and
// records one event; a rerun of the workbook posts nothing twice.
func TestE2E_OpeningBillsBulk_PostsReceivablesAndPayablesOnce(t *testing.T) {
	w := newOpeningBillsWorld(t, "openbills")

	dry := w.send(t, true, uuid.Nil, mixedChunk()...)
	w.f.wantStatus(t, "dry run", dry, http.StatusOK)
	d := decodeInto[landedAnswer](t, dry.body)
	if got := landedStates(d.Results); d.ImportID == uuid.Nil || got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated ||
		got[2] != bulkimport.StateCreated || got[3] != bulkimport.StateToFix {
		t.Fatalf("dry run = %s", dry.body)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.opening_receivables WHERE import_id = $1`, d.ImportID); n != 0 {
		t.Fatalf("a dry run posted %d receivables", n)
	}

	res := w.commit(t, d.ImportID, mixedChunk()...)
	if got := landedStates(res.Results); got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated ||
		got[2] != bulkimport.StateCreated || got[3] != bulkimport.StateToFix {
		t.Fatalf("states = %v", got)
	}
	want := bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Field: "party_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C9"}}
	if r := res.Results[3].Reasons; len(r) != 1 || r[0].Code != want.Code || r[0].Field != want.Field || r[0].Ref == nil || *r[0].Ref != *want.Ref {
		t.Fatalf("C9 reasons = %+v, want %+v", r, want)
	}

	get := w.f.doWithHeaders(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+res.Results[0].ID, w.owner.AccessToken, nil, w.headers)
	w.f.wantStatus(t, "GET opening receivable", get, http.StatusOK)
	inv := decodeInto[ordersports.OpeningReceivableDto](t, get.body)
	if inv.CustomerLeadID != w.customerC1 || inv.Kind != "bill" || inv.Number != "INV-88" || inv.DueOn != "2026-05-10" ||
		inv.TermsDays != 30 || inv.OpenPaise != 250000 || inv.BillAmountPaise == nil || *inv.BillAmountPaise != 300000 ||
		inv.ImportID != d.ImportID.String() {
		t.Fatalf("opening receivable = %s", get.body)
	}
	var supplierID, kind string
	var dueOn time.Time
	var outstanding int64
	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		return conn.QueryRow(t.Context(), `SELECT supplier_id::text, kind, due_on, outstanding_paise FROM purchase.opening_payables WHERE id = $1`,
			res.Results[1].ID).Scan(&supplierID, &kind, &dueOn, &outstanding)
	})
	if supplierID != w.supplierS1 || kind != "bill" || dueOn.Format(time.DateOnly) != "2026-03-16" || outstanding != 120000 {
		t.Fatalf("opening payable = supplier %s kind %s due %s outstanding %d", supplierID, kind, dueOn.Format(time.DateOnly), outstanding)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.opening_receivables WHERE import_id = $1 AND kind = 'difference' AND open_paise = -50000`, d.ImportID); n != 1 {
		t.Fatalf("opening credits = %d, want 1", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.inbox_rows WHERE import_id = $1 AND status = 'open'`, d.ImportID); n != 1 {
		t.Fatalf("open inbox rows = %d, want 1 (C9's bill)", n)
	}
	if n := eventTypes(t, w.f.Pool)[ordersevents.TopicOpeningBillsImportedV1]; n != 1 {
		t.Fatalf("%s events = %d, want 1", ordersevents.TopicOpeningBillsImportedV1, n)
	}

	again := w.commit(t, uuid.New(), mixedChunk()[:3]...)
	for i, r := range again.Results {
		if r.State != bulkimport.StateAlreadyThere || r.ID != res.Results[i].ID {
			t.Fatalf("rerun row %d = %+v, want already_there %s", i, r, res.Results[i].ID)
		}
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = $1`, w.owner.TenantID); n != 2 {
		t.Fatalf("receivables after the rerun = %d, want 2", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM purchase.opening_payables WHERE tenant_id = $1`, w.owner.TenantID); n != 1 {
		t.Fatalf("payables after the rerun = %d, want 1", n)
	}
}

// The purchase side fails (a real failure of the payables insert): no receivable of the chunk remains,
// nothing is claimed or held, no event is recorded, and the answer is a 5xx.
func TestImportOpeningBills_ASupplierFailureRollsBackTheChunk(t *testing.T) {
	w := newOpeningBillsWorld(t, "openbillstx")
	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		for _, s := range []string{
			`CREATE OR REPLACE FUNCTION purchase.lk_fail_payable() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected payable failure'; END $$`,
			`CREATE TRIGGER lk_fail_payable BEFORE INSERT ON purchase.opening_payables FOR EACH ROW EXECUTE FUNCTION purchase.lk_fail_payable()`,
		} {
			if _, err := conn.Exec(t.Context(), s); err != nil {
				return err
			}
		}
		return nil
	})
	importID := uuid.New()
	r := w.send(t, false, importID, mixedChunk()...)
	if r.status < http.StatusInternalServerError {
		t.Fatalf("commit with a failing payables insert = %d %s, want a 5xx", r.status, r.body)
	}
	for what, sql := range map[string]string{
		"receivables": `SELECT count(*) FROM orders.opening_receivables WHERE import_id = $1`,
		"claims":      `SELECT count(*) FROM imports.source_keys WHERE import_id = $1`,
		"held rows":   `SELECT count(*) FROM imports.inbox_rows WHERE import_id = $1`,
	} {
		if n := ownerCount(t, w.f.Pool, sql, importID); n != 0 {
			t.Fatalf("the failed chunk left %d %s", n, what)
		}
	}
	if n := eventTypes(t, w.f.Pool)[ordersevents.TopicOpeningBillsImportedV1]; n != 0 {
		t.Fatalf("the failed chunk left %d events", n)
	}
}

// A retry from the Import inbox runs inside the caller's transaction: it lands what it can, holds
// nothing (the inbox keeps its own row) and its event says it is a retry.
func TestImportOpeningBills_RetryJoinsTheTransactionAndHoldsNothing(t *testing.T) {
	w := newOpeningBillsWorld(t, "openbillsretry")
	importID := uuid.New()
	var res bulkimport.LandingResult
	err := pg.NewTransactor(w.f.Pool).WithinTenantTx(t.Context(), w.owner.TenantID, func(ctx context.Context) error {
		var err error
		res, err = w.orders.Commands.ImportOpeningBills.Handle(ctx, orderscommand.ImportOpeningBillsCommand{
			TenantID: tenant.ID(w.owner.TenantID), Actor: bulkimport.Actor{MembershipID: uuid.MustParse(w.owner.MembershipID)}, Retry: true,
			Request: bulkimport.LandingRequest[orderscommand.ImportOpeningBillRow]{ImportID: importID, FileName: "open-bills.xlsx",
				Rows: []orderscommand.ImportOpeningBillRow{mixedChunk()[1], mixedChunk()[3]}},
		})
		return err
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := landedStates(res.Rows); got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateToFix {
		t.Fatalf("states = %v", got)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM purchase.opening_payables WHERE import_id = $1`, importID); n != 1 {
		t.Fatalf("payables = %d, want 1", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.inbox_rows WHERE import_id = $1`, importID); n != 0 {
		t.Fatalf("a retry held %d rows", n)
	}
	var retries int
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, w.f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != ordersevents.TopicOpeningBillsImportedV1 {
			continue
		}
		var evt ordersevents.OpeningBillsImportedV1
		if err := json.Unmarshal(row.Message.Payload, &evt); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if !evt.Retry || evt.Failed != 0 || evt.Created != 1 || len(evt.PayableIDs) != 1 || len(evt.ReceivableIDs) != 0 {
			t.Fatalf("event = %+v, want a retry, created 1 (one payable), failed 0", evt)
		}
		retries++
	}
	if retries != 1 {
		t.Fatalf("retry events = %d, want 1", retries)
	}
}

// A retry whose key another transaction claims between its read and its claim (staged: the claim's
// insert is skipped, as ON CONFLICT DO NOTHING skips a key a concurrent commit took) is
// bulkimport.ErrConflict: the inbox rolls the chunk back to its savepoint (a child) or answers 409 (the
// row itself). Nothing of it remains (T10 review m4).
func TestImportOpeningBills_ARetryRacedForItsKeyIsAConflict(t *testing.T) {
	w := newOpeningBillsWorld(t, "openbillsrace")
	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		for _, s := range []string{
			`CREATE OR REPLACE FUNCTION imports.lk_skip_claim() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`,
			`CREATE TRIGGER lk_skip_claim BEFORE INSERT ON imports.source_keys FOR EACH ROW EXECUTE FUNCTION imports.lk_skip_claim()`,
		} {
			if _, err := conn.Exec(t.Context(), s); err != nil {
				return err
			}
		}
		return nil
	})
	importID := uuid.New()
	err := pg.NewTransactor(w.f.Pool).WithinTenantTx(t.Context(), w.owner.TenantID, func(ctx context.Context) error {
		_, err := w.orders.Commands.ImportOpeningBills.Handle(ctx, orderscommand.ImportOpeningBillsCommand{
			TenantID: tenant.ID(w.owner.TenantID), Actor: bulkimport.Actor{MembershipID: uuid.MustParse(w.owner.MembershipID)}, Retry: true,
			Request: bulkimport.LandingRequest[orderscommand.ImportOpeningBillRow]{ImportID: importID, FileName: "open-bills.xlsx",
				Rows: []orderscommand.ImportOpeningBillRow{mixedChunk()[1]}},
		})
		return err
	})
	if !errors.Is(err, bulkimport.ErrConflict) {
		t.Fatalf("raced retry = %v, want bulkimport.ErrConflict", err)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM purchase.opening_payables WHERE import_id = $1`, importID); n != 0 {
		t.Fatalf("the raced retry left %d payables", n)
	}
}

// One bill under two source keys posts once (final review I1), through the real route and Postgres: a
// re-export whose keys drifted answers each opening already posted (a customer's bill, a supplier's
// bill, a customer's opening difference) to fix, clashing with its record, and so does a `#2` repeat
// in one chunk; the books are unchanged and the rows wait in the Import inbox.
func TestE2E_OpeningBillsBulk_ANaturalKeyPostsOnce(t *testing.T) {
	w := newOpeningBillsWorld(t, "openbillskeys")
	first := w.commit(t, uuid.New(), mixedChunk()[:3]...)
	if got := landedStates(first.Results); got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated || got[2] != bulkimport.StateCreated {
		t.Fatalf("first import = %+v", first.Results)
	}

	drifted := mixedChunk()[:3]
	for i := range drifted {
		drifted[i].Key += "|re-export"
	}
	suffixed := mixedChunk()[0]
	suffixed.Key = "C1|INV-88#2"
	importID := uuid.New()
	res := w.commit(t, importID, append(drifted, suffixed)...)
	wantField := []string{"bill_number", "bill_number", "entry", "bill_number"}
	for i, r := range res.Results {
		record := first.Results[min(i, 2)].ID
		if i == 3 {
			record = first.Results[0].ID
		}
		if r.State != bulkimport.StateToFix || len(r.Reasons) != 1 || r.Reasons[0].Code != bulkimport.CodeClashesWith ||
			r.Reasons[0].Field != wantField[i] || r.Reasons[0].RecordID != record {
			t.Fatalf("row %d = %+v, want to fix, clashes_with on %s naming %s", i, r, wantField[i], record)
		}
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = $1`, w.owner.TenantID); n != 2 {
		t.Fatalf("receivables = %d, want 2: nothing posted twice", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM purchase.opening_payables WHERE tenant_id = $1`, w.owner.TenantID); n != 1 {
		t.Fatalf("payables = %d, want 1: nothing posted twice", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.inbox_rows WHERE import_id = $1 AND status = 'open'`, importID); n != 4 {
		t.Fatalf("open inbox rows = %d, want the 4 clashes", n)
	}
}
