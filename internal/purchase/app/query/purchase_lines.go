package query

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PurchaseLineRow is one line of a live bill, the Rule 65 purchase record.
type PurchaseLineRow struct {
	BillID, SupplierName, DrugLicence, InvoiceNo string
	At                                           time.Time // sort key: the bill date's first instant
	Date                                         time.Time // the bill date
	Line                                         int       // 1-based, within the bill
	Item, HSN, Batch                             string    // Batch is "" for what carries none
	Mfg, Expiry                                  time.Time // zero = none
	Qty, FreeQty                                 int64
	RatePaise, TaxablePaise, TaxPaise            int64
}

// PurchaseLinesAfter resumes the register after a line; the zero value starts it.
type PurchaseLinesAfter struct {
	At   time.Time
	ID   uuid.UUID
	Line int
}

// PurchaseLinesQuery asks for the purchase lines of a period.
type PurchaseLinesQuery struct {
	TenantID   tenancy.ID
	Period     reportperiod.Period
	SupplierID string // "" = any
	ItemKind   string // product | material, "" = any
	After      PurchaseLinesAfter
	Limit      int // rows Handle reads
}

// PurchaseLinesReader reads the lines in (bill date, bill, line) order, after a position.
type PurchaseLinesReader interface {
	PurchaseLines(ctx context.Context, q PurchaseLinesQuery, limit int) ([]PurchaseLineRow, error)
	// CountPurchaseLines counts them up to limit.
	CountPurchaseLines(ctx context.Context, q PurchaseLinesQuery, limit int) (int, error)
}

// PurchaseLinesHandler serves the purchase lines and their file.
type PurchaseLinesHandler struct{ reader PurchaseLinesReader }

// NewPurchaseLinesHandler wires the handler.
func NewPurchaseLinesHandler(reader PurchaseLinesReader) PurchaseLinesHandler {
	if reader == nil {
		panic("query: NewPurchaseLinesHandler reader required")
	}
	return PurchaseLinesHandler{reader: reader}
}

// Handle reads the first q.Limit lines after q.After.
func (h PurchaseLinesHandler) Handle(ctx context.Context, q PurchaseLinesQuery) (pagination.Page[PurchaseLineRow], error) {
	rows, err := h.reader.PurchaseLines(ctx, q, q.Limit+1)
	if err != nil {
		return pagination.Page[PurchaseLineRow]{}, fmt.Errorf("purchase lines: %w", err)
	}
	if len(rows) > q.Limit {
		return pagination.Page[PurchaseLineRow]{Items: rows[:q.Limit], HasMore: true}, nil
	}
	return pagination.Page[PurchaseLineRow]{Items: rows}, nil
}

// Count is the number of lines, read no further than limit.
func (h PurchaseLinesHandler) Count(ctx context.Context, q PurchaseLinesQuery, limit int) (int, error) {
	n, err := h.reader.CountPurchaseLines(ctx, q, limit)
	if err != nil {
		return 0, fmt.Errorf("purchase lines: count: %w", err)
	}
	return n, nil
}
