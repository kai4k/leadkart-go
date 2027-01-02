package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

func TestCancelJobWork_MaterialComesBackAndReceiptCancelTakesItOutAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	worker := w.manufacturer(gstinKA)
	carton := w.carton(1000)
	sent, err := w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 400, ValuePaise: 80000}}})
	require.NoError(t, err)
	_, err = w.receiveBackHandler().Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID,
		ReceivedOn: fixedNow, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 30, QtyConsumed: 370}}})
	require.NoError(t, err)

	cancelReceipt := command.NewCancelJobWorkReceiptHandler(w.uow, fakeMaterialLock{}, w.challans, w.materials, clock, newID)
	require.NoError(t, cancelReceipt.Handle(t.Context(), command.CancelJobWorkReceiptCommand{TenantID: w.tenantID, Actor: w.actor,
		ChallanID: sent.ChallanID, ReceiptNo: 1, Reason: "typed twice"}))
	require.EqualValues(t, 600, w.materials.Materials[carton].OnHand(), "the 30 returned are with the job worker again")
	require.Equal(t, jobwork.StateOpen, w.challans.Challans[sent.ChallanID].State())

	cancel := command.NewCancelJobWorkHandler(w.uow, fakeMaterialLock{}, w.challans, w.materials, clock, newID)
	require.NoError(t, cancel.Handle(t.Context(), command.CancelJobWorkCommand{TenantID: w.tenantID, Actor: w.actor,
		ChallanID: sent.ChallanID, Reason: "never sent"}))
	require.EqualValues(t, 1000, w.materials.Materials[carton].OnHand(), "all that was sent is stock again")
	require.Equal(t, jobwork.StateCancelled, w.challans.Challans[sent.ChallanID].State())
}

func TestCancelJobWorkReceipt_RefusedWhenTheReturnedMaterialIsUsedUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	worker := w.manufacturer(gstinKA)
	carton := w.carton(400)
	sent, err := w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 400, ValuePaise: 80000}}})
	require.NoError(t, err)
	_, err = w.receiveBackHandler().Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID,
		ReceivedOn: fixedNow, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 30}}})
	require.NoError(t, err)
	_, err = w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 30, ValuePaise: 1}}})
	require.NoError(t, err)

	err = command.NewCancelJobWorkReceiptHandler(w.uow, fakeMaterialLock{}, w.challans, w.materials, clock, newID).Handle(t.Context(),
		command.CancelJobWorkReceiptCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceiptNo: 1, Reason: "typed twice"})
	require.ErrorIs(t, err, material.ErrInsufficientStock)
}
