package query

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// CreditSummaryRow is one month's input tax credit. The reversed amounts are positive.
type CreditSummaryRow struct {
	Month                                    string // "2026-11"
	TaxablePaise                             int64  // of the month's bills, less the bills cancelled in it
	EligibleCGST, EligibleSGST, EligibleIGST int64
	ReversedCGST, ReversedSGST, ReversedIGST int64
	NetITCPaise                              int64
	HeldITCPaise                             int64 // of held bills; in no other credit figure
}

// CreditSummaryQuery asks for the credit of a period, month by month.
type CreditSummaryQuery struct {
	TenantID tenancy.ID
	Period   reportperiod.Period
}

// CreditSummaryHandler sums the purchase register by month.
type CreditSummaryHandler struct{ register PurchaseRegisterHandler }

// NewCreditSummaryHandler wires the handler over the register's reader.
func NewCreditSummaryHandler(reader PurchaseRegisterReader) CreditSummaryHandler {
	return CreditSummaryHandler{register: NewPurchaseRegisterHandler(reader)}
}

// Handle returns a row for every month of the period that has a bill or a debit note.
// shortcut: it reads the period's register rows; sum in SQL if a year of them gets slow.
func (h CreditSummaryHandler) Handle(ctx context.Context, q CreditSummaryQuery) ([]CreditSummaryRow, error) {
	ask := PurchaseRegisterQuery{TenantID: q.TenantID, Period: q.Period, Limit: reportperiod.MaxReportRows}
	months := []CreditSummaryRow{}
	for {
		page, err := h.register.Handle(ctx, ask)
		if err != nil {
			return nil, fmt.Errorf("itc summary: %w", err)
		}
		for _, v := range page.Items {
			// the register is in date order, so a new month is always appended
			if month := v.Date.Format(expiry.MonthLayout); len(months) == 0 || months[len(months)-1].Month != month {
				months = append(months, CreditSummaryRow{Month: month})
			}
			months[len(months)-1].add(v)
		}
		if !page.HasMore {
			return months, nil
		}
		last := page.Items[len(page.Items)-1]
		id, err := uuid.Parse(last.ID)
		if err != nil {
			return nil, fmt.Errorf("itc summary: row id: %w", err)
		}
		ask.After = PurchaseRegisterAfter{At: last.At, ID: id, RateBps: last.RateBps}
	}
}

func (m *CreditSummaryRow) add(v PurchaseRegisterRow) {
	m.NetITCPaise += v.ITCPaise // a note's is negative
	if v.Kind != RegisterDebitNote {
		m.TaxablePaise += v.TaxablePaise
	}
	if v.Held && v.ITCEligible {
		m.HeldITCPaise += v.TaxPaise
	}
	if !v.ITCEligible || v.Held {
		return
	}
	if v.Kind == RegisterBill {
		m.EligibleCGST, m.EligibleSGST, m.EligibleIGST = m.EligibleCGST+v.CGSTPaise, m.EligibleSGST+v.SGSTPaise, m.EligibleIGST+v.IGSTPaise
		return
	}
	m.ReversedCGST, m.ReversedSGST, m.ReversedIGST = m.ReversedCGST-v.ITCCGSTPaise, m.ReversedSGST-v.ITCSGSTPaise, m.ReversedIGST-v.ITCIGSTPaise
}
