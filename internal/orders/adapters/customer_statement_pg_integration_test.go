//go:build integration

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// The statement's balance is what the customer owes: the open bills' dues less the credit still to apply, after every
// kind of movement; a cheque not yet cleared moves neither. Another company reads none of it.
// SQL-contract: every money movement the statement reads, under tenant isolation.
func TestCustomerStatement_ClosingBalanceEqualsTheDues(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
	defer cancel()
	b.ctx = ctx
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	opening, err := openingreceivable.New(openingreceivable.NewInput{ID: openingreceivable.ID(uuid.NewString()), TenantID: b.tid, CustomerLeadID: lead,
		Kind: openingreceivable.KindBill, Number: "OB-1", BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TermsDays: 30,
		OpenPaise: 3_000, ImportID: uuid.NewString(), Actor: b.actor, Now: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, adapters.NewOpeningReceivableRepository(b.pool, b.tx).AddMany(b.ctx, b.tid, []*openingreceivable.OpeningReceivable{opening}))
	w, err := writeoff.New(writeoff.NewInput{ID: writeoff.ID(uuid.NewString()), TenantID: b.tid, OrderID: o.ID().String(), InvoiceID: inv.ID().String(),
		NumberSeq: 1, AmountPaise: 300, Reason: "short payment on delivery", IssuedBy: b.actor, IssuedAt: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, underOrderMoneyLock(t, b.tx, b.tid, w.OrderID(), func(ctx context.Context) error {
		return adapters.NewWriteOffRepository(b.pool, b.tx).Add(ctx, w)
	}))
	rev, err := writeoff.NewReversal(w, writeoff.ReversalInput{ID: writeoff.ID(uuid.NewString()), NumberSeq: 2,
		Reason: "posted on the wrong bill", By: b.actor, At: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, underOrderMoneyLock(t, b.tx, b.tid, w.OrderID(), func(ctx context.Context) error {
		return adapters.NewWriteOffRepository(b.pool, b.tx).Add(ctx, rev)
	}))
	onAccount := b.recordOnAccount(lead, 2_000, time.Time{})
	_, err = b.refundAdvance(b.tx).Handle(b.ctx, command.RefundAdvanceCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		ReceiptID: onAccount.ID(), AmountPaise: 500, Method: string(payment.MethodNEFT)})
	require.NoError(t, err)
	b.cheque(lead, true, o)

	day := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	window := query.StatementWindow{From: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), To: day, OffsetMinutes: 330, MaxLines: 100, MaxBills: 100}
	reader := adapters.NewCreditReader(b.pool, b.tx)
	facts, err := reader.CustomerStatement(b.ctx, b.tid, lead, window)
	require.NoError(t, err)
	closing := facts.BroughtForwardPaise
	for _, l := range facts.Lines {
		closing += l.DebitPaise - l.CreditPaise
	}
	var owed int64
	for _, bill := range facts.OpenBills {
		owed += bill.OutstandingPaise
	}
	require.Len(t, facts.OpenBills, 2)
	require.Equal(t, owed-b.creditToApply(lead), closing)

	window.From = day
	after, err := reader.CustomerStatement(b.ctx, b.tid, lead, window)
	require.NoError(t, err)
	require.Empty(t, after.Lines)
	require.Equal(t, closing, after.BroughtForwardPaise, "an empty later period brings the balance forward")

	window.From = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	other := tenancy.ID(uuid.NewString())
	theirs, err := reader.CustomerStatement(tenancy.WithID(t.Context(), other), other, lead, window)
	require.NoError(t, err)
	require.Empty(t, theirs.Lines)
	require.Empty(t, theirs.OpenBills)
	require.Zero(t, theirs.BroughtForwardPaise)
}
