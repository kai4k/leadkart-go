package bridges

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// DocumentSales answers the documents module's sales reader from Orders, Dispatch and CRM. Every
// read goes through a lead-scoped query of the owning module.
type DocumentSales struct {
	Invoices     ordersquery.GetInvoiceHandler
	Receivables  ordersquery.OrderReceivableHandler
	ByOrder      ordersquery.GetInvoiceByOrderHandler
	CreditNotes  ordersquery.GetCreditNoteHandler
	Receipts     ordersquery.GetReceiptHandler
	Applications ordersquery.ListCreditApplicationsHandler
	Notes        dispatchquery.GetConsignmentNoteHandler
	Customers    crmquery.LeadPartyHandler
	Statements   ordersquery.GetCustomerStatementHandler
}

// Invoice answers one invoice as issued.
func (b DocumentSales) Invoice(ctx context.Context, q documentsquery.SalesQuery) (documentsquery.InvoiceFacts, error) {
	v, err := b.invoice(ctx, q.TenantID, q.SourceID, q.Scope)
	if err != nil {
		return documentsquery.InvoiceFacts{}, err
	}
	lines, err := invoiceLines(v)
	if err != nil {
		return documentsquery.InvoiceFacts{}, err
	}
	owed, err := b.Receivables.Handle(ctx, ordersquery.OrderReceivableQuery{TenantID: q.TenantID, InvoiceID: v.ID})
	if err != nil {
		return documentsquery.InvoiceFacts{}, err
	}
	facts := documentsquery.InvoiceFacts{
		Number: v.NumberDisplay, Date: printDay(v.IssuedAt), TermsDays: v.TermsDays,
		Seller: sellerFacts(v.Seller), Buyer: buyerParty(v.Buyer), PlaceOfSupply: v.Tax.PlaceOfSupply,
		Lines: lines,
		Totals: documentsquery.TotalsFacts{
			SubtotalPaise: v.SubtotalPaise, CGSTPaise: v.Tax.CGSTPaise, SGSTPaise: v.Tax.SGSTPaise, IGSTPaise: v.Tax.IGSTPaise,
			RoundOffPaise: v.Tax.RoundOffPaise, GrandTotalPaise: v.GrandTotalPaise,
		},
		UPIID: v.Payment.UPIID, ShowUPIQR: v.Payment.ShowUPIQR,
		Terms: documentsquery.TermsFacts{
			Lines:       nonBlankLines(v.Terms.InvoiceTerms),
			Declaration: v.Terms.Declaration, Jurisdiction: v.Terms.Jurisdiction,
		},
	}
	facts.OutstandingPaise, facts.Cancelled = invoiceStanding(v, owed)
	if !v.DueOn.IsZero() {
		facts.DueOn = &v.DueOn
	}
	for _, t := range v.TaxLines {
		facts.TaxRows = append(facts.TaxRows, documentsquery.TaxRowFacts{
			HSN: t.HSNCode, RateBps: t.GSTRateBps, TaxablePaise: t.TaxableValuePaise,
			CGSTPaise: t.CGSTPaise, SGSTPaise: t.SGSTPaise, IGSTPaise: t.IGSTPaise, TaxPaise: t.TaxAmountPaise,
		})
	}
	if bank := v.Payment.Bank; bank != nil {
		facts.BankLines = nonBlankLines(strings.Join([]string{
			"Account name: " + bank.Name, "Bank: " + strings.TrimSuffix(bank.Bank+", "+bank.Branch, ", "),
			"Account number: " + bank.AccountNumber, "IFSC: " + bank.IFSC,
		}, "\n"))
	}
	return facts, nil
}

// invoiceStanding answers what is still due and whether the invoice is cancelled. The receivable opens a
// moment after the invoice; until then it owes its total.
func invoiceStanding(v *ordersquery.InvoiceView, owed *ordersquery.OrderReceivableView) (int64, bool) {
	due := v.GrandTotalPaise
	if owed != nil {
		due = owed.OutstandingPaise
	}
	return due, slices.ContainsFunc(v.CreditNotes, func(n ordersquery.CreditNoteView) bool {
		return n.Kind == string(invoicenumber.KindCancellationNote)
	})
}

// CreditNote answers one note with the parties and item names of its invoice.
func (b DocumentSales) CreditNote(ctx context.Context, q documentsquery.SalesQuery) (documentsquery.CreditNoteFacts, error) {
	var none documentsquery.CreditNoteFacts
	n, err := b.CreditNotes.Handle(ctx, ordersquery.GetCreditNoteQuery{
		TenantID: q.TenantID, CreditNoteID: creditnote.ID(q.SourceID), Scope: q.Scope,
	})
	if errors.Is(err, ordersquery.ErrCreditNoteNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	// a note on an opening bill has no invoice of ours: it recorded its own parties and line names
	seller, buyer := n.Parties.Seller, n.Parties.Buyer
	var items []ordersquery.LineItemView
	if n.Against.Kind == "invoice" {
		inv, err := b.invoice(ctx, q.TenantID, n.Against.ID, q.Scope)
		if err != nil {
			return none, fmt.Errorf("invoice of the note: %w", err)
		}
		seller, buyer, items = inv.Seller, inv.Buyer, inv.Items
	}
	facts := documentsquery.CreditNoteFacts{
		Title: "Credit note", Number: n.NumberDisplay, Date: printDay(n.IssuedAt), Reason: n.Reason,
		InvoiceNumber: n.Against.Number, InvoiceDate: printDay(n.Against.Date),
		Seller: sellerFacts(seller), Buyer: buyerParty(buyer),
		Totals: documentsquery.TotalsFacts{
			SubtotalPaise: n.TaxableValuePaise, CGSTPaise: n.CGSTPaise, SGSTPaise: n.SGSTPaise, IGSTPaise: n.IGSTPaise,
			RoundOffPaise: n.RoundOffPaise, GrandTotalPaise: n.AmountPaise,
		},
	}
	// a debit note is stored as a negative credit and prints as a positive charge
	sign := int64(1)
	switch string(n.Kind) {
	case string(invoicenumber.KindCancellationNote):
		facts.Title = "Cancellation note"
	case string(invoicenumber.KindDebitNote):
		facts.Title, sign = "Debit note", -1
		t := &facts.Totals
		t.SubtotalPaise, t.CGSTPaise, t.SGSTPaise = -t.SubtotalPaise, -t.CGSTPaise, -t.SGSTPaise
		t.IGSTPaise, t.RoundOffPaise, t.GrandTotalPaise = -t.IGSTPaise, -t.RoundOffPaise, -t.GrandTotalPaise
	}
	for _, l := range n.Lines {
		line := documentsquery.CreditLineFacts{
			No: l.Line + 1, Description: l.Description, HSN: l.HSNCode, GSTRateBps: l.GSTRateBps, TaxablePaise: sign * l.TaxableValuePaise,
			CGSTPaise: sign * l.CGSTPaise, SGSTPaise: sign * l.SGSTPaise, IGSTPaise: sign * l.IGSTPaise,
		}
		if l.Line >= 0 && l.Line < len(items) {
			line.Description = items[l.Line].Description
		}
		facts.Lines = append(facts.Lines, line)
	}
	return facts, nil
}

// Receipt answers one receipt with the invoices its money is set against now.
func (b DocumentSales) Receipt(ctx context.Context, q documentsquery.SalesQuery) (documentsquery.ReceiptFacts, error) {
	var none documentsquery.ReceiptFacts
	v, err := b.Receipts.Handle(ctx, ordersquery.GetReceiptQuery{TenantID: q.TenantID, ReceiptID: receipt.ID(q.SourceID), Scope: q.Scope})
	if errors.Is(err, ordersquery.ErrReceiptNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	facts := documentsquery.ReceiptFacts{
		Number: v.Number, Date: v.ReceivedOn, AmountPaise: v.AmountPaise,
		Method: strings.ReplaceAll(v.Method, "_", " "), Reference: v.Reference, Cancelled: v.CancelledAt != nil,
		Seller: sellerFacts(v.Parties.Seller), Customer: buyerParty(v.Parties.Buyer), OrderNumber: v.OrderNumber,
	}
	// A cancelled receipt holds no money anywhere.
	if facts.Cancelled {
		return facts, nil
	}
	facts.OnAccountPaise = v.OnAccountPaise
	query := ordersquery.ListCreditApplicationsQuery{
		TenantID: q.TenantID, Filter: ordersquery.CreditApplicationFilter{SourceID: q.SourceID},
		PageSize: pagination.MaxPageSize, Scope: q.Scope,
	}
	for {
		page, err := b.Applications.Handle(ctx, query)
		if err != nil {
			return none, fmt.Errorf("applications of the receipt: %w", err)
		}
		for _, a := range page.Items {
			if a.ReversesID == "" && a.ReversedByID == "" {
				facts.Applications = append(facts.Applications, documentsquery.ApplicationFacts{Number: a.TargetNumber, AmountPaise: a.AmountPaise})
			}
		}
		if !page.HasMore {
			return facts, nil
		}
		if query.Cursor, err = pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListOrdersCreditApplications, q.TenantID)); err != nil {
			return none, fmt.Errorf("applications of the receipt: %w", err)
		}
	}
}

// Statement answers one customer's statement of account.
func (b DocumentSales) Statement(ctx context.Context, q documentsquery.SalesQuery, from, to time.Time) (documentsquery.StatementFacts, error) {
	var none documentsquery.StatementFacts
	v, err := b.Statements.Handle(ctx, ordersquery.GetCustomerStatementQuery{
		TenantID: q.TenantID, CustomerLeadID: q.SourceID, Scope: q.Scope, From: from, To: to,
	})
	switch {
	case errors.Is(err, ordersquery.ErrCustomerNotFound):
		return none, documentsquery.ErrFactsNotFound
	case errors.Is(err, ordersquery.ErrStatementFromAfterTo), errors.Is(err, ordersquery.ErrStatementRangeTooLong),
		errors.Is(err, ordersquery.ErrStatementTooLong):
		return none, documentsquery.ErrFactsNotReady
	case err != nil:
		return none, err
	}
	facts := documentsquery.StatementFacts{
		From: v.From, To: v.To, Customer: documentsquery.PartyFacts{Name: v.CustomerName},
		OpeningPaise: v.OpeningBalancePaise, TotalDebitPaise: v.TotalDebitPaise,
		TotalCreditPaise: v.TotalCreditPaise, ClosingPaise: v.ClosingBalancePaise,
	}
	if facts.Customer, err = b.customer(ctx, q.TenantID, q.SourceID, facts.Customer); err != nil {
		return none, fmt.Errorf("customer of the statement: %w", err)
	}
	for _, e := range v.Entries {
		facts.Entries = append(facts.Entries, documentsquery.StatementEntryFacts{
			Date: e.Date, Number: e.Number, Narration: e.Narration, DebitPaise: e.DebitPaise,
			CreditPaise: e.CreditPaise, AppliedPaise: e.AppliedPaise, BalancePaise: e.BalancePaise,
		})
	}
	for _, o := range v.OpenBills {
		facts.OpenBills = append(facts.OpenBills, documentsquery.StatementBillFacts{
			Number: o.Number, Date: o.Date, DueOn: o.DueOn, AmountPaise: o.AmountPaise,
			OutstandingPaise: o.OutstandingPaise, DaysOverdue: o.DaysOverdue,
		})
	}
	return facts, nil
}

// customer answers the lead's current party, or fallback when the lead has none.
func (b DocumentSales) customer(ctx context.Context, tenantID tenancy.ID, leadID string, fallback documentsquery.PartyFacts) (documentsquery.PartyFacts, error) {
	party, err := b.Customers.Handle(ctx, crmquery.LeadPartyQuery{TenantID: tenantID, LeadID: crmlead.ID(leadID)})
	if err != nil || !party.Found {
		return fallback, err
	}
	return buyerParty(invoice.Buyer{
		Name: party.Name, ContactPerson: party.ContactPerson, PhoneE164: party.PhoneE164, Email: party.Email,
		AddressLine1: party.AddressLine1, AddressLine2: party.AddressLine2, City: party.City, District: party.District,
		Pincode: party.Pincode, StateCode: party.StateCode, GSTIN: party.GSTIN, PAN: party.PAN,
		DrugLicenceNumbers: party.DrugLicenceNumbers,
	}), nil
}

// PackingSlip answers one consignment note with what the invoice of its order ships.
func (b DocumentSales) PackingSlip(ctx context.Context, q documentsquery.SalesQuery) (documentsquery.PackingSlipFacts, error) {
	var none documentsquery.PackingSlipFacts
	note, err := b.Notes.Handle(ctx, dispatchquery.GetConsignmentNoteQuery{
		TenantID: q.TenantID, ConsignmentNoteID: consignmentnote.ID(q.SourceID),
	})
	if errors.Is(err, dispatchquery.ErrConsignmentNoteNotFound) {
		return none, documentsquery.ErrFactsNotFound
	}
	if err != nil {
		return none, err
	}
	// The note's read is not lead-scoped: the order's is, and it answers first.
	inv, err := b.ByOrder.Handle(ctx, ordersquery.GetInvoiceByOrderQuery{
		TenantID: q.TenantID, OrderID: order.ID(note.OrderID), Scope: q.Scope,
	})
	switch {
	case errors.Is(err, ordersquery.ErrOrderNotFound):
		return none, documentsquery.ErrFactsNotFound
	case errors.Is(err, ordersquery.ErrInvoiceNotFound):
		return none, documentsquery.ErrFactsNotReady
	case err != nil:
		return none, err
	case note.WithdrawnAt != nil:
		return none, documentsquery.ErrFactsNotReady
	}
	lines, err := invoiceLines(inv)
	if err != nil {
		return none, err
	}
	facts := documentsquery.PackingSlipFacts{
		OrderNumber: note.OrderNumberDisplay, InvoiceNumber: inv.NumberDisplay,
		Seller: sellerFacts(inv.Seller), Buyer: buyerParty(inv.Buyer),
		Lines: lines, Boxes: int32(note.BoxCount), WeightGrams: int64(note.WeightGrams),
		Carrier: note.CarrierName, Docket: note.DocketNumber, Date: printDay(note.PackedAt),
	}
	if note.DispatchedAt != nil {
		day := printDay(*note.DispatchedAt)
		facts.DispatchedOn = &day
	}
	return facts, nil
}

func (b DocumentSales) invoice(ctx context.Context, tenantID tenancy.ID, id string, scope leadscope.Scope) (*ordersquery.InvoiceView, error) {
	v, err := b.Invoices.Handle(ctx, ordersquery.GetInvoiceQuery{TenantID: tenantID, InvoiceID: invoice.ID(id), Scope: scope})
	if errors.Is(err, ordersquery.ErrInvoiceNotFound) {
		return nil, documentsquery.ErrFactsNotFound
	}
	return v, err
}

// printDay is the business day a document carries for an instant.
func printDay(t time.Time) time.Time {
	return expiry.BusinessDay(t, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
}

func nonBlankLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func buyerParty(b invoice.Buyer) documentsquery.PartyFacts {
	stateName := ""
	if state, err := gststate.ByCode(b.StateCode); err == nil {
		stateName = state.Name
	}
	return documentsquery.PartyFacts{
		Name: b.Name, ContactPerson: b.ContactPerson,
		AddressLines: nonBlankLines(strings.Join([]string{
			b.AddressLine1, b.AddressLine2, strings.TrimSpace(strings.Join(nonBlankLines(b.City+"\n"+b.District), ", ") + " " + b.Pincode),
		}, "\n")),
		StateCode: b.StateCode, StateName: stateName, GSTIN: b.GSTIN, PAN: b.PAN,
		DrugLicences: b.DrugLicenceNumbers, Phone: b.PhoneE164, Email: b.Email,
	}
}

func sellerFacts(s invoice.Seller) documentsquery.SellerFacts {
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

// invoiceLines prices each line's tax by head with the calculator the invoice was issued with.
func invoiceLines(v *ordersquery.InvoiceView) ([]documentsquery.LineFacts, error) {
	units := map[string]string{}
	for _, t := range v.TaxLines {
		units[t.HSNCode] = t.UQC
	}
	intrastate := v.Tax.CompanyState == v.Tax.PlaceOfSupply
	lines := make([]documentsquery.LineFacts, 0, len(v.Items))
	for i, it := range v.Items {
		taxable := it.UnitSalePaise * int64(it.Quantity)
		cgst, sgst, igst, err := gsttax.Sales{}.LineTax(intrastate, taxable, int(it.GstRateBps))
		if err != nil {
			return nil, fmt.Errorf("tax of line %d: %w", i+1, err)
		}
		line := documentsquery.LineFacts{
			No: i + 1, Description: it.Description, HSN: it.HSN, Unit: units[it.HSN], Quantity: int64(it.Quantity),
			UnitMRPPaise: it.UnitMrpPaise, RatePaise: it.ListRatePaise, DiscountBps: it.DiscountBps,
			GSTRateBps: it.GstRateBps, TaxablePaise: taxable, CGSTPaise: cgst, SGSTPaise: sgst, IGSTPaise: igst,
			AmountPaise: taxable + cgst + sgst + igst,
		}
		line.FreeQuantity = int64(it.FreeQuantity)
		if it.SchemeValuation == commercepolicy.SchemeDiscountEquivalent && it.FreeQuantity > 0 {
			// shown as billed plus free at the line's rate, with the free value taken off again
			line.Quantity += line.FreeQuantity
			line.SchemeDiscountPaise = line.FreeQuantity * it.UnitSalePaise
		}
		for _, batch := range it.Batches {
			line.Batches = append(line.Batches, documentsquery.BatchFacts{
				Number: batch.BatchNumber, Manufacturer: batch.ManufacturerName, ExpiryMonth: batch.ExpiryMonth, ManufacturedOn: batch.ManufacturedOn,
				MRPPaise: batch.MRPPaise, Quantity: int64(batch.Quantity),
			})
		}
		lines = append(lines, line)
	}
	return lines, nil
}
