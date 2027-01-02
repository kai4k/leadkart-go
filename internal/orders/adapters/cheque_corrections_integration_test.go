//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a handful of short txs.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// Undone cheque steps are stored, the money follows them, and a cheque can clear again afterwards.
func TestChequeCorrections_ArePersistedAndTheChequeCanClearAgain(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	cheques := adapters.NewChequeRepository(pool, tx)
	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	orders := adapters.NewOrderRepository(pool, tx)
	store := adapters.NewReceivableStore(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	ctx := tenancy.WithID(t.Context(), tid)
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	o, err := orders.GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	total := inv.GrandTotalPaise()

	newPayID := func() payment.ID { return payment.ID(uuid.NewString()) }
	record := command.NewRecordChequeHandler(tx, accounts, cheques, orders, policy, time.Now, func() cheque.ID { return cheque.ID(uuid.NewString()) })
	deposit := command.NewDepositChequeHandler(tx, accounts, cheques, adapters.NewDepositSlipRepository(pool, tx), policy, time.Now)
	clearing := command.NewClearChequeHandler(tx, accounts, cheques, payments, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	bounce := command.NewBounceChequeHandler(tx, accounts, cheques, payments, orders, adapters.NewOutboxEnqueuer(), policy, time.Now, newPayID)
	settle := command.NewSettleChequeHandler(tx, accounts, cheques, policy, time.Now)
	undoDeposit := command.NewUndoChequeDepositHandler(tx, accounts, cheques, time.Now)
	undoClearance := command.NewUndoChequeClearanceHandler(tx, accounts, cheques, payments, adapters.NewOutboxEnqueuer(), time.Now, newPayID)
	undoSettlement := command.NewUndoChequeSettlementHandler(tx, accounts, cheques, time.Now)

	id, err := record.Handle(ctx, command.RecordChequeCommand{
		TenantID: tid, CustomerLeadID: o.CustomerLeadID().String(), Number: "009911", DraweeBank: "Axis Bank", DrawerName: "Rao Agencies",
		AmountPaise: total, ChequeDate: expiry.BusinessDay(time.Now(), 330),
		Allocations: []command.AllocationInput{{OrderID: inv.OrderID().String(), AmountPaise: total}}, By: actor,
	})
	require.NoError(t, err)
	day := command.ChequeDayCommand{TenantID: tid, ChequeID: id, By: actor}
	undo := command.UndoChequeCommand{TenantID: tid, ChequeID: id, Reason: "keyed against the wrong cheque", By: actor}
	outstanding := func() int64 {
		r, err := store.Get(ctx, tid, invID.String())
		require.NoError(t, err)
		return r.OutstandingPaise
	}
	clearIt := func() {
		require.NoError(t, clearing.Handle(ctx, command.ClearChequeCommand{TenantID: tid, ChequeID: id, By: actor}))
	}

	require.NoError(t, deposit.Handle(ctx, day))
	for range 2 { // the second round reuses the cheque, order, kind and presentation of the first
		clearIt()
		require.Zero(t, outstanding())
		require.NoError(t, undoClearance.Handle(ctx, undo))
		require.Equal(t, total, outstanding(), "the money is owed again")
	}
	require.NoError(t, undoDeposit.Handle(ctx, undo))
	got, err := cheques.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.Equal(t, cheque.StateInHand, got.State())
	require.Len(t, got.Corrections(), 3)
	require.Equal(t, cheque.StepDeposit, got.Corrections()[2].Step)
	require.Equal(t, undo.Reason, got.Corrections()[2].Reason)
	require.Equal(t, actor, got.Corrections()[2].By)

	require.NoError(t, deposit.Handle(ctx, day))
	require.NoError(t, bounce.Handle(ctx, command.BounceChequeCommand{TenantID: tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: actor}))
	require.NoError(t, settle.Handle(ctx, day))
	require.NoError(t, undoSettlement.Handle(ctx, undo))
	got, err = cheques.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.Equal(t, cheque.StateBounced, got.State())
	require.Nil(t, got.Returns()[0].SettledOn)
	require.Len(t, got.Corrections(), 4)
	paid, err := payments.ListByOrder(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	require.Len(t, paid, 4, "two clearances and their two reversals")
}
