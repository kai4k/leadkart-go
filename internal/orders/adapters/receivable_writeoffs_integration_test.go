//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped txs.
// arch-test:sql-contract — the receivables projection's write-off half, on real Postgres under RLS.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// TestReceivables_AWriteOffSettlesTheBalance (APR-I9, the merged formula): the projection answers
// outstanding = billed − net received − credited − written off + bounce charges, each part on its
// own column, the same figure through the order (the write-off check), the invoice (the order read)
// and the receivables list row; another company reads nothing.
func TestReceivables_AWriteOffSettlesTheBalance(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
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
	require.NoError(t, underOrderMoneyLock(t, tx, tid, w.OrderID(), func(ctx context.Context) error { return adapters.NewWriteOffRepository(pool, tx).Add(ctx, w) }))

	// a cheque for part of it comes back unpaid: the customer's bounce charge is owed on top
	cheques, policy := adapters.NewChequeRepository(pool, tx), adapters.NewPolicyReplicaRepository(pool, tx)
	ord, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, orderID)
	require.NoError(t, err)
	chequeID, err := command.NewRecordChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewOrderRepository(pool, tx), policy, time.Now,
		func() cheque.ID { return cheque.ID(uuid.NewString()) }).Handle(ctx, command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: ord.CustomerLeadID().String(), Number: "000777", DraweeBank: "SBI", DrawerName: "Sharma Medicos",
		AmountPaise: 100, ChequeDate: expiry.BusinessDay(time.Now(), 330),
		Allocations: []command.AllocationInput{{OrderID: orderID.String(), AmountPaise: 100}}, By: actor,
	})
	require.NoError(t, err)
	require.NoError(t, command.NewDepositChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now).
		Handle(ctx, command.ChequeDayCommand{TenantID: tid, ChequeID: chequeID}))
	charge := int64(250)
	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	require.NoError(t, command.NewBounceChequeHandler(tx, adapters.NewCustomerAccountRepository(pool, tx), cheques, adapters.NewPaymentRepository(pool, tx), adapters.NewOrderRepository(pool, tx), adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID).
		Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: chequeID, Reason: cheque.ReasonInsufficientFunds, CustomerChargePaise: &charge}))

	got, err := balances.ReceivableOf(ctx, tid, invID.String())
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, billed, got.BilledPaise)
	require.EqualValues(t, 800, got.ReceivedPaise, "a refund is negative")
	require.EqualValues(t, 500, got.CreditedPaise)
	require.EqualValues(t, 300, got.WrittenOffPaise)
	require.Equal(t, billed-800-500-300+charge, got.OutstandingPaise, "billed − net − credited − written off + bounce charges")

	invoiceOf, owed, err := balances.Outstanding(ctx, tid, order.ID(orderID.String()))
	require.NoError(t, err)
	require.Equal(t, invID.String(), invoiceOf)
	require.Equal(t, got.OutstandingPaise, owed, "the write-off check reads the same figure")

	row, err := adapters.NewReceivableStore(pool, tx).Get(ctx, tid, invID.String())
	require.NoError(t, err)
	require.EqualValues(t, 300, row.WrittenOffPaise, "the receivables list row names the write-off")
	// GOR-M14: the row names the bounce charge too, so it adds up
	require.Equal(t, charge, row.ChargesPaise)
	require.Equal(t, row.BilledPaise-row.ReceivedPaise-row.CreditedPaise-row.WrittenOffPaise+row.ChargesPaise, row.OutstandingPaise,
		"billed − received − credited − written off + charges is what is outstanding")
	require.Equal(t, charge, got.ChargesPaise, "the order's receivable names it as well")
	require.Equal(t, got.OutstandingPaise, row.OutstandingPaise, "and owes the same figure")

	// reversing it puts the amount back on the invoice; the voucher stays, and it is reversed once
	repo := adapters.NewWriteOffRepository(pool, tx)
	reverse := func(seq int64) (*writeoff.WriteOff, error) {
		rev, err := writeoff.NewReversal(w, writeoff.ReversalInput{
			ID: writeoff.ID(uuid.NewString()), NumberSeq: seq, Reason: "posted on the wrong bill", By: actor, At: nowUTC(),
		})
		require.NoError(t, err)
		return rev, underOrderMoneyLock(t, tx, tid, orderID.String(), func(ctx context.Context) error { return repo.Add(ctx, rev) })
	}
	rev, err := reverse(2)
	require.NoError(t, err)
	after, err := balances.ReceivableOf(ctx, tid, invID.String())
	require.NoError(t, err)
	require.Zero(t, after.WrittenOffPaise)
	require.Equal(t, got.OutstandingPaise+300, after.OutstandingPaise)
	stored, err := repo.GetByID(ctx, tid, w.ID())
	require.NoError(t, err)
	require.Equal(t, rev.ID(), stored.ReversedByID())
	_, err = reverse(3)
	require.ErrorIs(t, err, writeoff.ErrAlreadyReversed, "the unique index keeps it once")

	_, err = balances.ReceivableOf(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, invID.String())
	require.ErrorIs(t, err, query.ErrOrderReceivableNotFound, "another company reads nothing")
}

// TestWriteOffRepository_ListAndCountByOrder: an order's write-offs page oldest first by keyset, and another company
// reads none.
func TestWriteOffRepository_ListAndCountByOrder(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewWriteOffRepository(pool, tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(t.Context(), tid, invID)
	require.NoError(t, err)
	orderID := inv.OrderID().String()

	var want []writeoff.ID
	for n := range 3 {
		w, err := writeoff.New(writeoff.NewInput{
			ID: writeoff.ID(uuid.NewString()), TenantID: tid, OrderID: orderID, InvoiceID: invID.String(), NumberSeq: int64(n + 1),
			AmountPaise: 100, Reason: "short payment on delivery", IssuedBy: actor, IssuedAt: nowUTC().Add(time.Duration(n) * time.Minute),
		})
		require.NoError(t, err)
		require.NoError(t, underOrderMoneyLock(t, tx, tid, orderID, func(ctx context.Context) error { return repo.Add(ctx, w) }))
		want = append(want, w.ID())
	}

	var got []writeoff.ID
	var after pagination.Cursor
	for range len(want) + 1 {
		page, err := repo.ListByOrder(t.Context(), tid, orderID, after, 2)
		require.NoError(t, err)
		if len(page) == 0 {
			break
		}
		for _, w := range page {
			got = append(got, w.ID())
			after = pagination.Cursor{ID: w.ID().String(), SortValue: w.IssuedAt()}
		}
	}
	require.Equal(t, want, got)

	n, err := repo.CountByOrder(t.Context(), tid, orderID)
	require.NoError(t, err)
	require.Equal(t, 3, n)
	foreign, err := repo.ListByOrder(t.Context(), other, orderID, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, foreign)
	n, err = repo.CountByOrder(t.Context(), other, orderID)
	require.NoError(t, err)
	require.Zero(t, n)
}
