package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
)

func TestCorrections_AmendTheShipmentAndTakeBackADelivery(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	require.NoError(t, newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(), requestCmd(tID, cnID, actor)))
	require.NoError(t, repo.UpdateByID(t.Context(), tID, cnID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return cn.CompleteDispatch(cn.DispatchAttemptID(), fixedNow()), nil
	}))
	require.NoError(t, command.NewMarkDeliveredHandler(repo, fixedNow).Handle(t.Context(), command.MarkDeliveredCommand{
		TenantID: tID, ConsignmentNoteID: cnID, TransitionedByMembership: actor,
	}))

	require.NoError(t, command.NewAmendShipmentHandler(repo).Handle(t.Context(), command.AmendShipmentCommand{
		TenantID: tID, ConsignmentNoteID: cnID, CarrierName: "DTDC", DocketNumber: "DT-9", Reason: "typed wrong",
	}))
	correct := func(s shipment) error {
		return command.NewCorrectStatusHandler(repo, s, fixedNow).Handle(t.Context(), command.CorrectStatusCommand{
			TenantID: tID, ConsignmentNoteID: cnID, From: consignmentnote.StatusDelivered, Reason: "not delivered", CorrectedBy: actor,
		})
	}
	require.ErrorIs(t, correct(shipment{Returned: true}), consignmentnote.ErrInvalidTransition)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDelivered)
	require.NoError(t, correct(shipment{}))
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatched)

	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	require.Equal(t, "DT-9", got.DocketNumber())
}
