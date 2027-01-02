//go:build integration

// The Purchase module's component tests: its real routes, handlers, repositories and subscribers on a real
// Postgres, every neighbour (Inventory, the company's settings, member names, the import inbox) faked behind the
// interfaces in [purchaseservice.Neighbours]. One happy path per main journey.
//
// arch-test:no-timeout-needed — pgtest clone under goleak; every request is bounded by the client timeout.
//
// arch-test:no-synctest — real routes and event delivery against a real Postgres; virtual time cannot model that.
package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	purchaseservice "github.com/leadkart/leadkart-go/internal/purchase/service"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	for _, spec := range purchaseports.ListSpecs() {
		if err := listquery.Seal(spec); err != nil {
			panic(err)
		}
	}
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if code == 0 {
		if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
			slog.Error("goleak", "err", err)
			code = 1
		}
	}
	os.Exit(code)
}

const (
	companyState = "29" // Karnataka
	makerGSTIN   = "27AAAPL1234C1Z5"
)

// PUR-M4, ADR 0086: an order is received (Inventory's answer arrives as an event), billed, part-paid and part
// returned; the statement lists the three money documents.
func TestComponent_AnOrderIsReceivedBilledPaidAndReturned(t *testing.T) {
	t.Parallel()
	// One connection for the whole module: a saga step that opened a transaction or took a connection of its own
	// inside another would hang here (ADR 0086).
	s := newStack(t, 1)
	supplier := s.supplier(t)
	po := s.create(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: supplier, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: s.product, OrderedQty: 100, FreeQty: 10, RatePaise: 5000},
	}})
	s.call(t, http.MethodPost, "/orders/"+po+"/placements", nil, http.StatusOK, nil)

	grn := s.create(t, "/goods-receipts", purchaseports.GoodsReceiptRequest{SupplierID: supplier, PurchaseOrderID: po, SupplierRef: "CH-1",
		ReceivedOn: today(), Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: s.product, POLineNo: 1, BatchNumber: "LOT-1",
			MfgDate: "2026-01-15", ExpiryDate: expiry.MonthEnd(day().Year(), day().Month()+18).Format(time.DateOnly),
			MRPPaise: 12000, ReceivedQty: 60, FreeQty: 6, RejectedQty: 3}}})
	batch := uuid.New()
	s.answer(t, inventoryevents.PurchasedStockReceivedV1{ReceiptID: uuid.MustParse(grn), TenantIDClaim: s.tenant,
		OccurredAtUTC: time.Now().UTC(), Lines: []inventoryevents.ReceivedLine{{LineNo: 1, BatchID: batch, Created: true}}})
	s.waitStatus(t, "/goods-receipts/"+grn, "received")
	if got := s.get(t, "/orders/"+po)["state"]; got != "part_received" {
		t.Fatalf("order state %v, want part_received", got)
	}

	// Inter-state (maker in 27, company in 29) so IGST: 40 x 50.00 + 5% = 2,100.00.
	total := int64(210000)
	bill := s.create(t, "/bills", purchaseports.BillRequest{SupplierID: supplier, InvoiceNo: "INV/0042", BillDate: today(),
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}})
	if b := s.get(t, "/bills/"+bill); b["igst_paise"] != 10000.0 || b["cgst_paise"] != 0.0 || b["total_paise"] != 210000.0 {
		t.Fatalf("bill tax: %v", b)
	}
	s.create(t, "/payments", purchaseports.PaymentRequest{SupplierID: supplier, AmountPaise: 250000, Method: "neft", Reference: "UTR1", PaidOn: today(),
		Applications: []purchaseports.ApplicationLineDto{{TargetKind: "bill", TargetID: bill, AmountPaise: 100000}}})
	if sup := s.get(t, "/suppliers/"+supplier); sup["outstanding_paise"] != 110000.0 || sup["on_account_paise"] != 150000.0 {
		t.Fatalf("supplier balance: %v", sup)
	}

	// 10 quarantined units go back: 10 x 50.00 + 5% = 525.00 off the bill, once Inventory says they left.
	s.quarantine[batch.String()] = 10
	note := s.create(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: supplier, BillID: bill, Reason: "expired",
		NoteDate: today(), ReasonText: "Seals broken", Lines: []purchaseports.DebitNoteLineRequest{{ProductID: s.product, BatchID: batch.String(), Qty: 10}}})
	s.answer(t, inventoryevents.StockReturnedToMakerV1{NoteID: uuid.MustParse(note), TenantIDClaim: s.tenant, OccurredAtUTC: time.Now().UTC()})
	s.waitStatus(t, "/debit-notes/"+note, "issued")
	if got := s.get(t, "/bills/"+bill)["outstanding_paise"]; got != 57500.0 {
		t.Fatalf("outstanding after the note %v, want 57500", got)
	}
	if led, _ := s.get(t, "/suppliers/"+supplier+"/ledger-entries")["items"].([]any); len(led) != 3 {
		t.Fatalf("statement rows %v, want the bill, the payment and the debit note", led)
	}
	// The note reverses nothing in the register until the supplier's credit note comes.
	rows := s.rows(t, "/reports/purchase-registers")
	if len(rows) != 1 {
		t.Fatalf("register %v, want the bill alone", rows)
	}

	// The supplier's credit note is recorded and then corrected; their short amount moves no balance.
	path := "/debit-notes/" + note + "/credit-notes"
	s.call(t, http.MethodPost, path, purchaseports.CreditNoteRequest{SupplierCreditRef: "CN/1", CreditNoteDate: today(), AmountPaise: 52500,
		Tax: []purchaseports.CreditNoteTaxRequest{{GSTRateBps: 500, TaxablePaise: 50000, IGSTPaise: 2500}}}, http.StatusOK, nil)
	s.call(t, http.MethodPost, path, purchaseports.CreditNoteRequest{SupplierCreditRef: "CN/2", CreditNoteDate: today(), AmountPaise: 50000,
		Tax: []purchaseports.CreditNoteTaxRequest{{GSTRateBps: 500, TaxablePaise: 47619, IGSTPaise: 2381}}}, http.StatusOK, nil)
	got := s.get(t, "/debit-notes/"+note)
	wantCells(t, got, map[string]any{"supplier_credit_ref": "CN/2", "supplier_credit_date": today(), "supplier_credit_paise": 50000.0,
		"note_date": today(), "reason_text": "Seals broken"})
	if got := s.get(t, "/bills/"+bill)["outstanding_paise"]; got != 57500.0 {
		t.Fatalf("outstanding after the supplier's credit note %v, want 57500", got)
	}
	rows = s.rows(t, "/reports/purchase-registers")
	if len(rows) != 2 {
		t.Fatalf("register %v, want the bill and the note", rows)
	}
	wantCells(t, rows[1], map[string]any{"document": "Debit note", "taxable": -47619.0, "tax": -2381.0, "itc": -2381.0})

	// Cancelling the note owes the bill again and adds a reversal row; the note's own row stays.
	s.call(t, http.MethodPost, "/debit-notes/"+note+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong batch"}, http.StatusOK, nil)
	if got := s.get(t, "/bills/"+bill)["outstanding_paise"]; got != 110000.0 {
		t.Fatalf("outstanding after the cancel %v, want 110000", got)
	}
	rows = s.rows(t, "/reports/purchase-registers")
	if len(rows) != 3 {
		t.Fatalf("register %v, want the bill, the note and its cancellation", rows)
	}
	wantCells(t, rows[2], map[string]any{"document": "Debit note cancellation", "taxable": 47619.0, "tax": 2381.0, "itc": 2381.0})
}

// The purchase register holds one row per rate, a purchase line carries its receipt's batch, and the pages of
// one line walk every line once, as the export does.
func TestComponent_ABillIsReadInTheRegistersAndITC(t *testing.T) {
	t.Parallel()
	s := newStack(t, 4)
	supplier := s.supplier(t)
	po := s.create(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: supplier, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: s.product, OrderedQty: 100, FreeQty: 10, RatePaise: 5000},
	}})
	s.call(t, http.MethodPost, "/orders/"+po+"/placements", nil, http.StatusOK, nil)
	grn := s.create(t, "/goods-receipts", purchaseports.GoodsReceiptRequest{SupplierID: supplier, PurchaseOrderID: po, SupplierRef: "CH-1",
		ReceivedOn: today(), Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: s.product, POLineNo: 1, BatchNumber: "LOT-1",
			MfgDate: "2026-01-15", ExpiryDate: expiry.MonthEnd(day().Year()+2, 1).Format(time.DateOnly),
			MRPPaise: 12000, ReceivedQty: 60, FreeQty: 6}}})
	s.answer(t, inventoryevents.PurchasedStockReceivedV1{ReceiptID: uuid.MustParse(grn), TenantIDClaim: s.tenant,
		OccurredAtUTC: time.Now().UTC(), Lines: []inventoryevents.ReceivedLine{{LineNo: 1, BatchID: uuid.New(), Created: true}}})
	s.waitStatus(t, "/goods-receipts/"+grn, "received")

	// 40 x 50.00 less 10% at 5%, freight at 18%, exempt insurance and TCS.
	total, part := int64(203500), purchaseports.BillLineRequest{GRNID: grn, GRNLineNo: 1, Qty: 20, TradeDiscountBps: 1000}
	bill := s.create(t, "/bills", purchaseports.BillRequest{SupplierID: supplier, InvoiceNo: "INV/1", BillDate: today(),
		InvoiceTotalPaise: &total, TCSPaise: 200, Lines: []purchaseports.BillLineRequest{part, part},
		Charges: []purchaseports.BillChargeRequest{{Kind: "freight", AmountPaise: 10000, GSTRateBps: ptr(1800)}, {Kind: "insurance", AmountPaise: 2500}}})

	rows := s.rows(t, "/reports/purchase-registers")
	if len(rows) != 3 {
		t.Fatalf("register %v, want one row per rate 0, 5, 18", rows)
	}
	wantCells(t, rows[0], map[string]any{"rate": "0%", "taxable": 2500.0, "tax": 0.0, "itc": 0.0, "tcs": 200.0})
	wantCells(t, rows[1], map[string]any{"rate": "5%", "taxable": 180000.0, "igst": 9000.0, "itc": 9000.0, "tcs": 0.0})
	wantCells(t, rows[2], map[string]any{"rate": "18%", "taxable": 10000.0, "igst": 1800.0, "itc": 1800.0, "tcs": 0.0})

	lines := s.rows(t, "/reports/purchase-lines")
	if len(lines) != 2 {
		t.Fatalf("purchase lines %v, want two", lines)
	}
	wantCells(t, lines[0], map[string]any{"batch": "LOT-1", "mfg": "2026-01-15", "free_qty": 6.0})
	if lines[0]["expiry"] == "" || lines[0]["supplier"] == "" {
		t.Errorf("line lacks its expiry or supplier: %v", lines[0])
	}
	summary := s.get(t, "/reports/itc-summaries?from="+today()+"&to="+today()+"&sort=net_itc:desc")
	if sort, _ := summary["sort"].(map[string]any); sort["key"] != "net_itc" {
		t.Errorf("ITC summary sorted by net_itc answers sort %v", summary["sort"])
	}
	s.call(t, http.MethodGet, "/reports/itc-summaries?from="+today()+"&to="+today()+"&sort=supplier:asc", nil, http.StatusBadRequest, nil)

	q := purchasequery.PurchaseLinesQuery{TenantID: tenancy.ID(s.tenant.String()),
		Period: reportperiod.Period{From: day(), To: day()}, Limit: 500}
	all, err := s.app.Queries.PurchaseLines.Handle(t.Context(), q)
	if err != nil || len(all.Items) != 2 {
		t.Fatalf("lines = %v %v", all.Items, err)
	}
	q.Limit = 1
	for i, want := range all.Items {
		page, err := s.app.Queries.PurchaseLines.Handle(t.Context(), q)
		if err != nil || len(page.Items) != 1 || page.Items[0] != want || page.HasMore != (i == 0) {
			t.Fatalf("page %d = %+v %v, want %+v", i, page, err, want)
		}
		q.After = purchasequery.PurchaseLinesAfter{At: want.At, ID: uuid.MustParse(want.BillID), Line: want.Line}
	}

	s.call(t, http.MethodPost, "/bills/"+bill+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong invoice"}, http.StatusOK, nil)
	// the bill stays in its period and the cancellation reverses it, rate by rate
	rows = s.rows(t, "/reports/purchase-registers")
	if len(rows) != 6 {
		t.Fatalf("register %v, want the bill and its reversal", rows)
	}
	wantCells(t, rows[4], map[string]any{"document": "Bill cancellation", "rate": "5%", "taxable": -180000.0, "igst": -9000.0, "itc": -9000.0, "tcs": 0.0})
	wantCells(t, rows[3], map[string]any{"document": "Bill cancellation", "rate": "0%", "tcs": -200.0})

	// the ledger keeps the cancelled bill and payment and reverses each, so it still sums to the balance
	paid := s.create(t, "/payments", purchaseports.PaymentRequest{SupplierID: supplier, AmountPaise: 5000, Method: "neft", Reference: "UTR9", PaidOn: today()})
	s.call(t, http.MethodPost, "/payments/"+paid+"/cancellations", purchaseports.ReasonRequest{Reason: "entered twice"}, http.StatusOK, nil)
	var kinds []string
	var net float64
	items, _ := s.get(t, "/suppliers/"+supplier+"/ledger-entries")["items"].([]any)
	for _, it := range items {
		row := it.(map[string]any)
		kinds = append(kinds, row["kind"].(string))
		net += row["credit_paise"].(float64) - row["debit_paise"].(float64)
	}
	if want := []string{"payment_cancellation", "payment", "bill_cancellation", "bill"}; !slices.Equal(kinds, want) || net != 0 {
		t.Fatalf("ledger %v net %v, want %v net 0", kinds, net, want)
	}

	viewer, err := s.tokens.Verify(s.token)
	if err != nil {
		t.Fatal(err)
	}
	noGST := *viewer
	noGST.Permissions = []string{permission.IdentityPermissions.Reports.Purchase.View}
	s.tokens["buyer"], s.token = noGST, "buyer"
	s.call(t, http.MethodGet, "/reports/itc-summaries?from="+today()+"&to="+today(), nil, http.StatusForbidden, nil)
}

// A held bill is edited in place: same number, its receipt lines and quantities, and the corrected rate
// releases it.
func TestComponent_AHeldBillIsEdited(t *testing.T) {
	t.Parallel()
	s := newStack(t, 1)
	supplier := s.supplier(t)
	grn := s.create(t, "/goods-receipts", purchaseports.GoodsReceiptRequest{SupplierID: supplier, SupplierRef: "CH-1",
		ReceivedOn: today(), Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: s.product, BatchNumber: "LOT-1",
			MfgDate: "2026-01-15", ExpiryDate: expiry.MonthEnd(day().Year()+2, 1).Format(time.DateOnly),
			MRPPaise: 12000, RatePaise: 5000, ReceivedQty: 40}}})
	s.answer(t, inventoryevents.PurchasedStockReceivedV1{ReceiptID: uuid.MustParse(grn), TenantIDClaim: s.tenant,
		OccurredAtUTC: time.Now().UTC(), Lines: []inventoryevents.ReceivedLine{{LineNo: 1, BatchID: uuid.New(), Created: true}}})
	s.waitStatus(t, "/goods-receipts/"+grn, "received")

	dear, total := int64(6000), int64(252000)
	req := purchaseports.BillRequest{SupplierID: supplier, InvoiceNo: "INV/9", BillDate: today(), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40, RatePaise: &dear}}}
	bill := s.create(t, "/bills", req)
	number := s.get(t, "/bills/"+bill)["number"]
	version := int64(s.get(t, "/bills/"+bill)["version"].(float64))
	put := func() purchaseports.ReviseBillRequest {
		return purchaseports.ReviseBillRequest{BillRequest: req, BillVersionRequest: purchaseports.BillVersionRequest{Version: &version}}
	}

	agreed := int64(5000)
	total = 210000
	req.InvoiceNo, req.Lines[0].RatePaise = "INV/10", nil
	s.call(t, http.MethodPut, "/bills/"+bill, put(), http.StatusUnprocessableEntity, nil) // an edit states its rates
	req.Lines[0].RatePaise = &agreed
	s.call(t, http.MethodPut, "/bills/"+bill, put(), http.StatusOK, nil)
	b := s.get(t, "/bills/"+bill)
	if b["review"] != "ok" || b["invoice_no"] != "INV/10" || b["total_paise"] != 210000.0 || b["outstanding_paise"] != 210000.0 || b["number"] != number {
		t.Fatalf("edited bill: %v", b)
	}
	s.call(t, http.MethodPut, "/bills/"+bill, put(), http.StatusConflict, nil)
}

// Packing material sent for job work comes back or is consumed, and the period's ITC-04 file says so.
func TestComponent_PackingMaterialGoesToJobWorkAndIntoITC04(t *testing.T) {
	t.Parallel()
	s := newStack(t, 4)
	supplier := s.supplier(t)
	mat := s.create(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton 10x10"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: ptr(1800)})
	s.call(t, http.MethodPost, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 1000, Reason: "opening stock"}, http.StatusOK, nil)
	challan := s.create(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: supplier, ChallanDate: today(), Purpose: "packing of LOT-1",
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: mat, QtySent: 400, ValuePaise: 80000}}})
	s.call(t, http.MethodPost, "/job-work-challans/"+challan+"/receipts", purchaseports.ChallanReceiptRequest{ReceivedOn: today(), ChallanRef: "JWC-9",
		FGDescription: "Tab X 10s", FGQty: 350, Lines: []purchaseports.ChallanReceiptLineDto{{LineNo: 1, QtyReturned: 30, QtyConsumed: 350}}}, http.StatusOK, nil)

	if got := s.get(t, "/materials/"+mat)["quantity_on_hand"]; got != 630.0 {
		t.Fatalf("material on hand %v, want 630 (only the returned part is stock again)", got)
	}
	if bal, _ := s.get(t, "/job-work-balances")["items"].([]any); len(bal) != 1 || bal[0].(map[string]any)["balance"] != 20.0 {
		t.Fatalf("balances: %v", bal)
	}
	itc := s.get(t, "/job-work-returns?from="+today()+"&to="+today())
	sent, _ := itc["sent"].([]any)
	back, _ := itc["received"].([]any)
	if len(sent) != 1 || len(back) != 1 || sent[0].(map[string]any)["uqc"] != "NOS" || sent[0].(map[string]any)["igst_rate_bps"] != 1800.0 {
		t.Fatalf("ITC-04: %v", itc)
	}

	// entered wrongly: the receipt is cancelled, then the challan, and the material is all back
	challanPath := "/job-work-challans/" + challan
	s.call(t, http.MethodPost, challanPath+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong job worker"}, http.StatusConflict, nil)
	s.call(t, http.MethodPost, challanPath+"/receipts/1/cancellations", purchaseports.ReasonRequest{Reason: "wrong quantities"}, http.StatusOK, nil)
	s.call(t, http.MethodPost, challanPath+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong job worker"}, http.StatusOK, nil)
	got := s.get(t, challanPath)
	receipt := got["receipts"].([]any)[0].(map[string]any)
	if got["state"] != "cancelled" || got["cancel_reason"] != "wrong job worker" || got["cancelled_at"] == nil ||
		receipt["cancel_reason"] != "wrong quantities" || receipt["cancelled_at"] == nil {
		t.Fatalf("cancelled challan: %v", got)
	}
	if onHand := s.get(t, "/materials/"+mat)["quantity_on_hand"]; onHand != 1000.0 {
		t.Fatalf("material on hand %v, want 1000", onHand)
	}
}

// ADR 0092: the payables file holds the rows the list shows, in the list's order.
func TestComponent_ThePayablesFileHoldsWhatTheListShows(t *testing.T) {
	t.Parallel()
	s := newStack(t, 4)
	supplier := s.supplier(t)
	for i, invoice := range []string{"INV/1", "INV/2"} {
		total := int64(5250 * (i + 1))
		grn := s.create(t, "/goods-receipts", purchaseports.GoodsReceiptRequest{SupplierID: supplier, SupplierRef: "CH-" + invoice, ReceivedOn: today(),
			Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: s.product, BatchNumber: "LOT-" + invoice, MfgDate: "2026-01-15",
				ExpiryDate: expiry.MonthEnd(day().Year()+2, 1).Format(time.DateOnly), MRPPaise: 9000, RatePaise: 5000, ReceivedQty: int64(i + 1)}}})
		s.answer(t, inventoryevents.PurchasedStockReceivedV1{ReceiptID: uuid.MustParse(grn), TenantIDClaim: s.tenant,
			OccurredAtUTC: time.Now().UTC(), Lines: []inventoryevents.ReceivedLine{{LineNo: 1, BatchID: uuid.New()}}})
		s.waitStatus(t, "/goods-receipts/"+grn, "received")
		s.create(t, "/bills", purchaseports.BillRequest{SupplierID: supplier, InvoiceNo: invoice, BillDate: today(), InvoiceTotalPaise: &total,
			Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: int64(i + 1)}}})
	}

	claims, err := s.tokens.Verify(s.token)
	if err != nil {
		t.Fatal(err)
	}
	builders := purchaseports.ExportBuilders(tablehttp.NewExporter(s.log, time.Now), s.app, s.log)
	builder := builders[slices.IndexFunc(builders, func(b tablehttp.Builder) bool { return b.Name == "Payables" })]
	var file strings.Builder
	ctx := authn.ActingAs(tenancy.WithID(t.Context(), tenancy.ID(claims.TenantID)), claims)
	if _, err := builder.Build(ctx, tablehttp.FormatCSV, url.Values{"supplier_id": {supplier}}, &file); err != nil {
		t.Fatalf("build the payables file: %v", err)
	}
	var listed []string
	items, _ := s.get(t, "/payables?supplier_id="+supplier)["items"].([]any)
	for _, item := range items {
		listed = append(listed, item.(map[string]any)["invoice_no"].(string))
	}
	var filed []string
	for _, line := range strings.Split(file.String(), "\n") {
		if at := strings.Index(line, "INV/"); at >= 0 {
			filed = append(filed, line[at:at+len("INV/1")])
		}
	}
	if len(listed) != 2 || !slices.Equal(listed, filed) {
		t.Fatalf("list %v, file %v", listed, filed)
	}
}

// Workbook importer: a dry run writes nothing, the commit lands the good rows and holds the bad one, and running
// the file again lands nothing twice.
func TestComponent_SuppliersAreImportedOnce(t *testing.T) {
	t.Parallel()
	s := newStack(t, 4)
	rows := []purchasecommand.ImportSupplierRow{
		{Key: "S1", Name: "Aster Pharma", Kind: "Manufacturer", State: "27"},
		{Key: "S2", Name: "Nowhere", State: "Atlantis"},
	}
	send := func(req bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]) (string, []bulkimport.State) {
		t.Helper()
		var out struct {
			ImportID uuid.UUID `json:"import_id"`
			Results  []struct {
				State bulkimport.State `json:"state"`
			} `json:"results"`
		}
		s.call(t, http.MethodPost, "/suppliers/bulk", req, http.StatusOK, &out)
		var states []bulkimport.State
		for _, r := range out.Results {
			states = append(states, r.State)
		}
		return out.ImportID.String(), states
	}
	suppliers := func() int {
		items, _ := s.get(t, "/suppliers")["items"].([]any)
		return len(items)
	}
	want := []bulkimport.State{"incomplete", "to_fix"}

	id, got := send(bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{DryRun: true, FileName: "s.xlsx", LastChunk: true, Rows: rows})
	if !slices.Equal(got, want) || suppliers() != 0 {
		t.Fatalf("dry run: %v, %d suppliers written", got, suppliers())
	}
	commit := bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{ImportID: uuid.MustParse(id), FileName: "s.xlsx", LastChunk: true, Rows: rows}
	if _, got = send(commit); !slices.Equal(got, want) || suppliers() != 1 {
		t.Fatalf("commit: %v, %d suppliers", got, suppliers())
	}
	commit.ImportID = uuid.New()
	if _, got = send(commit); !slices.Equal(got, []bulkimport.State{"already_there", "to_fix"}) || suppliers() != 1 {
		t.Fatalf("rerun: %v, %d suppliers", got, suppliers())
	}
}

// ----- the module under test -----

type stack struct {
	url, token string
	tenant     uuid.UUID
	product    string
	// quarantine is what Inventory holds in quarantine per batch; set it before the request that reads it.
	quarantine fakeQuarantine
	tx         *pg.Transactor
	app        purchaseapp.Application
	tokens     tokens
	log        *slog.Logger
}

// newStack builds the module on conns connections, with its routes served and its subscribers running on the outbox.
func newStack(t *testing.T, conns int32) *stack {
	t.Helper()
	pool := sharedPG.Pool(t)
	cfg := pool.Config().Copy()
	cfg.MaxConns, cfg.MinConns = conns, 0
	app, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("module pool: %v", err)
	}
	t.Cleanup(app.Close)

	s := &stack{
		tenant: uuid.Must(uuid.NewV7()), product: uuid.NewString(), token: "owner", quarantine: fakeQuarantine{},
		tx: pg.NewTransactor(pool), tokens: tokens{}, log: slog.New(slog.DiscardHandler),
	}
	pu := permission.IdentityPermissions.Purchase
	rp := permission.IdentityPermissions.Reports
	rank := 0 // the top of the tree: the imports are admin tier only
	s.tokens[s.token] = tokenclaims.Claims{
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
		TenantID:         s.tenant.String(), MembershipID: uuid.NewString(), SecurityStamp: "stamp", FamilyID: uuid.NewString(), Rank: &rank,
		Permissions: []string{
			pu.Suppliers.Read, pu.Suppliers.Manage, pu.Suppliers.Import, pu.Orders.Read, pu.Orders.Manage, pu.Receipts.Manage, pu.Receipts.Direct,
			pu.Bills.Read, pu.Bills.Manage, pu.Payments.Read, pu.Payments.Record, pu.Payments.Export, pu.Materials.Read, pu.Materials.Manage,
			pu.JobWork.Read, pu.JobWork.Manage,
			rp.Purchase.View, rp.Purchase.Export, rp.GST.View, rp.GST.Export,
		},
	}
	neighbours := purchaseservice.Neighbours{
		Products: fakeProducts{}, Judge: fakeJudge{}, Quarantine: s.quarantine, LowStock: fakeLowStock{},
		Company: fakeCompany{}, Members: fakeMembers{}, HeldRows: fakeHeldRows{}, Seller: fakeSeller{},
		Log: slog.New(slog.DiscardHandler),
	}
	tx := pg.NewTransactor(app)
	s.app = purchaseservice.NewApplication(app, tx, time.Now, neighbours)
	mux := http.NewServeMux()
	purchaseports.AddRoutes(mux, s.log, s.app, s.tokens, freshStamps{}, tablehttp.NewExporter(s.log, time.Now), noExports{})
	purchaseports.AddBulkRoutes(mux, s.log, s.app, noBudget{}, s.tokens, freshStamps{})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	s.url = server.URL + "/api/v1/purchase"

	runEvents(t, pool, s.log, purchaseservice.NewSubscribers(app, tx, time.Now, neighbours.HeldRows, s.log))
	return s
}

// runEvents forwards the outbox to a router hosting handlers, as cmd/worker does, until the test ends.
func runEvents(t *testing.T, pool *pgxpool.Pool, log *slog.Logger, handlers []cqrs.EventHandler) {
	t.Helper()
	wlog := watermill.NewSlogLogger(log)
	pubsub := messaging.NewPubSub(wlog)
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber: pubsub, Publisher: pubsub, Logger: log,
		IdempotencyInbox: messaging.NewIdempotentReceiver(pool),
		AuditWriter:      audit.NewWriter(pool, log, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(pool, log, time.Now, nil),
		CloseTimeout:     2 * time.Second,
		Retry:            messaging.RetryConfig{MaxRetries: 1, InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, Multiplier: 2},
	})
	if err != nil {
		t.Fatalf("router: %v", err)
	}
	processor, err := messaging.NewEventProcessor(router.RawRouter(), pubsub, wlog)
	if err != nil {
		t.Fatalf("event processor: %v", err)
	}
	for _, h := range handlers {
		if err := router.AddCqrsHandler(processor, h); err != nil {
			t.Fatalf("add handler: %v", err)
		}
	}
	forwarder, err := messaging.NewOutboxForwarder(pool, pubsub, wlog)
	if err != nil {
		t.Fatalf("forwarder: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	// The router subscribes first: the pubsub keeps nothing for a handler that is not there yet.
	go func() { done <- router.Run(ctx) }()
	select {
	case <-router.Running():
	case <-time.After(10 * time.Second):
		t.Fatal("router did not start")
	}
	go func() { done <- forwarder.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		for range 2 {
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("events: %v", err)
			}
		}
		_ = forwarder.Close()
		_ = pubsub.Close()
	})
}

// answer writes Inventory's answer to the outbox, as the inventory module does.
func (s *stack) answer(t *testing.T, ev inventoryevents.Event) {
	t.Helper()
	err := s.tx.WithinTxPgxTenant(t.Context(), tenancy.ID(s.tenant.String()), func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, inventoryevents.Topic, s.tenant, []inventoryevents.Event{ev})
	})
	if err != nil {
		t.Fatalf("publish Inventory's answer: %v", err)
	}
}

// call sends one request as the company's owner, requires the status and decodes the answer into out (when not nil).
func (s *stack) call(t *testing.T, method, path string, body any, status int, out any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.url+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Command-Id", uuid.NewString())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, answer, status)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			t.Fatalf("%s %s: %v %s", method, path, err, answer)
		}
	}
}

func (s *stack) create(t *testing.T, path string, body any) string {
	t.Helper()
	var made purchaseports.CreatedResponse
	s.call(t, http.MethodPost, path, body, http.StatusCreated, &made)
	return made.ID
}

func (s *stack) get(t *testing.T, path string) map[string]any {
	t.Helper()
	var out map[string]any
	s.call(t, http.MethodGet, path, nil, http.StatusOK, &out)
	return out
}

// rows reads today's report at path.
func (s *stack) rows(t *testing.T, path string) []map[string]any {
	t.Helper()
	var out struct {
		Rows []map[string]any `json:"rows"`
	}
	s.call(t, http.MethodGet, path+"?from="+today()+"&to="+today(), nil, http.StatusOK, &out)
	return out.Rows
}

func wantCells(t *testing.T, row, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if row[k] != v {
			t.Errorf("%s = %v, want %v in %v", k, row[k], v, row)
		}
	}
}

func (s *stack) supplier(t *testing.T) string {
	t.Helper()
	return s.create(t, "/suppliers", purchaseports.SupplierRequest{
		Name: ptr("Sun Remedies"), Kind: ptr("manufacturer"), GSTIN: ptr(makerGSTIN), PaymentTermsDays: ptr(30),
		DrugLicence: ptr("MH-21B-12345"), MfgLicence: ptr("MFG/MH/77"),
	})
}

// waitStatus polls until the asynchronous step has run; the slack absorbs full-suite load.
func (s *stack) waitStatus(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for got := s.get(t, path)["status"]; got != want; got = s.get(t, path)["status"] {
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: status %v, want %s", path, got, want)
		}
		time.Sleep(50 * time.Millisecond) // arch-test:wait-justified — poll interval inside the deadline-bounded loop
	}
}

func ptr[T any](v T) *T { return &v }

func day() time.Time { return company.BusinessDay(time.Now()) }

func today() string { return day().Format(time.DateOnly) }

// ----- the neighbours, faked -----

type fakeProducts struct{}

func (fakeProducts) Product(context.Context, tenancy.ID, string) (purchasecommand.ItemFacts, error) {
	return purchasecommand.ItemFacts{Name: "Paracetamol 500", HSN: "30049099", GSTRateBps: 500, GSTRateSet: true, Active: true}, nil
}

// fakeJudge accepts every line.
type fakeJudge struct{}

func (fakeJudge) JudgeReceipt(_ context.Context, _ tenancy.ID, lines []purchasecommand.JudgedLine) ([]purchasecommand.LineVerdict, error) {
	out := make([]purchasecommand.LineVerdict, len(lines))
	for i, l := range lines {
		out[i] = purchasecommand.LineVerdict{LineNo: l.LineNo}
	}
	return out, nil
}

type fakeQuarantine map[string]int64

func (f fakeQuarantine) Quarantined(_ context.Context, _ tenancy.ID, batchID string) (int64, error) {
	return f[batchID], nil
}

func (fakeQuarantine) RebatchedFrom(context.Context, tenancy.ID, string) ([]string, error) {
	return nil, nil
}

type fakeLowStock struct{}

func (fakeLowStock) ProductsBelowReorder(context.Context, tenancy.ID, time.Time, map[string]int64, int) ([]purchasequery.LowStockItem, error) {
	return nil, nil
}

type fakeCompany struct{}

func (fakeCompany) CompanyGST(_ context.Context, tenantID tenancy.ID) (company.GST, error) {
	return company.GST{ID: tenantID.String(), Name: "Acme", StateCode: companyState}, nil
}

type fakeMembers struct{}

func (fakeMembers) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type fakeHeldRows struct{}

func (fakeHeldRows) HeldRow(context.Context, tenancy.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

// ----- the edge, faked -----

// tokens verifies the bearer tokens the test signed in.
type tokens map[string]tokenclaims.Claims

func (v tokens) Verify(token string) (*tokenclaims.Claims, error) {
	c, ok := v[token]
	if !ok {
		return nil, errors.New("unknown token")
	}
	return &c, nil
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (stampFresh, sessionCurrent bool, err error) {
	return true, true, nil
}

type noBudget struct{}

func (noBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// noExports takes no export request: the file is built through the module's export builders instead.
type noExports struct{}

func (noExports) Request(context.Context, string, string, tablehttp.Format, url.Values) (string, error) {
	return "", errors.New("component tests ask for no export job")
}

type fakeSeller struct{}

func (fakeSeller) Seller(context.Context, tenancy.ID, time.Time) (company.Seller, error) {
	return company.Seller{}, nil
}
