package query

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// The kinds of the purchase register's rows.
const (
	RegisterBill             = "bill"
	RegisterBillCancellation = "bill_cancellation" // a cancelled bill's reversal, on the day it was cancelled
	RegisterDebitNote        = "debit_note"
	// RegisterDebitNoteCancellation is a cancelled debit note's reversal, on the day it was cancelled.
	RegisterDebitNoteCancellation = "debit_note_cancellation"
)

// PurchaseRegisterRow is one document at one GST rate. A debit note's and a cancellation's money is negative.
type PurchaseRegisterRow struct {
	Kind, ID, Number                   string
	SupplierID, SupplierName, GSTIN    string // name and GSTIN as the document recorded them
	SupplierState, InvoiceNo           string
	At                                 time.Time // sort key: the bill date's first instant, or when the note was raised
	Date                               time.Time // the bill date, or the note's business day
	RateBps                            int
	TaxablePaise, CGSTPaise, SGSTPaise int64
	IGSTPaise, TaxPaise, ITCPaise      int64
	TCSPaise                           int64 // on a bill's first row only; never part of ITC
	// The credit a note or cancellation reverses, by head: a note may hold both eligible and ineligible lines.
	ITCCGSTPaise, ITCSGSTPaise, ITCIGSTPaise int64
	ITCEligible, Held                        bool
}

// PurchaseRegisterFilter is what each source statement binds.
type PurchaseRegisterFilter struct {
	From, To   time.Time // bill dates, both inclusive
	Start, End time.Time // the same days as instants, half-open
	SupplierID string    // "" = any
	ITC        *bool     // nil = any
	RateBps    *int      // nil = any
}

// PurchaseRegisterAfter resumes the register after a row; the zero value starts it.
type PurchaseRegisterAfter struct {
	At      time.Time
	ID      uuid.UUID
	RateBps int
}

// PurchaseRegisterQuery asks for the register of a period.
type PurchaseRegisterQuery struct {
	TenantID   tenancy.ID
	Period     reportperiod.Period
	SupplierID string
	Kind       string // "" = both
	ITC        *bool
	RateBps    *int
	After      PurchaseRegisterAfter
	Limit      int // rows Handle reads
}

// PurchaseRegisterReader reads each source in (At, id, rate) order, after a position.
type PurchaseRegisterReader interface {
	PurchaseRegisterBills(ctx context.Context, tid tenancy.ID, f PurchaseRegisterFilter, after PurchaseRegisterAfter, limit int) ([]PurchaseRegisterRow, error)
	PurchaseRegisterNotes(ctx context.Context, tid tenancy.ID, f PurchaseRegisterFilter, after PurchaseRegisterAfter, limit int) ([]PurchaseRegisterRow, error)
	// CountPurchaseRegister counts each wanted source up to limit and adds them.
	CountPurchaseRegister(ctx context.Context, tid tenancy.ID, f PurchaseRegisterFilter, bills, notes bool, limit int) (int, error)
}

// PurchaseRegisterHandler serves the purchase register and its file.
type PurchaseRegisterHandler struct{ reader PurchaseRegisterReader }

// NewPurchaseRegisterHandler wires the handler.
func NewPurchaseRegisterHandler(reader PurchaseRegisterReader) PurchaseRegisterHandler {
	if reader == nil {
		panic("query: NewPurchaseRegisterHandler reader required")
	}
	return PurchaseRegisterHandler{reader: reader}
}

// Handle reads the first q.Limit rows after q.After, bills and debit notes merged by date.
func (h PurchaseRegisterHandler) Handle(ctx context.Context, q PurchaseRegisterQuery) (pagination.Page[PurchaseRegisterRow], error) {
	var none pagination.Page[PurchaseRegisterRow]
	var rows []PurchaseRegisterRow
	var err error
	f := q.filter()
	if q.Kind != RegisterDebitNote {
		if rows, err = h.reader.PurchaseRegisterBills(ctx, q.TenantID, f, q.After, q.Limit+1); err != nil {
			return none, fmt.Errorf("purchase register: bills: %w", err)
		}
	}
	if q.Kind != RegisterBill {
		notes, err := h.reader.PurchaseRegisterNotes(ctx, q.TenantID, f, q.After, q.Limit+1)
		if err != nil {
			return none, fmt.Errorf("purchase register: debit notes: %w", err)
		}
		rows = append(rows, notes...)
	}
	slices.SortStableFunc(rows, func(a, b PurchaseRegisterRow) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID), cmp.Compare(a.RateBps, b.RateBps))
	})
	if len(rows) > q.Limit {
		return pagination.Page[PurchaseRegisterRow]{Items: rows[:q.Limit], HasMore: true}, nil
	}
	return pagination.Page[PurchaseRegisterRow]{Items: rows}, nil
}

// Count is the register's row count, read no further than limit per source.
func (h PurchaseRegisterHandler) Count(ctx context.Context, q PurchaseRegisterQuery, limit int) (int, error) {
	n, err := h.reader.CountPurchaseRegister(ctx, q.TenantID, q.filter(), q.Kind != RegisterDebitNote, q.Kind != RegisterBill, limit)
	if err != nil {
		return 0, fmt.Errorf("purchase register: count: %w", err)
	}
	return n, nil
}

func (q PurchaseRegisterQuery) filter() PurchaseRegisterFilter {
	start, end := q.Period.Instants(company.BusinessDayOffsetMinutes())
	return PurchaseRegisterFilter{
		From: q.Period.From, To: q.Period.To, Start: start, End: end,
		SupplierID: q.SupplierID, ITC: q.ITC, RateBps: q.RateBps,
	}
}
