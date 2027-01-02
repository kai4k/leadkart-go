package bridges

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// DocumentPurchases answers the documents module's readers of Purchase documents from Purchase's
// queries (and Inventory's, for batch numbers).
type DocumentPurchases struct {
	Orders     purchasequery.GetOrderHandler
	Bills      purchasequery.GetBillHandler
	DebitNotes purchasequery.GetDebitNoteHandler
	Challans   purchasequery.GetChallanHandler
	Batches    inventoryquery.GetBatchHandler
}

// PurchaseOrder answers one order.
func (b DocumentPurchases) PurchaseOrder(ctx context.Context, tenantID tenancy.ID, id string) (documentsquery.PurchaseOrderFacts, error) {
	var none documentsquery.PurchaseOrderFacts
	v, err := b.Orders.Handle(ctx, purchasequery.GetOrderQuery{TenantID: tenantID, OrderID: purchaseorder.ID(id)})
	if errors.Is(err, purchaseorder.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	po := v.Order
	var parties company.Parties // none for a draft, which is not printed
	if po.Parties() != nil {
		parties = *po.Parties()
	}
	facts := documentsquery.PurchaseOrderFacts{
		Number: purchasequery.PurchaseOrderNumber(po.NumberSeq()), Date: purchasequery.PrintDay(po.CreatedAt()),
		ExpectedOn: po.ExpectedOn(), Draft: po.State() == purchaseorder.StateDraft,
		Cancelled: po.State() == purchaseorder.StateCancelled, Notes: po.Notes(), Version: po.Version(),
		Seller: purchaseSellerFacts(parties.Seller), Supplier: documentsquery.SupplierFacts(parties.Supplier),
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
func (b DocumentPurchases) DebitNote(ctx context.Context, tenantID tenancy.ID, id string) (documentsquery.DebitNoteFacts, error) {
	var none documentsquery.DebitNoteFacts
	v, err := b.DebitNotes.Handle(ctx, purchasequery.GetDebitNoteQuery{TenantID: tenantID, NoteID: debitnote.ID(id)})
	if errors.Is(err, debitnote.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	note := v.Note
	cgst, sgst, igst := note.Heads()
	facts := documentsquery.DebitNoteFacts{
		Number: purchasequery.DebitNoteNumber(note.NumberSeq()), Date: note.NoteDate(),
		Confirmed: note.Status() == debitnote.StatusIssued, Reason: debitNoteReason(note), Version: note.Version(),
		Seller: purchaseSellerFacts(note.Parties().Seller), Supplier: documentsquery.SupplierFacts(note.Parties().Supplier),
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
func (b DocumentPurchases) JobWorkChallan(ctx context.Context, tenantID tenancy.ID, id string) (documentsquery.JobWorkChallanFacts, error) {
	var none documentsquery.JobWorkChallanFacts
	v, err := b.Challans.Handle(ctx, purchasequery.GetChallanQuery{TenantID: tenantID, ChallanID: jobwork.ID(id)})
	if errors.Is(err, jobwork.ErrNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	challan := v.Challan
	facts := documentsquery.JobWorkChallanFacts{
		Number: purchasequery.ChallanNumber(challan.NumberSeq()), Date: challan.ChallanDate(), ReturnDueOn: challan.ReturnDueOn(),
		Purpose: challan.Purpose(), Version: challan.Version(), TotalPaise: challan.TotalValue(),
		Seller: purchaseSellerFacts(challan.Parties().Seller), JobWorker: documentsquery.SupplierFacts(challan.Parties().Supplier),
	}
	for _, l := range challan.Lines() {
		facts.Lines = append(facts.Lines, documentsquery.JobWorkLineFacts{
			Description: l.Description, HSN: l.HSN, UQC: l.UQC, Quantity: l.QtySent, ValuePaise: l.ValuePaise,
			GSTRateBps: int32(l.GSTRateBps), //nolint:gosec // G115: a GST rate is at most 10000
		})
	}
	return facts, nil
}

func (b DocumentPurchases) batchNumber(ctx context.Context, tenantID tenancy.ID, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	v, err := b.Batches.Handle(ctx, inventoryquery.GetBatchQuery{TenantID: tenantID, BatchID: batch.ID(id)})
	if err != nil {
		return "", fmt.Errorf("batch of the line: %w", err)
	}
	return v.BatchNumber, nil
}

// debitNoteReason is the printed reason: the kind, then the note's own words if it has any.
func debitNoteReason(n *debitnote.DebitNote) string {
	if n.ReasonText() == "" {
		return reasonText(n.Reason())
	}
	return reasonText(n.Reason()) + ": " + n.ReasonText()
}

// reasonText is a debit note's reason as words: "rate_difference" prints "Rate difference".
func reasonText(r debitnote.Reason) string {
	words := strings.ReplaceAll(string(r), "_", " ")
	if words == "" {
		return ""
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

func purchaseSellerFacts(s company.Seller) documentsquery.SellerFacts {
	facts := documentsquery.SellerFacts{
		Company: documentsquery.CompanyFacts{
			LegalName: s.LegalName, DisplayName: s.DisplayName, Street: s.Street, City: s.City, District: s.District,
			Pincode: s.Pincode, StateCode: s.StateCode, GSTIN: s.GSTIN, PAN: s.PAN,
		},
		Print: documentsquery.PrintFacts{
			LogoFileID: s.LogoFileID, SignatureFileID: s.SignatureFileID, Phone: s.Phone, Email: s.Email,
			Website: s.Website, SignatoryName: s.SignatoryName, SignatoryTitle: s.SignatoryTitle,
		},
	}
	for _, l := range s.Licences {
		facts.Licences = append(facts.Licences, documentsquery.LicenceFacts(l))
	}
	return facts
}
