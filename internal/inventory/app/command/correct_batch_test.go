package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestCorrectBatch_TakenNumberIsRefused(t *testing.T) {
	t.Parallel()
	products, batches := newFakeProductRepo(), newFakeBatchRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "CORR-1")
	add := func(number string) *batch.Batch {
		b, err := batch.NewImported(testNewBatchID(), p.ID(), tid, actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: number, ManufactureDate: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}, fixedNow)
		require.NoError(t, err)
		require.NoError(t, batches.Add(t.Context(), b))
		return b
	}
	add("NB1")
	b := add("NB2")
	h := command.NewCorrectBatchHandler(batches, policytest.Default(), func() time.Time { return fixedNow })
	correct := func(c batch.Correction) error {
		return h.Handle(t.Context(), command.CorrectBatchCommand{TenantID: tid, ActorMembershipID: actor, BatchID: b.ID(), Correction: c, Reason: "typed wrong"})
	}

	require.ErrorIs(t, correct(batch.Correction{BatchNumber: ptrTo("NB1")}), batch.ErrBatchNumberTaken)
	got, err := batches.GetByID(t.Context(), tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, "NB2", got.BatchNumber())

	require.NoError(t, correct(batch.Correction{BatchNumber: ptrTo("NB3")}))
	got, err = batches.GetByID(t.Context(), tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, "NB3", got.BatchNumber())

	tomorrow := time.Date(fixedNow.Year(), fixedNow.Month(), fixedNow.Day()+1, 0, 0, 0, 0, time.UTC)
	require.ErrorIs(t, correct(batch.Correction{ManufactureDate: &tomorrow}), batch.ErrManufactureDateInFuture)

	err = h.Handle(t.Context(), command.CorrectBatchCommand{
		TenantID: tid, ActorMembershipID: actor, BatchID: testNewBatchID(),
		Correction: batch.Correction{ManufactureDate: &tomorrow}, Reason: "x",
	})
	require.ErrorIs(t, err, batch.ErrNotFound, "a batch that is not there answers before its values are judged")
}
