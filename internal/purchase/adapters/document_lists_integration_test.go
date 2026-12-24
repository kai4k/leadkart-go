//go:build integration

// arch-test:no-timeout-needed — same rationale as money_lock_integration_test.go: go test's -timeout plus t.Context().
package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func listDay(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }

func (b openingBooks) namedSupplier(name string) supplier.ID {
	b.t.Helper()
	s, err := supplier.New(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: b.tid, Actor: b.actor,
		Details: supplier.Details{Name: name, Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 30}, Now: creditNow()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewSupplierRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), s))
	return s.ID()
}

// receipt is goods receipt seq of sup: a material line is received at once, a product line waits for stock.
func (b openingBooks) receipt(sup supplier.ID, seq int64, ref string, on time.Time, product bool) *goodsreceipt.GoodsReceipt {
	b.t.Helper()
	line := goodsreceipt.LineInput{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), RatePaise: 100, ReceivedQty: 1}
	if product {
		line.Kind, line.BatchNumber, line.MRPPaise = goodsreceipt.LineProduct, "B1", 200
		line.MfgDate, line.ExpiryDate = listDay(1), time.Date(2027, 11, 30, 0, 0, 0, 0, time.UTC)
	}
	g, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: sup.String(), SupplierRef: ref, ReceivedOn: on, Lines: []goodsreceipt.LineInput{line}, Now: creditNow()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewGoodsReceiptRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), g))
	return g
}

// supplierBill is bill seq of sup, dated on, over receipt grnID.
func (b openingBooks) supplierBill(sup supplier.ID, seq int64, invoice string, on time.Time, grnID string) *bill.Bill {
	b.t.Helper()
	bl, err := bill.New(bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		SupplierID: sup.String(), InvoiceNo: invoice, BillDate: on, InvoiceTotalPaise: 100,
		Terms: bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100},
		Lines: []bill.LineInput{{GRNID: grnID, GRNLineNo: 1, Kind: "material", ItemID: ids.NewV7().String(), Qty: 1, RatePaise: 100, ReferenceRatePaise: 100}},
		Now:   creditNow()})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewBillRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), bl))
	return bl
}

func (b openingBooks) order(sup supplier.ID, seq int64, at time.Time) string {
	b.t.Helper()
	po, err := purchaseorder.New(purchaseorder.NewInput{ID: purchaseorder.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor, Now: at,
		Details: purchaseorder.Details{SupplierID: sup.String(), Lines: []purchaseorder.LineInput{{Kind: purchaseorder.LineMaterial, ItemID: ids.NewV7().String(), OrderedQty: 1, RatePaise: 100}}}})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewPurchaseOrderRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), po))
	return po.ID().String()
}

func (b openingBooks) challan(sup supplier.ID, seq int64, on time.Time) *jobwork.Challan {
	b.t.Helper()
	c, err := jobwork.New(jobwork.NewInput{ID: jobwork.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
		JobWorkerID: sup.String(), ChallanDate: on, Purpose: "printing", Now: creditNow(),
		Lines: []jobwork.LineInput{{MaterialID: ids.NewV7().String(), Description: "Foil", UQC: "NOS", GoodsType: jobwork.GoodsInputs, QtySent: 10, ValuePaise: 1000}}})
	require.NoError(b.t, err)
	require.NoError(b.t, adapters.NewJobWorkRepository(purchasePool(b.t), b.tx).Add(b.t.Context(), c))
	return c
}

func rowIDs[T any](t *testing.T, p pagination.Page[T], err error, id func(T) string) []string {
	t.Helper()
	require.NoError(t, err)
	out := make([]string, 0, len(p.Items))
	for _, r := range p.Items {
		out = append(out, id(r))
	}
	return out
}

// Each list filter, read through the statement of every supplier and the statement of named ones.
func TestPurchaseListFilters_KeepOnlyWhatTheyName(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool := t.Context(), purchasePool(t)
	other := b.newSupplier()

	receipts := adapters.NewGoodsReceiptRepository(pool, b.tx)
	received := b.receipt(b.supplier, 1, "DC-1", listDay(10), false).ID().String()
	pending := b.receipt(b.supplier, 2, "DC-2", listDay(11), true).ID().String()
	cancelled := b.receipt(b.supplier, 3, "DC-3", listDay(12), false)
	attempt := ids.NewV7().String()
	b.cancel(receipts, cancelled.ID(), func(g *goodsreceipt.GoodsReceipt) error {
		return g.RequestCancel("wrong", b.actor, attempt, creditNow())
	})
	b.cancel(receipts, cancelled.ID(), func(g *goodsreceipt.GoodsReceipt) error {
		if _, err := g.MaterialsWithdrawn(attempt, creditNow()); err != nil {
			return err
		}
		_, err := g.ConfirmCancel(attempt, creditNow())
		return err
	})
	listReceipts := func(f query.ReceiptFilter) []string {
		p, err := adapters.ReceiptReader{Reader: adapters.NewReader(pool, b.tx)}.ListPage(ctx, b.tid, f, query.Page{PageSize: 50})
		return rowIDs(t, p, err, func(r query.ReceiptRow) string { return r.ID })
	}

	bills := adapters.NewBillRepository(pool, b.tx)
	live := b.supplierBill(b.supplier, 1, "INV-1", listDay(10), received).ID().String()
	dead := b.supplierBill(b.supplier, 2, "INV-2", listDay(12), pending)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return bills.UpdateByID(ctx, b.tid, dead.ID(), func(bl *bill.Bill) (bool, error) {
			return true, bl.Cancel("entered twice", b.actor, creditNow())
		})
	}))
	listBills := func(f query.BillFilter) []string {
		p, err := adapters.BillReader{Reader: adapters.NewReader(pool, b.tx)}.ListPage(ctx, b.tid, f, query.Page{PageSize: 50})
		return rowIDs(t, p, err, func(r query.BillRow) string { return r.ID })
	}

	early, late := b.order(b.supplier, 1, listDay(1).Add(12*time.Hour)), b.order(b.supplier, 2, listDay(20).Add(12*time.Hour))
	listOrders := func(f query.OrderFilter) []string {
		p, err := adapters.OrderReader{Reader: adapters.NewReader(pool, b.tx)}.ListPage(ctx, b.tid, nil, f, query.Page{PageSize: 50})
		return rowIDs(t, p, err, func(r query.OrderRow) string { return r.ID })
	}

	today := creditDay
	overdue := b.challan(b.supplier, 1, today.AddDate(0, 0, -jobwork.ReturnWindowDays-5)).ID().String()
	soon := b.challan(b.supplier, 2, today.AddDate(0, 0, -jobwork.ReturnWindowDays+5)).ID().String()
	fresh := b.challan(b.supplier, 3, today.AddDate(0, 0, -5)).ID().String()
	listChallans := func(due, jobWorker string) []string {
		f, err := query.ListChallansQuery{ReturnDue: due, JobWorker: jobWorker, Today: today}.Filter()
		require.NoError(t, err)
		p, err := adapters.JobWorkReader{Reader: adapters.NewReader(pool, b.tx)}.ListPage(ctx, b.tid, f, query.Page{PageSize: 50})
		return rowIDs(t, p, err, func(r query.ChallanRow) string { return r.ID })
	}

	for _, sup := range []string{"", b.supplier.String()} {
		assert.ElementsMatch(t, []string{received}, listReceipts(query.ReceiptFilter{Supplier: sup, Status: "received"}), "receipts received, supplier %q", sup)
		assert.ElementsMatch(t, []string{pending}, listReceipts(query.ReceiptFilter{Supplier: sup, Status: "pending"}), "receipts pending, supplier %q", sup)
		assert.ElementsMatch(t, []string{cancelled.ID().String()}, listReceipts(query.ReceiptFilter{Supplier: sup, Status: "cancelled"}), "receipts cancelled, supplier %q", sup)
		assert.ElementsMatch(t, []string{received}, listReceipts(query.ReceiptFilter{Supplier: sup, ToBill: true}), "receipts to bill, supplier %q", sup)
		assert.ElementsMatch(t, []string{received, pending}, listReceipts(query.ReceiptFilter{Supplier: sup, Dates: query.DateRange{From: listDay(10), To: listDay(11)}}), "receipt dates, supplier %q", sup)

		assert.ElementsMatch(t, []string{live}, listBills(query.BillFilter{Supplier: sup, Status: "live"}), "bills live, supplier %q", sup)
		assert.ElementsMatch(t, []string{dead.ID().String()}, listBills(query.BillFilter{Supplier: sup, Status: "cancelled"}), "bills cancelled, supplier %q", sup)
		assert.ElementsMatch(t, []string{live}, listBills(query.BillFilter{Supplier: sup, Dates: query.DateRange{From: listDay(10), To: listDay(11)}}), "bill dates, supplier %q", sup)

		assert.ElementsMatch(t, []string{early}, listOrders(query.OrderFilter{Supplier: sup, Dates: query.DateRange{From: listDay(1), To: listDay(1)}}), "order dates, supplier %q", sup)
		assert.ElementsMatch(t, []string{early, late}, listOrders(query.OrderFilter{Supplier: sup, Dates: query.DateRange{From: listDay(1), To: listDay(20)}}), "order dates to include the last day, supplier %q", sup)

		assert.ElementsMatch(t, []string{overdue}, listChallans("overdue", sup), "challans overdue, job worker %q", sup)
		assert.ElementsMatch(t, []string{soon}, listChallans("soon", sup), "challans due soon, job worker %q", sup)
		assert.ElementsMatch(t, []string{overdue, soon, fresh}, listChallans("", sup), "challans, job worker %q", sup)
	}
	assert.Empty(t, listReceipts(query.ReceiptFilter{Supplier: other.String()}))
	assert.Empty(t, listBills(query.BillFilter{Supplier: other.String()}))
	assert.Empty(t, listOrders(query.OrderFilter{Supplier: other.String()}))
	assert.Empty(t, listChallans("", other.String()))
}

// q: the reads that resolve it (supplier name prefix, document reference), and what a list keeps for what they answer.
func TestPurchaseSearch_ResolvesNamesAndReferences(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool := t.Context(), purchasePool(t)
	sunrise := b.namedSupplier("Sunrise Cartons")
	blue := b.namedSupplier("Blue Sun Traders")
	reader := adapters.NewReader(pool, b.tx)
	receiptReader, billReader := adapters.ReceiptReader{Reader: adapters.NewReader(pool, b.tx)}, adapters.BillReader{Reader: adapters.NewReader(pool, b.tx)}

	names, err := reader.SupplierIDsByName(ctx, b.tid, "sUn", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{sunrise.String()}, names, "the name starts with q, in any case")
	names, err = reader.SupplierIDsByName(ctx, tenancy.ID(ids.NewV7().String()), "sun", 10)
	require.NoError(t, err)
	assert.Empty(t, names, "another company's suppliers")

	rc := b.receipt(sunrise, 1, "DC-771", listDay(10), false).ID().String()
	blueRC := b.receipt(blue, 2, "DC-882", listDay(10), false).ID().String()
	bl := b.supplierBill(sunrise, 1, "INV/4455", listDay(10), rc).ID().String()
	b.supplierBill(blue, 2, "INV/9900", listDay(10), blueRC)

	docs, err := receiptReader.DocumentIDsByRef(ctx, b.tid, "DC771", 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{rc}, docs, "the supplier's challan number")
	docs, err = billReader.DocumentIDsByRef(ctx, b.tid, "INV4455", 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{bl}, docs, "the supplier's invoice number")

	list := func(s query.Search) (receipts, bills []string) {
		p := query.Page{PageSize: 50, Search: s}
		rp, err := receiptReader.ListPage(ctx, b.tid, query.ReceiptFilter{}, p)
		receipts = rowIDs(t, rp, err, func(r query.ReceiptRow) string { return r.ID })
		bp, err := billReader.ListPage(ctx, b.tid, query.BillFilter{}, p)
		return receipts, rowIDs(t, bp, err, func(r query.BillRow) string { return r.ID })
	}
	gotReceipts, gotBills := list(query.Search{Restricted: true, SupplierIDs: []string{sunrise.String()}})
	assert.Equal(t, []string{rc}, gotReceipts)
	assert.Equal(t, []string{bl}, gotBills)
	gotReceipts, gotBills = list(query.Search{Number: 1})
	assert.Equal(t, []string{rc}, gotReceipts, "the document number")
	assert.Equal(t, []string{bl}, gotBills, "the document number")
	gotReceipts, _ = list(query.Search{DocumentIDs: []string{rc}})
	assert.Equal(t, []string{rc}, gotReceipts)
	gotReceipts, gotBills = list(query.Search{Restricted: true})
	assert.Empty(t, gotReceipts, "a name nobody has")
	assert.Empty(t, gotBills, "a name nobody has")

	wanted, noise := b.order(sunrise, 1, creditNow()), b.order(blue, 2, creditNow())
	orders := func(s query.Search) []string {
		p, err := adapters.OrderReader{Reader: adapters.NewReader(pool, b.tx)}.ListPage(ctx, b.tid, nil, query.OrderFilter{}, query.Page{PageSize: 50, Search: s})
		return rowIDs(t, p, err, func(r query.OrderRow) string { return r.ID })
	}
	assert.Equal(t, []string{wanted}, orders(query.Search{Restricted: true, SupplierIDs: []string{sunrise.String()}}))
	assert.Equal(t, []string{noise}, orders(query.Search{Number: 2}))

	challan := b.challan(sunrise, 1, listDay(10)).ID().String()
	b.challan(blue, 2, listDay(10))
	challans := func(s query.Search) []string {
		p, err := adapters.JobWorkReader{Reader: adapters.NewReader(pool, b.tx)}.ListPage(ctx, b.tid, query.ChallanFilter{}, query.Page{PageSize: 50, Search: s})
		return rowIDs(t, p, err, func(r query.ChallanRow) string { return r.ID })
	}
	assert.Equal(t, []string{challan}, challans(query.Search{Restricted: true, SupplierIDs: []string{sunrise.String()}}))
	assert.Equal(t, []string{challan}, challans(query.Search{Number: 1}))
}

// The payments list: every sort, the filters, q over supplier name, reference and number, and the cursor.
func TestPaymentList_SortsFiltersSearchesAndPages(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool := t.Context(), purchasePool(t)
	sup := b.namedSupplier("Sunrise Cartons")
	pay := func(seq, amount int64, method payment.Method, ref string, on time.Time) payment.ID {
		p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: sup.String(), AmountPaise: amount, Method: method, Reference: ref, PaidOn: on, Now: creditNow()})
		require.NoError(t, err)
		require.NoError(t, b.underMoneyLock(sup, func(ctx context.Context) error {
			return adapters.NewPaymentRepository(pool, b.tx).Add(ctx, p)
		}))
		return p.ID()
	}
	day1, day2, day3 := creditDay, creditDay.AddDate(0, 0, -1), creditDay.AddDate(0, 0, -2)
	a := pay(1, 30_000, payment.MethodNEFT, "UTR-ALPHA", day3)
	cash := pay(2, 10_000, payment.MethodCash, "", day2)
	c := pay(3, 20_000, payment.MethodUPI, "UTR-BRAVO", day1)
	err := b.cancelPayment(b.tx).Handle(ctx, b.cancelCmd(cash, "entered twice"))
	require.NoError(t, err)

	h := query.NewListPaymentsHandler(adapters.PaymentReader{Reader: adapters.NewReader(pool, b.tx)})
	read := func(q query.ListPaymentsQuery) ([]string, pagination.Cursor) {
		q.TenantID = b.tid
		if q.Sort.Key == "" {
			q.Sort = listquery.Sort{Key: "date", Dir: "desc"}
		}
		p, err := h.Handle(ctx, q)
		ids := rowIDs(t, p, err, func(r query.PaymentRow) string { return r.ID })
		var next pagination.Cursor
		if p.NextCursor != "" {
			bind := q.Filter.Filtered(pagination.BindTenant(pagination.ListPurchasePayments, b.tid), q.Q)
			next, err = pagination.DecodeFor(p.NextCursor, bind, q.Sort.String(), pagination.ValueNum)
			require.NoError(t, err)
		}
		return ids, next
	}
	want := func(q query.ListPaymentsQuery, what string, ps ...payment.ID) {
		got, _ := read(q)
		wantIDs := []string{}
		for _, p := range ps {
			wantIDs = append(wantIDs, p.String())
		}
		assert.Equal(t, wantIDs, got, what)
	}
	sortBy := func(key, dir string) listquery.Sort { return listquery.Sort{Key: key, Dir: listquery.Dir(dir)} }

	want(query.ListPaymentsQuery{}, "date:desc", c, cash, a)
	want(query.ListPaymentsQuery{Sort: sortBy("date", "asc")}, "date:asc", a, cash, c)
	want(query.ListPaymentsQuery{Sort: sortBy("amount", "desc")}, "amount:desc", a, c, cash)
	want(query.ListPaymentsQuery{Sort: sortBy("amount", "asc")}, "amount:asc", cash, c, a)
	want(query.ListPaymentsQuery{Filter: query.PaymentFilter{Statuses: []string{"cancelled"}}}, "cancelled, still listed", cash)
	want(query.ListPaymentsQuery{Sort: sortBy("date", "asc"), Filter: query.PaymentFilter{Statuses: []string{"unapplied"}}}, "unapplied", a, c)
	want(query.ListPaymentsQuery{Filter: query.PaymentFilter{Methods: []string{"neft", "upi"}}}, "methods", c, a)
	want(query.ListPaymentsQuery{Filter: query.PaymentFilter{PaidFrom: &day2, PaidTo: &day1}}, "paid between, both days in", c, cash)
	want(query.ListPaymentsQuery{Q: "utr-bra"}, "q: the reference, in any case", c)
	want(query.ListPaymentsQuery{Q: "sun"}, "q: the supplier's name", c, cash, a)
	want(query.ListPaymentsQuery{Q: "zzz"}, "q: nothing")
	want(query.ListPaymentsQuery{Q: docnumber.Format(docnumber.KindPayment, 3)}, "q: the payment's number", c)

	first, next := read(query.ListPaymentsQuery{Sort: sortBy("amount", "desc"), PageSize: 2})
	assert.Equal(t, []string{a.String(), c.String()}, first)
	second, end := read(query.ListPaymentsQuery{Sort: sortBy("amount", "desc"), PageSize: 2, Cursor: next})
	assert.Equal(t, []string{cash.String()}, second)
	assert.Empty(t, end)
}
