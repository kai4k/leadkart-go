package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// StockFilter narrows a stock report; blank fields are no bound.
type StockFilter struct {
	ProductID, ScheduleID, Manufacturer string
	ExpiryFrom, ExpiryTo                *time.Time
}

// StockBatch is one batch with its ledger over a range of instants; the price is what the company paid.
type StockBatch struct {
	ProductID, Product, BatchID, BatchNumber, Manufacturer string
	Expiry                                                 *time.Time
	PurchasePricePaise, MRPPaise                           *int64
	OnHand, Quarantined                                    int64
	// Opening is the sum of the ledger before the range; In, Out and Adjusted the sums within it.
	Opening, In, Out, Adjusted int64
	Moved                      bool
}

// StockLedgerReader reads the batches with their ledger: opening before from, the columns in [from, until).
type StockLedgerReader interface {
	ReadLedger(ctx context.Context, tenantID tenancy.ID, f StockFilter, from, until time.Time) ([]StockBatch, error)
}

// StockReportQuery asks for one of the stock reports.
type StockReportQuery struct {
	TenantID tenancy.ID
	Period   reportperiod.Period
	Filter   StockFilter
	// ByBatch keeps one row a batch; otherwise a row is a product.
	ByBatch bool
	// WithMovement leaves out the batches that held nothing and moved nothing.
	WithMovement bool
	// SeesCost says the asker reads purchase bills; without it no cost is answered.
	SeesCost bool
}

// StockValue is a quantity priced at one price of each of its batches.
type StockValue struct {
	Paise int64
	// priced and missing: whether any stocked batch had a price, and whether any had none.
	priced, missing bool
}

func (v *StockValue) add(quantity int64, price *int64) {
	switch {
	case price != nil:
		v.Paise += quantity * *price
		v.priced = true
	case quantity != 0:
		v.missing = true
	}
}

// Shown says the value is worth answering: something was priced, or nothing needed a price.
func (v StockValue) Shown() bool { return v.priced || !v.missing }

// Known says every stocked batch was priced.
func (v StockValue) Known() bool { return !v.missing }

// StockRow is one row of a stock report.
type StockRow struct {
	ProductID, Product, BatchID, BatchNumber, Manufacturer string
	Expiry                                                 *time.Time
	Opening, In, Out, Adjusted, Closing, Quarantined       int64
	DaysLeft                                               int
	OpeningCost, ClosingCost, MRP                          StockValue
}

func (r *StockRow) add(b StockBatch, closing int64, seesCost bool) {
	r.Opening += b.Opening
	r.In += b.In
	r.Out += b.Out
	r.Adjusted += b.Adjusted
	r.Closing += closing
	r.Quarantined += b.Quarantined
	cost := b.PurchasePricePaise
	if !seesCost {
		cost = nil
		r.OpeningCost.missing, r.ClosingCost.missing = true, true
	}
	r.OpeningCost.add(b.Opening, cost)
	r.ClosingCost.add(closing, cost)
	r.MRP.add(closing, b.MRPPaise)
}

func batchRow(b StockBatch) StockRow {
	return StockRow{ProductID: b.ProductID, Product: b.Product, BatchID: b.BatchID, BatchNumber: b.BatchNumber, Manufacturer: b.Manufacturer, Expiry: b.Expiry}
}

// StockReports answers the stock summary, the stock on a day and the stock near its expiry.
type StockReports struct {
	ledger StockLedgerReader
	policy PolicyReader
	now    func() time.Time
}

// NewStockReports wires the reports.
func NewStockReports(ledger StockLedgerReader, policy PolicyReader, now func() time.Time) StockReports {
	requireWindow("NewStockReports", policy, now)
	if ledger == nil {
		panic("query: NewStockReports ledger required")
	}
	return StockReports{ledger: ledger, policy: policy, now: now}
}

// Summary is opening, in, out, adjusted and closing over the period, per product or per batch; at most limit rows.
func (h StockReports) Summary(ctx context.Context, q StockReportQuery, limit int) ([]StockRow, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return nil, fmt.Errorf("stock summary: %w", err)
	}
	from, until := q.Period.Instants(w.OffsetMinutes)
	batches, err := h.ledger.ReadLedger(ctx, q.TenantID, q.Filter, from, until)
	if err != nil {
		return nil, fmt.Errorf("stock summary: %w", err)
	}
	var out []StockRow
	at := map[string]int{}
	for _, b := range batches {
		if q.WithMovement && !b.Moved && b.Opening == 0 {
			continue
		}
		key, row := b.ProductID, StockRow{ProductID: b.ProductID, Product: b.Product}
		if q.ByBatch {
			key, row = b.BatchID, batchRow(b)
		}
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, row)
		}
		out[i].add(b, b.Opening+b.In-b.Out+b.Adjusted, q.SeesCost)
	}
	return out[:min(len(out), limit)], nil
}

// AsOf is the stock of each batch at the end of the period's last day; at most limit rows.
func (h StockReports) AsOf(ctx context.Context, q StockReportQuery, limit int) ([]StockRow, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return nil, fmt.Errorf("stock as of: %w", err)
	}
	_, end := q.Period.Instants(w.OffsetMinutes)
	batches, err := h.ledger.ReadLedger(ctx, q.TenantID, q.Filter, end, end)
	if err != nil {
		return nil, fmt.Errorf("stock as of: %w", err)
	}
	var out []StockRow
	for _, b := range batches {
		if b.Opening == 0 {
			continue
		}
		row, closing := batchRow(b), b.Opening
		b.Opening, b.Quarantined = 0, 0 // quarantine is only known now
		row.add(b, closing, q.SeesCost)
		out = append(out, row)
	}
	return out[:min(len(out), limit)], nil
}

// NearExpiry is the batches in stock today that expire on or before the period's last day, soonest first;
// at most limit rows.
func (h StockReports) NearExpiry(ctx context.Context, q StockReportQuery, limit int) ([]StockRow, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return nil, fmt.Errorf("near expiry: %w", err)
	}
	f := q.Filter
	f.ExpiryTo = &q.Period.To
	_, end := q.Period.Instants(w.OffsetMinutes)
	batches, err := h.ledger.ReadLedger(ctx, q.TenantID, f, end, end)
	if err != nil {
		return nil, fmt.Errorf("near expiry: %w", err)
	}
	var out []StockRow
	for _, b := range batches {
		if b.OnHand <= 0 || b.Expiry == nil {
			continue
		}
		row := batchRow(b)
		row.DaysLeft = int(b.Expiry.Sub(w.Today).Hours() / 24)
		b.Opening, b.In, b.Out, b.Adjusted = 0, 0, 0, 0
		row.add(b, b.OnHand, q.SeesCost)
		out = append(out, row)
	}
	slices.SortStableFunc(out, func(a, b StockRow) int { return a.Expiry.Compare(*b.Expiry) })
	return out[:min(len(out), limit)], nil
}
