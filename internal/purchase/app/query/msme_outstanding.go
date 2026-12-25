package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// MSMEOutstandingRow is one unpaid bill of a micro or small supplier.
type MSMEOutstandingRow struct {
	ID, Kind, SupplierID, SupplierName string // Kind is bill or opening
	Category, Udyam, Number            string
	BillDate, AgreedDue, MSMEDue       time.Time
	DaysPastDue                        int // past the MSME due date
	OutstandingPaise, AtRiskPaise      int64
}

// MSMEOutstandingQuery asks for what is unpaid on bills dated on or before the period's end.
type MSMEOutstandingQuery struct {
	TenantID    tenancy.ID
	Period      reportperiod.Period
	SupplierID  string // "" = any
	Category    string // "" = micro and small
	OverdueOnly bool
	Now         time.Time
	Limit       int // at most this many rows
}

// MSMEOutstandingFilter is what the statement binds.
type MSMEOutstandingFilter struct {
	To                   time.Time
	SupplierID, Category string
	DueBefore            time.Time // zero = any MSME due date
}

// MSMEOutstandingReader reads the unpaid bills, the earliest MSME due date first.
type MSMEOutstandingReader interface {
	MSMEOutstanding(ctx context.Context, tid tenancy.ID, f MSMEOutstandingFilter, limit int) ([]MSMEOutstandingRow, error)
}

// MSMEOutstandingHandler serves the MSME outstanding report.
type MSMEOutstandingHandler struct{ reader MSMEOutstandingReader }

// NewMSMEOutstandingHandler wires the handler.
func NewMSMEOutstandingHandler(reader MSMEOutstandingReader) MSMEOutstandingHandler {
	if reader == nil {
		panic("query: NewMSMEOutstandingHandler reader required")
	}
	return MSMEOutstandingHandler{reader: reader}
}

// Handle reads the unpaid bills. An unpaid bill whose MSME date falls in the financial year of the
// period's end, or earlier, is at risk under section 43B(h).
func (h MSMEOutstandingHandler) Handle(ctx context.Context, q MSMEOutstandingQuery) ([]MSMEOutstandingRow, error) {
	today := company.BusinessDay(q.Now)
	f := MSMEOutstandingFilter{To: q.Period.To, SupplierID: q.SupplierID, Category: q.Category}
	if q.OverdueOnly {
		f.DueBefore = today
	}
	rows, err := h.reader.MSMEOutstanding(ctx, q.TenantID, f, q.Limit)
	if err != nil {
		return nil, fmt.Errorf("msme outstanding: %w", err)
	}
	_, yearEnd, _ := reportperiod.FinancialYearOf(q.Period.To)
	for i := range rows {
		r := &rows[i]
		r.DaysPastDue = max(0, int(today.Sub(r.MSMEDue).Hours()/24))
		if !r.MSMEDue.After(yearEnd) {
			r.AtRiskPaise = r.OutstandingPaise
		}
	}
	return rows, nil
}
