package sources

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// SalesReader reads the sales records as far as the query's lead scope reaches
// ([query.ErrFactsNotFound]; a packing slip of an order with no invoice is [printdoc.ErrSourceNotReady]).
type SalesReader interface {
	Invoice(ctx context.Context, q query.SalesQuery) (query.InvoiceFacts, error)
	CreditNote(ctx context.Context, q query.SalesQuery) (query.CreditNoteFacts, error)
	Receipt(ctx context.Context, q query.SalesQuery) (query.ReceiptFacts, error)
	PackingSlip(ctx context.Context, q query.SalesQuery) (query.PackingSlipFacts, error)
}

// UPIQR draws the pay link of an amount as a PNG.
type UPIQR func(upiID, payee string, paise int64, note string) ([]byte, error)

func loadScoped[T any](ctx context.Context, q printdoc.LoadQuery, read func(context.Context, query.SalesQuery) (T, error)) (T, error) {
	facts, err := read(ctx, query.SalesQuery{TenantID: q.TenantID, SourceID: q.SourceID, Scope: q.Scope})
	switch {
	case errors.Is(err, query.ErrFactsNotFound):
		return facts, printdoc.ErrSourceNotFound
	case errors.Is(err, query.ErrFactsNotReady):
		return facts, printdoc.ErrSourceNotReady
	case err != nil:
		return facts, fmt.Errorf("read source: %w", err)
	}
	return facts, nil
}

func linesOf(facts []query.LineFacts) []printdoc.Line {
	lines := make([]printdoc.Line, len(facts))
	for i, f := range facts {
		var batches []printdoc.Batch
		for _, b := range f.Batches {
			batches = append(batches, printdoc.Batch(b))
		}
		lines[i] = printdoc.Line{
			No: f.No, Description: f.Description, HSN: f.HSN, Unit: f.Unit, Batches: batches, Quantity: f.Quantity,
			UnitMRPPaise: f.UnitMRPPaise, RatePaise: f.RatePaise, DiscountBps: f.DiscountBps, GSTRateBps: f.GSTRateBps,
			TaxablePaise: f.TaxablePaise, CGSTPaise: f.CGSTPaise, SGSTPaise: f.SGSTPaise, IGSTPaise: f.IGSTPaise,
			AmountPaise:  f.AmountPaise,
			FreeQuantity: f.FreeQuantity, SchemeDiscountPaise: f.SchemeDiscountPaise,
		}
	}
	return lines
}

func buyerParties(buyer printdoc.Party) (billTo, shipTo printdoc.Party) {
	billTo, shipTo = buyer, buyer
	billTo.Title, shipTo.Title = "Bill to", "Ship to"
	return billTo, shipTo
}

// InvoiceData is what the tax invoice page shows.
type InvoiceData struct {
	printdoc.Sheet

	BillTo        printdoc.Party    `json:"bill_to"`
	ShipTo        printdoc.Party    `json:"ship_to"`
	DueOn         string            `json:"due_on"`
	TermsDays     int               `json:"terms_days"`
	PlaceOfSupply string            `json:"place_of_supply"`
	PlaceName     string            `json:"place_name"`
	Lines         []printdoc.Line   `json:"lines,omitzero"`
	TaxRows       []printdoc.TaxRow `json:"tax_rows,omitzero"`
	Totals        printdoc.Totals   `json:"totals"`
	Terms         printdoc.Terms    `json:"terms"`
}

// Invoice loads tax invoices from their issue snapshot.
type Invoice struct {
	Sales       SalesReader
	Letterheads Letterheads
	QR          UPIQR
}

// Load reads one invoice.
func (s Invoice) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	f, err := loadScoped(ctx, q, s.Sales.Invoice)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, f.Seller)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	payment := &printdoc.Payment{BankLines: f.BankLines, UPIID: f.UPIID}
	// The code asks for what is still due, and for nothing once nothing is.
	if f.ShowUPIQR && f.UPIID != "" && f.OutstandingPaise > 0 && !f.Cancelled {
		if payment.UPIQR, err = s.QR(f.UPIID, f.Seller.Company.LegalName, f.OutstandingPaise, f.Number); err != nil {
			return nil, fmt.Errorf("upi qr: %w", err)
		}
	}
	meta := printdoc.Meta{
		Kind: kind.Invoice, Title: "Tax invoice", Number: f.Number, Date: f.Date.Format(dateLayout),
		CopyLabels: []string{"Original for recipient", "Duplicate for transporter", "Triplicate for supplier"},
	}
	words, err := amountwords.Rupees(f.Totals.GrandTotalPaise)
	if err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	data := &InvoiceData{
		Sheet: printdoc.Sheet{
			Meta: meta, Letterhead: head, Payment: payment, Cancelled: f.Cancelled,
			AmountInWords: words,
		},
		DueOn: dateText(f.DueOn), TermsDays: f.TermsDays,
		PlaceOfSupply: f.PlaceOfSupply, PlaceName: stateName(f.PlaceOfSupply),
		Lines: linesOf(f.Lines), Totals: printdoc.Totals(f.Totals), Terms: printdoc.Terms(f.Terms),
	}
	for _, r := range f.TaxRows {
		data.TaxRows = append(data.TaxRows, printdoc.TaxRow(r))
	}
	data.BillTo, data.ShipTo = buyerParties(printdoc.Party(f.Buyer))
	return data, nil
}

// CreditNoteData is what the credit note page shows.
type CreditNoteData struct {
	printdoc.Sheet

	BillTo        printdoc.Party          `json:"bill_to"`
	InvoiceNumber string                  `json:"invoice_number"`
	InvoiceDate   string                  `json:"invoice_date"`
	Reason        string                  `json:"reason"`
	Lines         []query.CreditLineFacts `json:"lines,omitzero"`
	Totals        printdoc.Totals         `json:"totals"`
}

// CreditNote loads credit and cancellation notes.
type CreditNote struct {
	Sales       SalesReader
	Letterheads Letterheads
}

// Load reads one note.
func (s CreditNote) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	f, err := loadScoped(ctx, q, s.Sales.CreditNote)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, f.Seller)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	meta := printdoc.Meta{
		Kind: kind.CreditNote, Title: f.Title, Number: f.Number, Date: f.Date.Format(dateLayout),
		CopyLabels: []string{"Original for recipient", "Duplicate for supplier"},
	}
	words, err := amountwords.Rupees(f.Totals.GrandTotalPaise)
	if err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	data := &CreditNoteData{
		Sheet:         printdoc.Sheet{Meta: meta, Letterhead: head, AmountInWords: words},
		InvoiceNumber: f.InvoiceNumber,
		InvoiceDate:   f.InvoiceDate.Format(dateLayout), Reason: f.Reason, Lines: f.Lines, Totals: printdoc.Totals(f.Totals),
	}
	data.BillTo, _ = buyerParties(printdoc.Party(f.Buyer))
	return data, nil
}

// ReceiptData is what the receipt page shows.
type ReceiptData struct {
	printdoc.Sheet

	Customer       printdoc.Party           `json:"customer"`
	AmountPaise    int64                    `json:"amount_paise"`
	Method         string                   `json:"method"`
	Reference      string                   `json:"reference"`
	Applications   []query.ApplicationFacts `json:"applications,omitzero"`
	OnAccountPaise int64                    `json:"on_account_paise"`
	OrderNumber    string                   `json:"order_number"`
}

// Receipt loads receipts of money.
type Receipt struct {
	Sales       SalesReader
	Letterheads Letterheads
}

// Load reads one receipt; a cancelled one still prints, marked so.
func (s Receipt) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	f, err := loadScoped(ctx, q, s.Sales.Receipt)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, f.Seller)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	meta := printdoc.Meta{Kind: kind.Receipt, Title: "Receipt", Number: f.Number, Date: f.Date.Format(dateLayout)}
	customer := printdoc.Party(f.Customer)
	customer.Title = "Received from"
	words, err := amountwords.Rupees(f.AmountPaise)
	if err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	return &ReceiptData{
		Sheet: printdoc.Sheet{
			Meta: meta, Letterhead: head, Cancelled: f.Cancelled, AmountInWords: words,
		},
		Customer:    customer,
		AmountPaise: f.AmountPaise, Method: f.Method, Reference: f.Reference,
		Applications: f.Applications, OnAccountPaise: f.OnAccountPaise, OrderNumber: f.OrderNumber,
	}, nil
}

// SlipBatch and SlipLine are what is in a box: no price, rate or tax (a slip's link can reach a carrier).
type SlipBatch struct {
	Number      string `json:"number"`
	ExpiryMonth string `json:"expiry_month"`
	Quantity    int64  `json:"quantity"`
}

// SlipLine is one item row of a packing slip.
type SlipLine struct {
	No           int         `json:"no"`
	Description  string      `json:"description"`
	Unit         string      `json:"unit"`
	Batches      []SlipBatch `json:"batches,omitzero"`
	Quantity     int64       `json:"quantity"`
	FreeQuantity int64       `json:"free_quantity,omitzero"`
}

func slipLinesOf(facts []query.LineFacts) []SlipLine {
	lines := make([]SlipLine, len(facts))
	for i, f := range facts {
		lines[i] = SlipLine{No: f.No, Description: f.Description, Unit: f.Unit, Quantity: f.Quantity, FreeQuantity: f.FreeQuantity}
		for _, b := range f.Batches {
			lines[i].Batches = append(lines[i].Batches, SlipBatch{Number: b.Number, ExpiryMonth: b.ExpiryMonth, Quantity: b.Quantity})
		}
	}
	return lines
}

// PackingSlipData is what the packing slip page shows.
type PackingSlipData struct {
	printdoc.Sheet

	ShipTo        printdoc.Party `json:"ship_to"`
	OrderNumber   string         `json:"order_number"`
	InvoiceNumber string         `json:"invoice_number"`
	Lines         []SlipLine     `json:"lines,omitzero"`
	Boxes         int32          `json:"boxes"`
	WeightGrams   int64          `json:"weight_grams"`
	Carrier       string         `json:"carrier"`
	Docket        string         `json:"docket"`
	DispatchedOn  string         `json:"dispatched_on"`
}

// PackingSlip loads the packing slips of consignment notes.
type PackingSlip struct {
	Sales       SalesReader
	Letterheads Letterheads
}

// Load reads one note's slip.
func (s PackingSlip) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	f, err := loadScoped(ctx, q, s.Sales.PackingSlip)
	if err != nil {
		return nil, err
	}
	day := f.Date
	if f.DispatchedOn != nil {
		day = *f.DispatchedOn
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, f.Seller)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	meta := printdoc.Meta{
		Kind: kind.PackingSlip, Title: "Packing slip", Number: f.OrderNumber, Date: day.Format(dateLayout),
		CopyLabels: []string{"Original", "Duplicate"},
	}
	data := &PackingSlipData{
		Sheet: printdoc.Sheet{Meta: meta, Letterhead: head}, OrderNumber: f.OrderNumber, InvoiceNumber: f.InvoiceNumber,
		Lines: slipLinesOf(f.Lines), Boxes: f.Boxes, WeightGrams: f.WeightGrams, Carrier: f.Carrier, Docket: f.Docket,
		DispatchedOn: dateText(f.DispatchedOn),
	}
	_, data.ShipTo = buyerParties(printdoc.Party(f.Buyer))
	return data, nil
}
