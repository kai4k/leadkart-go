//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; a handful of short tenant-scoped txs.
// arch-test:sql-contract — the receivables projection's write-off half, on real Postgres under RLS.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// TestReceivables_AWriteOffSettlesTheBalance (APR-I9, the write-off half of the merged formula): the
// projection answers outstanding = billed − net received − credited − written off, each part on its
// own column, the same figure through the order (the write-off check) and the invoice (the order
// read); another company reads nothing. The receivables branch adds the bounce-charge half (+ bounce
// charges, cheque returns negative): the integrator extends this walk with a bounce charge.
func TestReceivables_AWriteOffSettlesTheBalance(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	billed := inv.GrandTotalPaise()
	orderID := inv.OrderID()
	balances := adapters.NewReceivableBalances(pool, tx)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	addPayment(t, adapters.NewPaymentRepository(pool, tx), tid, orderID.String(), payment.KindFull, 1000, nowUTC())
	addPayment(t, adapters.NewPaymentRepository(pool, tx), tid, orderID.String(), payment.KindRefund, 200, nowUTC())
	require.NoError(t, mintNote(t, tx, adapters.NewCreditNoteRepository(pool, tx), tid, invID, invoicenumber.KindCreditNote, 500))
	w, err := writeoff.New(writeoff.NewInput{
		ID: writeoff.ID(uuid.NewString()), TenantID: tid, OrderID: orderID.String(), InvoiceID: invID.String(), NumberSeq: 1,
		AmountPaise: 300, Reason: "short payment on delivery", IssuedBy: actor, IssuedAt: nowUTC(),
	})
	require.NoError(t, err)
	require.NoError(t, adapters.NewWriteOffRepository(pool, tx).Add(ctx, w))

	got, err := balances.ReceivableOf(ctx, tid, invID.String())
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, billed, got.BilledPaise)
	require.EqualValues(t, 800, got.ReceivedPaise, "a refund is negative")
	require.EqualValues(t, 500, got.CreditedPaise)
	require.EqualValues(t, 300, got.WrittenOffPaise)
	require.Equal(t, billed-800-500-300, got.OutstandingPaise, "billed − net − credited − written off")

	invoiceOf, owed, err := balances.Outstanding(ctx, tid, order.ID(orderID.String()))
	require.NoError(t, err)
	require.Equal(t, invID.String(), invoiceOf)
	require.Equal(t, got.OutstandingPaise, owed, "the write-off check reads the same figure")

	_, err = balances.ReceivableOf(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, invID.String())
	require.ErrorIs(t, err, query.ErrReceivableNotFound, "another company reads nothing")
}
