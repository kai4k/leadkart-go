package bridges

import (
	"context"
	"errors"
	"fmt"
	"strings"

	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// DocumentPurchases answers the documents module's readers of Purchase documents from Purchase's
// queries (and Inventory's, for batch numbers).
type DocumentPurchases struct {
	Suppliers  purchasequery.GetSupplierHandler
	Orders     purchasequery.GetOrderHandler
	Bills      purchasequery.GetBillHandler
	DebitNotes purchasequery.GetDebitNoteHandler
	Challans   purchasequery.GetChallanHandler
	Batches    inventoryquery.GetBatchHandler
}

// PurchaseOrder answers one order.
func (b DocumentPurchases) PurchaseOrder(ctx context.Context, tenantID tenant.ID, id string) (documentsquery.PurchaseOrderFacts, error) {
	var none documentsquery.PurchaseOrderFacts
	v, err := b.Orders.Handle(ctx, purchasequery.GetOrderQuery{TenantID: tenantID, OrderID: purchaseorder.ID(id)})
	if errors.Is(err, purchaseorder.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	po := v.Order
	party, err := b.party(ctx, tenantID, po.SupplierID())
	if err != nil {
		return none, err
	}
	facts := documentsquery.PurchaseOrderFacts{
		Number: purchasequery.PurchaseOrderNumber(po.NumberSeq()), Date: purchasequery.PrintDay(po.CreatedAt()),
		ExpectedOn: po.ExpectedOn(), Draft: po.State() == purchaseorder.StateDraft,
		Cancelled: po.State() == purchaseorder.StateCancelled, Notes: po.Notes(), Version: po.Version(), Supplier: party,
	}
	for _, l := range po.Lines() {
		facts.Lines = append(facts.Lines, documentsquery.PurchaseOrderLineFacts{
			Description: l.Description, HSN: l.HSN, Quantity: l.OrderedQty, FreeQuantity: l.FreeQty,
			RatePaise: l.RatePaise, GSTRateBps: int32(l.GSTRateBps), //nolint:gosec // G115: a GST rate is at most 10000
			TaxablePaise: l.Taxable(), TaxPaise: l.TaxPaise, AmountPaise: l.Total(),
		})
	}
	return facts, nil
}

// DebitNote answers one note with the supplier's bill it is against, when it names one.
func (b DocumentPurchases) DebitNote(ctx context.Context, tenantID tenant.ID, id string) (documentsquery.DebitNoteFacts, error) {
	var none documentsquery.DebitNoteFacts
	v, err := b.DebitNotes.Handle(ctx, purchasequery.GetDebitNoteQuery{TenantID: tenantID, NoteID: debitnote.ID(id)})
	if errors.Is(err, debitnote.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	note := v.Note
	party, err := b.party(ctx, tenantID, note.SupplierID())
	if err != nil {
		return none, err
	}
	cgst, sgst, igst := note.Heads()
	facts := documentsquery.DebitNoteFacts{
		Number: purchasequery.DebitNoteNumber(note.NumberSeq()), Date: purchasequery.PrintDay(note.CreatedAt()),
		Confirmed: note.Status() == debitnote.StatusIssued, Reason: reasonText(note.Reason()), Version: note.Version(), Supplier: party,
		TaxablePaise: note.Taxable(), CGSTPaise: cgst, SGSTPaise: sgst, IGSTPaise: igst, AmountPaise: note.Amount(),
	}
	if note.BillID() != "" {
		against, err := b.Bills.Handle(ctx, purchasequery.GetBillQuery{TenantID: tenantID, BillID: bill.ID(note.BillID())})
		if err != nil {
			return none, fmt.Errorf("bill of the note: %w", err)
		}
		date := against.Bill.BillDate()
		facts.BillNumber, facts.BillDate = against.Bill.InvoiceNo(), &date
	}
	for _, l := range note.Lines() {
		number, err := b.batchNumber(ctx, tenantID, l.BatchID)
		if err != nil {
			return none, err
		}
		facts.Lines = append(facts.Lines, documentsquery.DebitNoteLineFacts{
			Description: l.Description, HSN: l.HSN, BatchNumber: number, Quantity: l.Qty, RatePaise: l.RatePaise,
			GSTRateBps:   int32(l.GSTRateBps), //nolint:gosec // G115: a GST rate is at most 10000
			TaxablePaise: l.Taxable(), CGSTPaise: l.CGSTPaise, SGSTPaise: l.SGSTPaise, IGSTPaise: l.IGSTPaise, AmountPaise: l.Total(),
		})
	}
	return facts, nil
}

// JobWorkChallan answers one delivery challan.
func (b DocumentPurchases) JobWorkChallan(ctx context.Context, tenantID tenant.ID, id string) (documentsquery.JobWorkChallanFacts, error) {
	var none documentsquery.JobWorkChallanFacts
	v, err := b.Challans.Handle(ctx, purchasequery.GetChallanQuery{TenantID: tenantID, ChallanID: jobwork.ID(id)})
	if errors.Is(err, jobwork.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	challan := v.Challan
	party, err := b.party(ctx, tenantID, challan.JobWorkerID())
	if err != nil {
		return none, err
	}
	facts := documentsquery.JobWorkChallanFacts{
		Number: purchasequery.ChallanNumber(challan.NumberSeq()), Date: challan.ChallanDate(), ReturnDueOn: challan.ReturnDueOn(),
		Purpose: challan.Purpose(), Version: challan.Version(), JobWorker: party, TotalPaise: challan.TotalValue(),
	}
	for _, l := range challan.Lines() {
		facts.Lines = append(facts.Lines, documentsquery.JobWorkLineFacts{
			Description: l.Description, HSN: l.HSN, UQC: l.UQC, Quantity: l.QtySent, ValuePaise: l.ValuePaise,
			GSTRateBps: int32(l.GSTRateBps), //nolint:gosec // G115: a GST rate is at most 10000
		})
	}
	return facts, nil
}

// party is the supplier or job worker a document is addressed to; a document always has one, so one
// that is missing is a fault, not an absent document.
func (b DocumentPurchases) party(ctx context.Context, tenantID tenant.ID, id string) (documentsquery.SupplierFacts, error) {
	v, err := b.Suppliers.Handle(ctx, purchasequery.GetSupplierQuery{TenantID: tenantID, SupplierID: supplier.ID(id)})
	if err != nil {
		return documentsquery.SupplierFacts{}, fmt.Errorf("supplier of the document: %w", err)
	}
	d := v.Supplier.Details()
	return documentsquery.SupplierFacts{
		Name: d.Name, Address: d.Address, StateCode: d.StateCode, GSTIN: d.GSTIN, PAN: d.PAN,
		DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence, Phone: d.Phone, Email: d.Email,
	}, nil
}

func (b DocumentPurchases) batchNumber(ctx context.Context, tenantID tenant.ID, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	v, err := b.Batches.Handle(ctx, inventoryquery.GetBatchQuery{TenantID: tenantID, BatchID: batch.ID(id)})
	if err != nil {
		return "", fmt.Errorf("batch of the line: %w", err)
	}
	return v.BatchNumber, nil
}

// reasonText is a debit note's reason as words: "rate_difference" prints "Rate difference".
func reasonText(r debitnote.Reason) string {
	words := strings.ReplaceAll(string(r), "_", " ")
	if words == "" {
		return ""
	}
	return strings.ToUpper(words[:1]) + words[1:]
}
