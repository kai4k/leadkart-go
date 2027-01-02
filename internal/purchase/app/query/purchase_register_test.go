package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// registerRows answers each source once: the rows after the asked position.
type registerRows struct{ bills, notes []query.PurchaseRegisterRow }

func after(rows []query.PurchaseRegisterRow, a query.PurchaseRegisterAfter, limit int) []query.PurchaseRegisterRow {
	var out []query.PurchaseRegisterRow
	for _, v := range rows {
		if len(out) < limit && v.At.After(a.At) {
			out = append(out, v)
		}
	}
	return out
}

func (r registerRows) PurchaseRegisterBills(_ context.Context, _ tenancy.ID, _ query.PurchaseRegisterFilter, a query.PurchaseRegisterAfter, limit int) ([]query.PurchaseRegisterRow, error) {
	return after(r.bills, a, limit), nil
}

func (r registerRows) PurchaseRegisterNotes(_ context.Context, _ tenancy.ID, _ query.PurchaseRegisterFilter, a query.PurchaseRegisterAfter, limit int) ([]query.PurchaseRegisterRow, error) {
	return after(r.notes, a, limit), nil
}

func (r registerRows) CountPurchaseRegister(context.Context, tenancy.ID, query.PurchaseRegisterFilter, bool, bool, int) (int, error) {
	return len(r.bills) + len(r.notes), nil
}

func registerRow(kind string, month time.Month, day int, tax int64, eligible bool) query.PurchaseRegisterRow {
	at := time.Date(2026, month, day, 0, 0, 0, 0, time.UTC)
	v := query.PurchaseRegisterRow{Kind: kind, ID: uuid.NewString(), At: at, Date: at, TaxablePaise: tax * 10, CGSTPaise: tax / 2, SGSTPaise: tax / 2, TaxPaise: tax, ITCEligible: eligible}
	if eligible {
		v.ITCPaise, v.ITCCGSTPaise, v.ITCSGSTPaise = tax, tax/2, tax/2
	}
	return v
}

// a held bill's tax is not claimable until the bill is accepted
func heldRow(month time.Month, day int, tax int64) query.PurchaseRegisterRow {
	v := registerRow(query.RegisterBill, month, day, tax, true)
	v.Held, v.ITCPaise = true, 0
	return v
}

// a note with lines of both kinds reverses only the credit its eligible lines had claimed
func TestCreditSummary_AMixedNoteReversesItsEligibleTaxOnly(t *testing.T) {
	t.Parallel()
	note := registerRow(query.RegisterDebitNote, 11, 2, -30, true)
	note.ITCPaise, note.ITCCGSTPaise, note.ITCSGSTPaise = -20, -10, -10
	period := reportperiod.Period{From: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}

	months, err := query.NewCreditSummaryHandler(registerRows{notes: []query.PurchaseRegisterRow{note}}).Handle(t.Context(), query.CreditSummaryQuery{Period: period})

	require.NoError(t, err)
	require.Equal(t, []query.CreditSummaryRow{{Month: "2026-11", ReversedCGST: 10, ReversedSGST: 10, NetITCPaise: -20}}, months)
}

func TestPurchaseRegister_NotesNetAndITCFollowsEligibility(t *testing.T) {
	t.Parallel()
	reader := registerRows{
		bills: []query.PurchaseRegisterRow{
			registerRow(query.RegisterBill, 11, 1, 100, true), registerRow(query.RegisterBill, 11, 3, 40, false),
			registerRow(query.RegisterBill, 12, 1, 60, true), heldRow(12, 2, 70),
		},
		notes: []query.PurchaseRegisterRow{registerRow(query.RegisterDebitNote, 11, 2, -20, true), registerRow(query.RegisterDebitNote, 11, 4, -8, false)},
	}
	period := reportperiod.Period{From: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}

	page, err := query.NewPurchaseRegisterHandler(reader).Handle(t.Context(), query.PurchaseRegisterQuery{Period: period, Limit: 3})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	require.Equal(t, []string{query.RegisterBill, query.RegisterDebitNote, query.RegisterBill},
		[]string{page.Items[0].Kind, page.Items[1].Kind, page.Items[2].Kind}, "merged in date order")

	months, err := query.NewCreditSummaryHandler(reader).Handle(t.Context(), query.CreditSummaryQuery{Period: period})
	require.NoError(t, err)
	require.Equal(t, []query.CreditSummaryRow{
		{Month: "2026-11", TaxablePaise: 1400, EligibleCGST: 50, EligibleSGST: 50, ReversedCGST: 10, ReversedSGST: 10, NetITCPaise: 80},
		{Month: "2026-12", TaxablePaise: 1300, EligibleCGST: 30, EligibleSGST: 30, NetITCPaise: 60, HeldITCPaise: 70},
	}, months)
}
