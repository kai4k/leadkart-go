package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"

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

// contentVersion changes exactly when what is printed of a record changes: the records it is used
// for carry no version of their own.
func contentVersion(printed any) (int64, error) {
	body, err := json.Marshal(printed)
	if err != nil {
		return 0, fmt.Errorf("version: %w", err)
	}
	return int64(crc32.ChecksumIEEE(body) >> 1), nil
}

func buyerParties(buyer printdoc.Party) (billTo, shipTo printdoc.Party) {
	billTo, shipTo = buyer, buyer
	billTo.Title, shipTo.Title = "Bill to", "Ship to"
	return billTo, shipTo
}

// InvoiceData is what the tax invoice template reads.
type InvoiceData struct {
	printdoc.Sheet

	BillTo        printdoc.Party
	ShipTo        printdoc.Party
	DueOn         string
	TermsDays     int
	PlaceOfSupply string
	PlaceName     string
	Lines         []printdoc.Line
	TaxRows       []printdoc.TaxRow
	Totals        printdoc.Totals
	Terms         printdoc.Terms
}

// Invoice loads tax invoices from their issue snapshot.
type Invoice struct {
	Sales       SalesReader
	Letterheads Letterheads
	QR          UPIQR
}

// Load reads one invoice.
func (s Invoice) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	f, err := loadScoped(ctx, q, s.Sales.Invoice)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, f.Seller)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	payment := &printdoc.Payment{BankLines: f.BankLines, UPIID: f.UPIID}
	if f.ShowUPIQR && f.UPIID != "" {
		if payment.UPIQR, err = s.QR(f.UPIID, f.Seller.Company.LegalName, f.Totals.GrandTotalPaise, f.Number); err != nil {
			return nil, fmt.Errorf("upi qr: %w", err)
		}
	}
	meta := printdoc.Meta{
		Kind: kind.Invoice, Title: "Tax invoice", Number: f.Number, Date: f.Date.Format(dateLayout), SourceVersion: 1,
		CopyLabels: []string{"Original for recipient", "Duplicate for transporter", "Triplicate for supplier"},
	}
	data := &InvoiceData{
		Sheet: printdoc.Sheet{Meta: meta, Letterhead: head, Payment: payment},
		DueOn: dateText(f.DueOn), TermsDays: f.TermsDays,
		PlaceOfSupply: f.PlaceOfSupply, PlaceName: stateName(f.PlaceOfSupply),
		Lines: linesOf(f.Lines), Totals: printdoc.Totals(f.Totals), Terms: printdoc.Terms(f.Terms),
	}
	for _, r := range f.TaxRows {
		data.TaxRows = append(data.TaxRows, printdoc.TaxRow(r))
	}
	data.BillTo, data.ShipTo = buyerParties(printdoc.Party(f.Buyer))
	return document{meta: meta, data: data}, nil
}

// CreditNoteData is what the credit note template reads.
type CreditNoteData struct {
	printdoc.Sheet

	BillTo        printdoc.Party
	InvoiceNumber string
	InvoiceDate   string
	Reason        string
	Lines         []query.CreditLineFacts
	Totals        printdoc.Totals
}

// CreditNote loads credit and cancellation notes.
type CreditNote struct {
	Sales       SalesReader
	Letterheads Letterheads
}

// Load reads one note.
func (s CreditNote) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	f, err := loadScoped(ctx, q, s.Sales.CreditNote)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Snapshot(ctx, q.TenantID, f.Seller)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	meta := printdoc.Meta{
		Kind: kind.CreditNote, Title: f.Title, Number: f.Number, Date: f.Date.Format(dateLayout), SourceVersion: 1,
		CopyLabels: []string{"Original for recipient", "Duplicate for supplier"},
	}
	data := &CreditNoteData{
		Sheet: printdoc.Sheet{Meta: meta, Letterhead: head}, InvoiceNumber: f.InvoiceNumber,
		InvoiceDate: f.InvoiceDate.Format(dateLayout), Reason: f.Reason, Lines: f.Lines, Totals: printdoc.Totals(f.Totals),
	}
	data.BillTo, _ = buyerParties(printdoc.Party(f.Buyer))
	return document{meta: meta, data: data}, nil
}

// ReceiptData is what the receipt template reads.
type ReceiptData struct {
	printdoc.Sheet

	Customer       printdoc.Party
	Cancelled      bool
	AmountPaise    int64
	Method         string
	Reference      string
	Applications   []query.ApplicationFacts
	OnAccountPaise int64
	OrderNumber    string
}

// Receipt loads receipts of money.
type Receipt struct {
	Sales       SalesReader
	Letterheads Letterheads
}

// Load reads one receipt; a cancelled one still prints, marked so.
func (s Receipt) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	f, err := loadScoped(ctx, q, s.Sales.Receipt)
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, f.Date)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	version, err := contentVersion([]any{
		f.Number, f.Date, f.AmountPaise, f.Method, f.Reference, f.Cancelled, f.Applications, f.OnAccountPaise, f.OrderNumber,
	})
	if err != nil {
		return nil, err
	}
	meta := printdoc.Meta{Kind: kind.Receipt, Title: "Receipt", Number: f.Number, Date: f.Date.Format(dateLayout), SourceVersion: version}
	customer := printdoc.Party(f.Customer)
	customer.Title = "Received from"
	return document{meta: meta, data: &ReceiptData{
		Sheet: printdoc.Sheet{Meta: meta, Letterhead: head}, Customer: customer, Cancelled: f.Cancelled,
		AmountPaise: f.AmountPaise, Method: f.Method, Reference: f.Reference,
		Applications: f.Applications, OnAccountPaise: f.OnAccountPaise, OrderNumber: f.OrderNumber,
	}}, nil
}

// PackingSlipData is what the packing slip template reads.
type PackingSlipData struct {
	printdoc.Sheet

	ShipTo        printdoc.Party
	OrderNumber   string
	InvoiceNumber string
	Lines         []printdoc.Line
	Boxes         int32
	WeightGrams   int64
	Carrier       string
	Docket        string
	DispatchedOn  string
}

// PackingSlip loads the packing slips of consignment notes.
type PackingSlip struct {
	Sales       SalesReader
	Letterheads Letterheads
}

// Load reads one note's slip.
func (s PackingSlip) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	f, err := loadScoped(ctx, q, s.Sales.PackingSlip)
	if err != nil {
		return nil, err
	}
	day := f.Date
	if f.DispatchedOn != nil {
		day = *f.DispatchedOn
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, day)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	version, err := contentVersion([]any{
		f.InvoiceNumber, f.Lines, f.Boxes, f.WeightGrams, f.Carrier, f.Docket, f.DispatchedOn,
	})
	if err != nil {
		return nil, err
	}
	meta := printdoc.Meta{
		Kind: kind.PackingSlip, Title: "Packing slip", Number: f.OrderNumber, Date: day.Format(dateLayout),
		SourceVersion: version, CopyLabels: []string{"Original", "Duplicate"},
	}
	data := &PackingSlipData{
		Sheet: printdoc.Sheet{Meta: meta, Letterhead: head}, OrderNumber: f.OrderNumber, InvoiceNumber: f.InvoiceNumber,
		Lines: linesOf(f.Lines), Boxes: f.Boxes, WeightGrams: f.WeightGrams, Carrier: f.Carrier, Docket: f.Docket,
		DispatchedOn: dateText(f.DispatchedOn),
	}
	_, data.ShipTo = buyerParties(printdoc.Party(f.Buyer))
	return document{meta: meta, data: data}, nil
}
