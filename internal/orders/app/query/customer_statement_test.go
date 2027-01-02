package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type statementFake struct{ facts query.StatementFacts }

func (f statementFake) CustomerStatement(context.Context, tenancy.ID, string, query.StatementWindow) (query.StatementFacts, error) {
	return f.facts, nil
}

// The balance runs from the brought-forward figure; an application moves nothing; a bad range is refused.
func TestGetCustomerStatement_RunningBalanceAndRange(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	h := query.NewGetCustomerStatementHandler(statementFake{query.StatementFacts{BroughtForwardPaise: 100, Lines: []query.StatementLine{
		{Day: day, Kind: "invoice", DebitPaise: 500},
		{Day: day, Kind: "receipt", CreditPaise: 700, NumberSeq: 1},
		{Day: day, Kind: "application", AppliedPaise: 500},
	}}}, &leadsFake{assignee: map[string]string{"lead-1": "rep"}}, query.WithPolicy(initialPolicy{}))
	q := query.GetCustomerStatementQuery{TenantID: tenancy.ID("t"), CustomerLeadID: "lead-1", Scope: leadscope.All(), To: day}

	got, err := h.Handle(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, got.Entries, 3)
	assert.Equal(t, []int64{600, -100, -100}, []int64{got.Entries[0].BalancePaise, got.Entries[1].BalancePaise, got.Entries[2].BalancePaise})
	assert.Equal(t, int64(-100), got.ClosingBalancePaise)
	assert.Equal(t, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), got.From, "the financial year's first day")

	q.From = day.AddDate(0, 0, 1)
	_, err = h.Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrStatementFromAfterTo)
	q.From = day.AddDate(-2, 0, 0)
	_, err = h.Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrStatementRangeTooLong)

	// an unknown customer, and one that is another person's, both read as not there
	q.From = time.Time{}
	q.CustomerLeadID = "lead-2"
	_, err = h.Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrCustomerNotFound)
	q.CustomerLeadID, q.Scope = "lead-1", scopeOf(t, leadscope.Input{MembershipID: scopePeer})
	_, err = h.Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrCustomerNotFound)
}

// A statement that cannot list every unpaid bill is refused: its ageing would not add up to the balance.
func TestGetCustomerStatement_RefusesMoreOpenBillsThanItHolds(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	h := query.NewGetCustomerStatementHandler(statementFake{query.StatementFacts{OpenBills: make([]query.StatementBill, 501)}},
		&leadsFake{assignee: map[string]string{"lead-1": "rep"}}, query.WithPolicy(initialPolicy{}))
	_, err := h.Handle(t.Context(), query.GetCustomerStatementQuery{TenantID: tenancy.ID("t"), CustomerLeadID: "lead-1", Scope: leadscope.All(), To: day})
	require.ErrorIs(t, err, query.ErrStatementTooManyBills)
}

// A reversed payment is named for what it takes back: a refund, or a cheque clearing recorded by mistake.
func TestGetCustomerStatement_NamesReversedPayments(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	h := query.NewGetCustomerStatementHandler(statementFake{query.StatementFacts{Lines: []query.StatementLine{
		{Day: day, Kind: "refund_reversal", Reference: "SO-1", CreditPaise: 100},
		{Day: day, Kind: "cheque_clearing_undone", Reference: "SO-1", DebitPaise: 100},
	}}}, &leadsFake{assignee: map[string]string{"lead-1": "rep"}}, query.WithPolicy(initialPolicy{}))

	got, err := h.Handle(t.Context(), query.GetCustomerStatementQuery{TenantID: tenancy.ID("t"), CustomerLeadID: "lead-1", Scope: leadscope.All(), To: day})

	require.NoError(t, err)
	require.Len(t, got.Entries, 2)
	assert.Equal(t, "Refund reversed on SO-1", got.Entries[0].Narration)
	assert.Equal(t, "Cheque clearing undone on SO-1", got.Entries[1].Narration)
}
