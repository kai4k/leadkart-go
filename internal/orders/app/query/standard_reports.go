package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// StandardReportQuery asks for one of the sales or money reports, cut to the caller's lead scope.
// SellerID only applies to the sales reports.
type StandardReportQuery struct {
	TenantID             tenancy.ID
	Period               ReportPeriod
	Scope                leadscope.Scope
	CustomerID, SellerID string // "" = any
}

// StandardReportFilter is what each report statement binds. From and To are business days, inclusive.
type StandardReportFilter struct {
	Start, End, From, To time.Time
	RestrictLeads        bool
	LeadIDs              []string
	CustomerID, SellerID string
	Limit                int
}

// ReportSaleDoc is one invoice, or one credit or cancellation note with its invoice's lines.
type ReportSaleDoc struct {
	Kind                                  string
	ID, OrderID, Number                   string
	IssuedAt                              time.Time
	Cancelled                             bool // an invoice a cancellation note reverses
	CustomerLeadID, CustomerName          string
	BuyerAddress, District, DrugLicences  string
	PlaceOfSupply, CompanyState, SellerID string
	Items                                 []quotation.LineItem
	Credits                               []creditnote.Line // notes only
}

// SaleRow is one line of a document, or one batch of a line.
type SaleRow struct {
	Doc                                *ReportSaleDoc
	Day                                time.Time
	SellerName                         string
	ProductID, SKU, Product, HSN       string
	SchemeID, SchemeName               string
	Quantity, FreeQuantity, Returned   int64
	TaxablePaise, CGSTPaise, SGSTPaise int64
	IGSTPaise                          int64
	BatchID, BatchNumber, Expiry       string
	Manufacturer, DrugSchedule         string
}

// CollectionRow is one receipt. Applied is what went to bills.
type CollectionRow struct {
	ID, Number, CustomerLeadID, CustomerName, Method, OrderID string
	Day                                                       time.Time
	AmountPaise, AppliedPaise, OnAccountPaise, RefundedPaise  int64
	RecordedByID, RecordedByName                              string
}

// ApprovalReportRow is one discount or write-off request. Requested is bps for a discount, paise for a write-off.
type ApprovalReportRow struct {
	ID, Kind, CustomerLeadID, CustomerName, OrderID, Document  string
	Day                                                        time.Time
	Requested, WrittenOffPaise                                 int64
	RequestedByID, RequestedByName, DecidedByID, DecidedByName string
	State                                                      string
}

// ChequeBounceRow is one return of a cheque.
type ChequeBounceRow struct {
	ID, CustomerLeadID, CustomerName, ChequeNumber, Bank, Reason string
	AmountPaise                                                  int64
	Presentation                                                 int
	MemoOn, NoticeDueBy, NoticeSentOn, SettledOn, ComplaintOn    time.Time
	Section138                                                   bool
}

// ProductFact is what the inventory knows about a product.
type ProductFact struct{ DrugSchedule string }

// ProductFactsReader asks the inventory about products; an unknown id is absent from the answer.
type ProductFactsReader interface {
	ProductFacts(ctx context.Context, tid tenancy.ID, productIDs []string) (map[string]ProductFact, error)
}

// StandardReportReader reads the report sources, oldest first.
type StandardReportReader interface {
	ReportInvoices(ctx context.Context, tid tenancy.ID, f StandardReportFilter) ([]ReportSaleDoc, error)
	ReportNotes(ctx context.Context, tid tenancy.ID, f StandardReportFilter) ([]ReportSaleDoc, error)
	SchemeNames(ctx context.Context, tid tenancy.ID, ids []string) (map[string]string, error)
	Collections(ctx context.Context, tid tenancy.ID, f StandardReportFilter) ([]CollectionRow, error)
	Approvals(ctx context.Context, tid tenancy.ID, f StandardReportFilter, offsetMinutes int) ([]ApprovalReportRow, error)
	ChequeBounces(ctx context.Context, tid tenancy.ID, f StandardReportFilter) ([]ChequeBounceRow, error)
}

// StandardReports serves the sales and money reports. Each method reads at most limit rows.
type StandardReports struct {
	reader    StandardReportReader
	leads     LeadSource
	names     MemberNameReader
	customers customerNames
	products  ProductFactsReader
}

// NewStandardReports wires the handler.
func NewStandardReports(reader StandardReportReader, leads LeadSource, names MemberNameReader, dir LeadDirectory, products ProductFactsReader) StandardReports {
	if reader == nil || leads == nil || names == nil || dir == nil || products == nil {
		panic("query: NewStandardReports dependencies required")
	}
	return StandardReports{reader: reader, leads: leads, names: names, customers: customerNames{dir: dir}, products: products}
}

// filter applies the scope; empty says the scope sees nothing.
func (h StandardReports) filter(ctx context.Context, q StandardReportQuery, limit int) (StandardReportFilter, bool, error) {
	if members, restricted := q.Scope.LeadFilter(); restricted && q.SellerID != "" && !slices.Contains(members, q.SellerID) {
		return StandardReportFilter{}, false, ErrSellerOutOfReach
	}
	ids, restricted, err := leadIDsInScope(ctx, q.Scope, h.leads, q.TenantID)
	if err != nil {
		return StandardReportFilter{}, false, fmt.Errorf("standard report: scope: %w", err)
	}
	return StandardReportFilter{
		Start: q.Period.Start, End: q.Period.End, From: q.Period.Period.From, To: q.Period.Period.To,
		RestrictLeads: restricted, LeadIDs: ids, CustomerID: q.CustomerID, SellerID: q.SellerID, Limit: limit,
	}, restricted && len(ids) == 0, nil
}

// ErrReportTooLarge is a period with more sales documents than a report reads.
var ErrReportTooLarge = errors.New("orders: too many documents for one report")

// SaleLines is every invoice line, then every credit line as a negative, oldest first, so the money of
// the rows adds up to the sales register before round-off.
func (h StandardReports) SaleLines(ctx context.Context, q StandardReportQuery, limit int) ([]SaleRow, error) {
	docs, err := h.saleDocs(ctx, q, limit, true)
	if err != nil {
		return nil, err
	}
	var rows []SaleRow
	for _, d := range docs {
		lines, err := saleLines(d, q.Period.OffsetMinutes)
		if err != nil {
			return nil, fmt.Errorf("standard report: %s: %w", d.Number, err)
		}
		rows = append(rows, lines...)
		if len(rows) >= limit {
			rows = rows[:limit]
			break
		}
	}
	return rows, h.completeSales(ctx, q.TenantID, rows)
}

func saleLines(d *ReportSaleDoc, offset int) ([]SaleRow, error) {
	day := expiry.BusinessDay(d.IssuedAt, offset)
	row := func(it quotation.LineItem) SaleRow {
		return SaleRow{Doc: d, Day: day, ProductID: it.ProductID, SKU: it.SKU, Product: it.Description, HSN: it.HSN, SchemeID: it.SchemeID}
	}
	if d.Kind == string(invoicenumber.KindInvoice) {
		out := make([]SaleRow, len(d.Items))
		basis := quotation.TaxBasis{CompanyState: d.CompanyState, PlaceOfSupply: d.PlaceOfSupply}
		for i, it := range d.Items {
			taxable, tax, err := quotation.LineTax(it, basis, gsttax.Sales{})
			if err != nil {
				return nil, err
			}
			r := row(it)
			r.Quantity, r.FreeQuantity = int64(it.Quantity), int64(it.FreeQuantity)
			r.TaxablePaise, r.CGSTPaise, r.SGSTPaise, r.IGSTPaise = taxable, tax.CGST, tax.SGST, tax.IGST
			out[i] = r
		}
		return out, nil
	}
	out := make([]SaleRow, len(d.Credits))
	for i, c := range d.Credits {
		var it quotation.LineItem
		if c.Line >= 0 && c.Line < len(d.Items) {
			it = d.Items[c.Line]
		}
		r := row(it)
		r.ProductID, r.HSN = c.ProductID, c.HSN
		if c.Description != "" {
			r.Product = c.Description
		}
		for _, ret := range c.Returns {
			r.Returned += ret.Qty
		}
		r.TaxablePaise, r.CGSTPaise, r.SGSTPaise, r.IGSTPaise = -c.TaxablePaise, -c.Tax.CGST, -c.Tax.SGST, -c.Tax.IGST
		out[i] = r
	}
	return out, nil
}

// SaleBatches is every batch shipped on the period's invoices that stand, and every batch returned on
// the period's notes. It carries no money: a line's value is not split across batches.
func (h StandardReports) SaleBatches(ctx context.Context, q StandardReportQuery, limit int) ([]SaleRow, error) {
	docs, err := h.saleDocs(ctx, q, limit, true)
	if err != nil {
		return nil, err
	}
	// rows are filtered from the documents, so a cut read cannot be told from the rows
	if len(docs) >= limit {
		return nil, ErrReportTooLarge
	}
	rows := batchRows(docs, q.Period.OffsetMinutes)
	rows = rows[:min(len(rows), limit)]
	return rows, h.completeSales(ctx, q.TenantID, rows)
}

// ScheduledDrugSales is the Rule 65 register: the batches supplied of products that carry a drug schedule.
func (h StandardReports) ScheduledDrugSales(ctx context.Context, q StandardReportQuery, limit int) ([]SaleRow, error) {
	// shortcut: every invoice of the period is read before the schedule is known, filter in SQL once invoice lines carry it
	docs, err := h.saleDocs(ctx, q, limit, false)
	if err != nil {
		return nil, err
	}
	// rows are filtered from the documents, so a cut read cannot be told from the rows
	if len(docs) >= limit {
		return nil, ErrReportTooLarge
	}
	rows := batchRows(docs, q.Period.OffsetMinutes)
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ProductID)
	}
	slices.Sort(ids)
	// the schedule is the product's current one; the maker is the one the batch was sold with
	facts, err := h.products.ProductFacts(ctx, q.TenantID, slices.Compact(ids))
	if err != nil {
		return nil, fmt.Errorf("standard report: product facts: %w", err)
	}
	kept := rows[:0]
	for _, r := range rows {
		if f := facts[r.ProductID]; f.DrugSchedule != "" {
			r.DrugSchedule = f.DrugSchedule
			kept = append(kept, r)
		}
	}
	kept = kept[:min(len(kept), limit)]
	return kept, h.completeSales(ctx, q.TenantID, kept)
}

func batchRows(docs []*ReportSaleDoc, offset int) []SaleRow {
	var out []SaleRow
	for _, d := range docs {
		day := expiry.BusinessDay(d.IssuedAt, offset)
		row := func(it quotation.LineItem, b quotation.LineBatch) SaleRow {
			return SaleRow{Doc: d, Day: day, ProductID: it.ProductID, SKU: it.SKU, Product: it.Description, HSN: it.HSN,
				BatchID: b.BatchID, BatchNumber: b.BatchNumber, Expiry: b.ExpiryMonth,
				Manufacturer: b.ManufacturerName}
		}
		if d.Kind == string(invoicenumber.KindInvoice) {
			if d.Cancelled {
				continue
			}
			for _, it := range d.Items {
				for _, b := range it.Batches {
					r := row(it, b)
					r.Quantity = int64(b.Quantity)
					out = append(out, r)
				}
			}
			continue
		}
		for _, c := range d.Credits {
			if c.Line < 0 || c.Line >= len(d.Items) {
				continue
			}
			it := d.Items[c.Line]
			for _, ret := range c.Returns {
				for _, b := range it.Batches {
					if b.BatchID == ret.BatchID {
						r := row(it, b)
						r.Returned = ret.Qty
						out = append(out, r)
					}
				}
			}
		}
	}
	return out
}

// saleDocs reads the invoices and, when wanted, the notes, oldest first. Every document has at least one
// row in the line reports, so limit documents of each source are enough.
func (h StandardReports) saleDocs(ctx context.Context, q StandardReportQuery, limit int, notes bool) ([]*ReportSaleDoc, error) {
	f, empty, err := h.filter(ctx, q, limit)
	if err != nil || empty {
		return nil, err
	}
	docs, err := h.reader.ReportInvoices(ctx, q.TenantID, f)
	if err != nil {
		return nil, fmt.Errorf("standard report: invoices: %w", err)
	}
	if notes {
		n, err := h.reader.ReportNotes(ctx, q.TenantID, f)
		if err != nil {
			return nil, fmt.Errorf("standard report: notes: %w", err)
		}
		docs = append(docs, n...)
	}
	out := make([]*ReportSaleDoc, len(docs))
	for i := range docs {
		out[i] = &docs[i]
	}
	slices.SortStableFunc(out, func(a, b *ReportSaleDoc) int { return a.IssuedAt.Compare(b.IssuedAt) })
	return out, nil
}

func (h StandardReports) completeSales(ctx context.Context, tid tenancy.ID, rows []SaleRow) error {
	sellers, schemes := []string{}, []string{}
	for _, r := range rows {
		sellers = append(sellers, r.Doc.SellerID)
		if r.SchemeID != "" {
			schemes = append(schemes, r.SchemeID)
		}
	}
	names, err := h.memberNames(ctx, tid, sellers)
	if err != nil {
		return err
	}
	slices.Sort(schemes)
	schemeNames, err := h.reader.SchemeNames(ctx, tid, slices.Compact(schemes))
	if err != nil {
		return fmt.Errorf("standard report: schemes: %w", err)
	}
	for i := range rows {
		rows[i].SellerName, rows[i].SchemeName = names[rows[i].Doc.SellerID], schemeNames[rows[i].SchemeID]
	}
	return nil
}

func (h StandardReports) memberNames(ctx context.Context, tid tenancy.ID, ids []string) (map[string]string, error) {
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	slices.Sort(ids)
	if ids = slices.Compact(ids); len(ids) == 0 {
		return map[string]string{}, nil
	}
	names, err := h.names.MemberNames(ctx, tid, ids)
	if err != nil {
		return nil, fmt.Errorf("standard report: member names: %w", err)
	}
	return names, nil
}

// Collections is the money received, one row per receipt.
func (h StandardReports) Collections(ctx context.Context, q StandardReportQuery, limit int) ([]CollectionRow, error) {
	f, empty, err := h.filter(ctx, q, limit)
	if err != nil || empty {
		return nil, err
	}
	rows, err := h.reader.Collections(ctx, q.TenantID, f)
	if err != nil {
		return nil, fmt.Errorf("standard report: collections: %w", err)
	}
	var members []string
	for _, r := range rows {
		members = append(members, r.RecordedByID)
	}
	names, err := h.memberNames(ctx, q.TenantID, members)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].RecordedByName = names[rows[i].RecordedByID]
	}
	return rows, fill(ctx, h.customers, q.TenantID, rows,
		func(v *CollectionRow) string { return v.CustomerLeadID },
		func(v *CollectionRow, c leadcontact.Contact) { v.CustomerName = c.Name })
}

// Approvals is the discount and write-off requests raised in the period.
func (h StandardReports) Approvals(ctx context.Context, q StandardReportQuery, limit int) ([]ApprovalReportRow, error) {
	f, empty, err := h.filter(ctx, q, limit)
	if err != nil || empty {
		return nil, err
	}
	rows, err := h.reader.Approvals(ctx, q.TenantID, f, q.Period.OffsetMinutes)
	if err != nil {
		return nil, fmt.Errorf("standard report: approvals: %w", err)
	}
	var members []string
	for _, r := range rows {
		members = append(members, r.RequestedByID, r.DecidedByID)
	}
	names, err := h.memberNames(ctx, q.TenantID, members)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].RequestedByName, rows[i].DecidedByName = names[rows[i].RequestedByID], names[rows[i].DecidedByID]
	}
	return rows, fill(ctx, h.customers, q.TenantID, rows,
		func(v *ApprovalReportRow) string { return v.CustomerLeadID },
		func(v *ApprovalReportRow, c leadcontact.Contact) { v.CustomerName = c.Name })
}

// ChequeBounces is the returned cheques whose bank memo arrived in the period.
func (h StandardReports) ChequeBounces(ctx context.Context, q StandardReportQuery, limit int) ([]ChequeBounceRow, error) {
	f, empty, err := h.filter(ctx, q, limit)
	if err != nil || empty {
		return nil, err
	}
	rows, err := h.reader.ChequeBounces(ctx, q.TenantID, f)
	if err != nil {
		return nil, fmt.Errorf("standard report: cheque bounces: %w", err)
	}
	for i, r := range rows {
		if r.Section138 {
			rows[i].NoticeDueBy = cheque.NoticeDueBy(r.MemoOn)
		}
	}
	return rows, fill(ctx, h.customers, q.TenantID, rows,
		func(v *ChequeBounceRow) string { return v.CustomerLeadID },
		func(v *ChequeBounceRow, c leadcontact.Contact) { v.CustomerName = c.Name })
}
