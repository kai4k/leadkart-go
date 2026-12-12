package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// day renders a date-only value ("2026-11-30"); the zero time renders "".
func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.DateOnly)
}

func dayPtr(t *time.Time) *string {
	if t == nil || t.IsZero() {
		return nil
	}
	s := day(*t)
	return &s
}

func dayZeroNil(t time.Time) *string { return dayPtr(&t) }

func number(k docnumber.Kind, seq int64) string { return docnumber.Format(k, seq) }

// parseDay parses a YYYY-MM-DD request field; ok is false for a malformed value. An empty value is the zero time.
func parseDay(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.DateOnly, s)
	return t, err == nil
}

// listOf maps a keyset page of rows to its wire envelope.
func listOf[R, D any](p pagination.Page[R], conv func(R) D) ListResponse[D] { // arch-test:bare-any-generic — a JSON envelope mapper; both types are only marshalled.
	out := ListResponse[D]{Items: make([]D, 0, len(p.Items)), HasMore: p.HasMore, NextCursor: p.NextCursor}
	for _, r := range p.Items {
		out.Items = append(out.Items, conv(r))
	}
	return out
}

func linked(in []query.LinkedDoc) []LinkedDocDto {
	out := make([]LinkedDocDto, 0, len(in))
	for _, d := range in {
		kind := docnumber.KindGoodsReceipt
		if d.Kind == "bill" {
			kind = docnumber.KindBill
		}
		out = append(out, LinkedDocDto{Kind: d.Kind, ID: d.ID, Number: number(kind, d.Number), Label: d.Label})
	}
	return out
}

func supplierDto(v query.SupplierView) SupplierDto {
	s, d := v.Supplier, v.Supplier.Details()
	out := SupplierDto{ID: s.ID().String(), Name: d.Name, Kind: string(d.Kind), GSTIN: d.GSTIN, PAN: d.PAN, StateCode: d.StateCode, Address: d.Address,
		Phone: d.Phone, Email: d.Email, PaymentTermsDays: d.PaymentTermsDays, MSMEUdyam: d.MSMEUdyam, MSMECategory: string(d.MSMECategory),
		DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence, IsActive: s.IsActive(),
		Version: s.Version(), CreatedAt: s.CreatedAt(), UpdatedAt: s.UpdatedAt()}
	out.MissingFields, out.Incomplete = supplierGaps(completeness.Fields(s.MissingFields()))
	if v.BalanceShown {
		out.OutstandingPaise, out.OnAccountPaise = &v.OutstandingPaise, &v.OnAccountPaise
	}
	return out
}

func supplierRowDto(r query.SupplierRow) SupplierRowDto {
	out := SupplierRowDto{ID: r.ID, Name: r.Name, Kind: r.Kind, GSTIN: r.GSTIN, StateCode: r.StateCode, Phone: r.Phone, PaymentTermsDays: r.PaymentTermsDays,
		MSMECategory: r.MSMECategory, IsActive: r.Active, CreatedAt: r.CreatedAt}
	out.MissingFields, out.Incomplete = supplierGaps(r.MissingFields)
	return out
}

// supplierGaps is the missing_fields and incomplete members of a supplier: each gap with what it blocks.
func supplierGaps(fields []string) ([]completeness.Gap, bool) {
	return completeness.GapsOf(completeness.KindSupplier, fields), len(fields) > 0
}

func ledgerRowDto(r query.LedgerRow) LedgerRowDto {
	kind := docnumber.KindBill
	switch r.Kind {
	case "payment":
		kind = docnumber.KindPayment
	case "debit_note":
		kind = docnumber.KindDebitNote
	}
	num := number(kind, r.Number)
	if r.Kind == query.PayableOpeningBill {
		num = r.DocNumber // the old books' number: an opening has no LeadKart number
	}
	return LedgerRowDto{Kind: r.Kind, DocumentID: r.DocID, Number: num, Date: day(r.DocDate), DebitPaise: r.DebitPaise,
		CreditPaise: r.CreditPaise, CreatedAt: r.CreatedAt}
}

func materialDto(v query.MaterialStock) MaterialDto {
	m, d := v.Material, v.Material.Details()
	return MaterialDto{ID: m.ID().String(), Name: d.Name, Unit: d.Unit, HSN: d.HSN, GSTRateBps: d.GSTRateBps, ReorderLevel: d.ReorderLevel,
		QuantityOnHand: m.OnHand(), IsActive: m.IsActive(), Version: m.Version(), CreatedAt: m.CreatedAt(), UpdatedAt: m.UpdatedAt()}
}

func materialRowDto(r query.MaterialRow) MaterialRowDto {
	return MaterialRowDto{ID: r.ID, Name: r.Name, Unit: r.Unit, HSN: r.HSN, GSTRateBps: r.GSTRateBps, ReorderLevel: r.ReorderLevel,
		QuantityOnHand: r.OnHand, IsActive: r.Active, CreatedAt: r.CreatedAt}
}

func movementDto(r query.MovementRow) MovementDto {
	return MovementDto{ID: r.ID, Kind: r.Kind, Quantity: r.Quantity, OnHandAfter: r.OnHandAfter, Reference: r.Reference, OccurredAt: r.OccurredAt}
}

func orderDto(v query.OrderView) PurchaseOrderDto {
	po := v.Order
	lines := make([]POLineDto, 0, len(po.Lines()))
	for _, l := range po.Lines() {
		lines = append(lines, POLineDto{LineNo: l.LineNo, Kind: string(l.Kind), ItemID: l.ItemID, Description: l.Description, HSN: l.HSN, GSTRateBps: l.GSTRateBps,
			OrderedQty: l.OrderedQty, FreeQty: l.FreeQty, RatePaise: l.RatePaise, ReceivedQty: l.ReceivedQty, ReceivedFreeQty: l.ReceivedFreeQty})
	}
	return PurchaseOrderDto{ID: po.ID().String(), Number: number(docnumber.KindPurchaseOrder, po.NumberSeq()), SupplierID: po.SupplierID(), SupplierName: v.SupplierName,
		State: string(po.State()), ExpectedOn: dayPtr(po.ExpectedOn()), Notes: po.Notes(), Reason: po.Reason(), Lines: lines, TotalPaise: po.Total(),
		Receipts: linked(v.Receipts), Version: po.Version(), CreatedAt: po.CreatedAt(), UpdatedAt: po.UpdatedAt()}
}

func orderRowDto(r query.OrderRow) PurchaseOrderRowDto {
	return PurchaseOrderRowDto{ID: r.ID, Number: number(docnumber.KindPurchaseOrder, r.Number), SupplierID: r.SupplierID, SupplierName: r.SupplierName,
		State: r.State, ExpectedOn: dayPtr(r.ExpectedOn), TotalPaise: r.TotalPaise, CreatedAt: r.CreatedAt}
}

func receiptDto(v query.ReceiptView, now time.Time) GoodsReceiptDto {
	g := v.Receipt
	lines := make([]ReceiptLineDto, 0, len(g.Lines()))
	for _, l := range g.Lines() {
		lines = append(lines, ReceiptLineDto{LineNo: l.LineNo, Kind: string(l.Kind), ItemID: l.ItemID, Description: l.Description, POLineNo: l.POLineNo, HSN: l.HSN,
			GSTRateBps: l.GSTRateBps, BatchNumber: l.BatchNumber, MfgDate: dayZeroNil(l.MfgDate), ExpiryDate: dayZeroNil(l.ExpiryDate), MRPPaise: l.MRPPaise,
			RatePaise: l.RatePaise, ReceivedQty: l.ReceivedQty, FreeQty: l.FreeQty, RejectedQty: l.RejectedQty, BatchID: l.BatchID, BilledQty: l.BilledQty})
	}
	return GoodsReceiptDto{ID: g.ID().String(), Number: number(docnumber.KindGoodsReceipt, g.NumberSeq()), SupplierID: g.SupplierID(), SupplierName: v.SupplierName,
		PurchaseOrderID: g.PurchaseOrderID(), SupplierRef: g.SupplierRef(), ReceivedOn: day(g.ReceivedOn()), Billing: string(g.Billing()), Notes: g.Notes(),
		Lines: lines, Bills: linked(v.Bills), Version: g.Version(), CreatedAt: g.CreatedAt(),
		Status: string(g.Status()), Stalled: g.Stalled(now, messaging.SagaStallAfter), Failure: receiptFailure(g.Status(), g.Failure(), g.FailedAt())}
}

func receiptRowDto(now time.Time) func(query.ReceiptRow) GoodsReceiptRowDto {
	return func(r query.ReceiptRow) GoodsReceiptRowDto {
		return GoodsReceiptRowDto{ID: r.ID, Number: number(docnumber.KindGoodsReceipt, r.Number), SupplierID: r.SupplierID, SupplierName: r.SupplierName,
			PurchaseOrderID: r.PurchaseOrderID, SupplierRef: r.SupplierRef, ReceivedOn: day(r.ReceivedOn), Billing: r.Billing, CreatedAt: r.CreatedAt,
			Status: r.Status, Stalled: stalled(r.Status, string(goodsreceipt.StatusPending), r.RequestedAt, now),
			Failure: receiptFailure(goodsreceipt.Status(r.Status), r.Failure, r.FailedAt)}
	}
}

// receiptFailure is the failure of a failed receipt, nil for any other.
func receiptFailure(s goodsreceipt.Status, f goodsreceipt.Failure, at time.Time) *ReceiptFailureDto {
	if s != goodsreceipt.StatusFailed {
		return nil
	}
	return &ReceiptFailureDto{Code: string(f.Code), LineNo: f.LineNo, Field: f.Field, FieldCode: f.FieldCode, FailedAt: at}
}

// stalled is a pending document that Inventory has not answered for [messaging.SagaStallAfter]: derived from the
// clock on every read, never stored (nothing times a saga out).
func stalled(status, pending string, requestedAt, now time.Time) bool {
	return status == pending && now.Sub(requestedAt) >= messaging.SagaStallAfter
}

func billDto(v query.BillView) BillDto {
	b := v.Bill
	lines := make([]BillLineDto, 0, len(b.Lines()))
	for _, l := range b.Lines() {
		lines = append(lines, BillLineDto{GRNID: l.GRNID, GRNLineNo: l.GRNLineNo, Kind: l.Kind, ItemID: l.ItemID, Description: l.Description, HSN: l.HSN,
			GSTRateBps: l.GSTRateBps, Qty: l.Qty, RatePaise: l.RatePaise, TaxablePaise: l.TaxablePaise, CGSTPaise: l.CGSTPaise, SGSTPaise: l.SGSTPaise, IGSTPaise: l.IGSTPaise})
	}
	t := b.Tax()
	return BillDto{ID: b.ID().String(), Number: number(docnumber.KindBill, b.NumberSeq()), SupplierID: b.SupplierID(), SupplierName: v.SupplierName,
		InvoiceNo: b.InvoiceNo(), FiscalYear: b.FiscalYear(), BillDate: day(b.BillDate()), DueOn: day(b.DueOn()), Review: string(b.Review()),
		ITCEligible: b.ITCEligible(), SupplierState: b.SupplierState(), CompanyState: b.CompanyState(), Lines: lines, TaxablePaise: b.Taxable(),
		CGSTPaise: t.CGST, SGSTPaise: t.SGST, IGSTPaise: t.IGST, RoundOffPaise: b.RoundOff(), TotalPaise: b.Total(), PaidPaise: b.Paid(),
		DebitedPaise: b.Debited(), OutstandingPaise: b.Outstanding(), CreatedBy: b.CreatedBy().String(),
		VarianceAcceptedBy: b.VarianceAcceptedBy().String(), VarianceAcceptedAt: instantPtr(b.VarianceAcceptedAt()),
		Version: b.Version(), CreatedAt: b.CreatedAt(), UpdatedAt: b.UpdatedAt()}
}

// instantPtr is nil for the zero time (a value that never happened), else the instant.
func instantPtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func billRowDto(r query.BillRow) BillRowDto {
	return BillRowDto{ID: r.ID, Number: number(docnumber.KindBill, r.Number), SupplierID: r.SupplierID, SupplierName: r.SupplierName, InvoiceNo: r.InvoiceNo,
		BillDate: day(r.BillDate), DueOn: day(r.DueOn), Review: r.Review, TotalPaise: r.TotalPaise, OutstandingPaise: r.OutstandingPaise, CreatedAt: r.CreatedAt}
}

func payableRowDto(r query.PayableRow) PayableRowDto {
	num := number(docnumber.KindBill, r.Number)
	if r.Kind == query.PayableOpeningBill {
		num = ""
	}
	return PayableRowDto{Kind: r.Kind, ID: r.ID, Number: num, SupplierID: r.SupplierID, SupplierName: r.SupplierName, InvoiceNo: r.InvoiceNo,
		BillDate: day(r.BillDate), DueOn: day(r.DueOn), Review: r.Review, TotalPaise: r.TotalPaise, OutstandingPaise: r.OutstandingPaise, DaysPastDue: r.DaysPastDue}
}

func bucketDto(b query.Bucket) BucketDto {
	return BucketDto{Count: b.Count, AmountPaise: b.AmountPaise}
}

func ageingDto(a query.Ageing) AgeingDto {
	return AgeingDto{NotDue: bucketDto(a.NotDue), Days1To15: bucketDto(a.Days1To15), Days16To30: bucketDto(a.Days16To30), Days31To60: bucketDto(a.Days31To60),
		Over60: bucketDto(a.Over60), DueSoon: bucketDto(a.DueSoon)}
}

func paymentDto(v query.PaymentView) PaymentDto {
	p := v.Payment
	allocs := make([]AllocationDto, 0, len(p.Allocations()))
	for _, a := range p.Allocations() {
		allocs = append(allocs, AllocationDto{BillID: a.BillID, OpeningPayableID: a.OpeningPayableID, AmountPaise: a.AmountPaise})
	}
	return PaymentDto{ID: p.ID().String(), Number: number(docnumber.KindPayment, p.NumberSeq()), SupplierID: p.SupplierID(), SupplierName: v.SupplierName,
		AmountPaise: p.AmountPaise(), Method: string(p.Method()), Reference: p.Reference(), PaidOn: day(p.PaidOn()), Allocations: allocs,
		OnAccountPaise: p.OnAccountPaise(), CreatedAt: p.CreatedAt()}
}

func paymentRowDto(r query.PaymentRow) PaymentRowDto {
	return PaymentRowDto{ID: r.ID, Number: number(docnumber.KindPayment, r.Number), SupplierID: r.SupplierID, SupplierName: r.SupplierName, AmountPaise: r.AmountPaise,
		Method: r.Method, Reference: r.Reference, PaidOn: day(r.PaidOn), OnAccountPaise: r.OnAccountPaise, CreatedAt: r.CreatedAt}
}

func debitNoteDto(v query.DebitNoteView, now time.Time) DebitNoteDto {
	d := v.Note
	lines := make([]DebitNoteLineDto, 0, len(d.Lines()))
	for _, l := range d.Lines() {
		lines = append(lines, DebitNoteLineDto{LineNo: l.LineNo, ProductID: l.ProductID, BatchID: l.BatchID, GRNID: l.GRNID, GRNLineNo: l.GRNLineNo,
			BillLineNo: l.BillLineNo, Description: l.Description, HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: l.Qty, RatePaise: l.RatePaise,
			CGSTPaise: l.CGSTPaise, SGSTPaise: l.SGSTPaise, IGSTPaise: l.IGSTPaise})
	}
	cgst, sgst, igst := d.Heads()
	return DebitNoteDto{ID: d.ID().String(), Number: number(docnumber.KindDebitNote, d.NumberSeq()), SupplierID: d.SupplierID(), SupplierName: v.SupplierName,
		BillID: d.BillID(), Reason: string(d.Reason()), SupplierCreditRef: d.SupplierCreditRef(), Lines: lines, TaxablePaise: d.Taxable(),
		CGSTPaise: cgst, SGSTPaise: sgst, IGSTPaise: igst, AmountPaise: d.Amount(), Version: d.Version(), CreatedAt: d.CreatedAt(),
		Status: string(d.Status()), Stalled: d.Stalled(now, messaging.SagaStallAfter), Failure: debitNoteFailure(d.Status(), d.Failure(), d.FailedAt())}
}

func debitNoteRowDto(now time.Time) func(query.DebitNoteRow) DebitNoteRowDto {
	return func(r query.DebitNoteRow) DebitNoteRowDto {
		return DebitNoteRowDto{ID: r.ID, Number: number(docnumber.KindDebitNote, r.Number), SupplierID: r.SupplierID, SupplierName: r.SupplierName, BillID: r.BillID,
			Reason: r.Reason, SupplierCreditRef: r.SupplierCreditRef, AmountPaise: r.AmountPaise, CreatedAt: r.CreatedAt,
			Status: r.Status, Stalled: stalled(r.Status, string(debitnote.StatusPending), r.RequestedAt, now),
			Failure: debitNoteFailure(debitnote.Status(r.Status), r.Failure, r.FailedAt)}
	}
}

// debitNoteFailure is the failure of a failed note, nil for any other.
func debitNoteFailure(s debitnote.Status, f debitnote.Failure, at time.Time) *DebitNoteFailureDto {
	if s != debitnote.StatusFailed {
		return nil
	}
	return &DebitNoteFailureDto{Code: string(f.Code), BatchID: f.BatchID, FailedAt: at}
}

func challanDto(v query.ChallanView) ChallanDto {
	c := v.Challan
	lines := make([]ChallanLineDto, 0, len(c.Lines()))
	for _, l := range c.Lines() {
		lines = append(lines, ChallanLineDto{LineNo: l.LineNo, MaterialID: l.MaterialID, Description: l.Description, HSN: l.HSN, UQC: l.UQC,
			GSTRateBps: l.GSTRateBps, GoodsType: string(l.GoodsType), QtySent: l.QtySent, ValuePaise: l.ValuePaise, QtyReturned: l.QtyReturned,
			QtyConsumed: l.QtyConsumed, QtyLost: l.QtyLost, Balance: l.Balance()})
	}
	receipts := make([]ChallanReceiptDto, 0, len(c.Receipts()))
	for _, r := range c.Receipts() {
		rl := make([]ChallanReceiptLineDto, 0, len(r.Lines))
		for _, x := range r.Lines {
			rl = append(rl, ChallanReceiptLineDto{LineNo: x.LineNo, QtyReturned: x.QtyReturned, QtyConsumed: x.QtyConsumed, QtyLost: x.QtyLost})
		}
		receipts = append(receipts, ChallanReceiptDto{ReceiptNo: r.ReceiptNo, ReceivedOn: day(r.ReceivedOn), ChallanRef: r.ChallanRef,
			ChallanDate: day(r.ChallanDate), NatureOfJobWork: r.NatureOfJobWork, Lines: rl,
			FGDescription: r.FGDescription, FGQty: r.FGQty, GRNID: r.GRNID})
	}
	return ChallanDto{ID: c.ID().String(), Number: number(docnumber.KindJobWork, c.NumberSeq()), JobWorkerID: c.JobWorkerID(), JobWorkerName: v.JobWorkerName,
		ChallanDate: day(c.ChallanDate()), ReturnDueOn: day(c.ReturnDueOn()), Purpose: c.Purpose(), State: string(c.State()), Lines: lines, Receipts: receipts,
		TotalValue: c.TotalValue(), Version: c.Version(), CreatedAt: c.CreatedAt(), UpdatedAt: c.UpdatedAt()}
}

func challanRowDto(r query.ChallanRow) ChallanRowDto {
	return ChallanRowDto{ID: r.ID, Number: number(docnumber.KindJobWork, r.Number), JobWorkerID: r.JobWorkerID, JobWorkerName: r.JobWorkerName,
		ChallanDate: day(r.ChallanDate), State: r.State, ValuePaise: r.ValuePaise, CreatedAt: r.CreatedAt}
}

func balanceDto(r query.BalanceRow) BalanceDto {
	return BalanceDto{JobWorkerID: r.JobWorkerID, JobWorkerName: r.JobWorkerName, MaterialID: r.MaterialID, Description: r.Description, UQC: r.UQC,
		QtySent: r.QtySent, QtyReturned: r.QtyReturned, QtyConsumed: r.QtyConsumed, Balance: r.Balance, OldestChallanDate: dayPtr(r.OldestChallanDate)}
}

func itc04Dto(v query.Itc04) Itc04Dto {
	out := Itc04Dto{From: day(v.From), To: day(v.To), Sent: make([]Itc04SentDto, 0, len(v.Sent)), Received: make([]Itc04ReceivedDto, 0, len(v.Received))}
	for _, s := range v.Sent {
		out.Sent = append(out.Sent, Itc04SentDto{ChallanNo: s.ChallanNo, ChallanDate: day(s.ChallanDate), GSTIN: s.GSTIN, StateCode: s.StateCode, JobWorker: s.JobWorker,
			LineNo: s.LineNo, Description: s.Description, HSN: s.HSN, UQC: s.UQC, Qty: s.Qty, ValuePaise: s.ValuePaise, GSTRateBps: s.GSTRateBps,
			GoodsType: s.GoodsType, IGSTBps: s.Rates.IGSTBps, CGSTBps: s.Rates.CGSTBps, SGSTBps: s.Rates.SGSTBps})
	}
	for _, r := range v.Received {
		out.Received = append(out.Received, Itc04ReceivedDto{ChallanNo: r.ChallanNo, ChallanDate: day(r.ChallanDate), GSTIN: r.GSTIN, StateCode: r.StateCode, JobWorker: r.JobWorker,
			ReceiptNo: r.ReceiptNo, ReceivedOn: day(r.ReceivedOn), ReceiptRef: r.ReceiptRef, JobWorkerChallanDate: day(r.JobWorkerChallanDate),
			NatureOfJobWork: r.NatureOfJobWork, LineNo: r.LineNo, Description: r.Description, HSN: r.HSN, UQC: r.UQC,
			QtyReturned: r.QtyReturned, QtyConsumed: r.QtyConsumed, QtyLost: r.QtyLost})
	}
	return out
}

// summaryDto shapes the summary to the sections the caller may read (PUR-I5): the rest stay absent.
func summaryDto(s query.Summary) SummaryDto {
	var out SummaryDto
	sec := s.Sections
	if sec.Orders {
		awaiting := make([]PurchaseOrderRowDto, 0, len(s.Awaiting))
		for _, o := range s.Awaiting {
			awaiting = append(awaiting, orderRowDto(o))
		}
		out.OrdersAwaiting, out.OrdersLate, out.OrdersDueToday, out.Awaiting = &s.OrdersAwaiting, &s.OrdersLate, &s.OrdersDueToday, &awaiting
	}
	if sec.Billing {
		out.ReceiptsToBill, out.BillsHeld = &s.ReceiptsToBill, &s.BillsHeld
	}
	if sec.Materials {
		out.MaterialsBelowReorder = &s.MaterialsBelowReorder
	}
	if sec.Payables {
		due := make([]PayableRowDto, 0, len(s.Due))
		for _, d := range s.Due {
			due = append(due, payableRowDto(d))
		}
		ag := ageingDto(s.Ageing)
		out.Ageing, out.Due = &ag, &due
	}
	return out
}

// errDate is the 400 detail of a malformed date field.
func errDate(field string) string { return field + " must be a date as YYYY-MM-DD" }
