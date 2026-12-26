package command_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
)

type shipment command.Shipment

func (s shipment) OrderShipment(context.Context, tenancy.ID, string) (command.Shipment, error) {
	return command.Shipment(s), nil
}

func TestRedispatch_OnlyWhileTheGoodsAreOut(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	require.NoError(t, newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(), requestCmd(tID, cnID, actor)))
	require.NoError(t, repo.UpdateByID(t.Context(), tID, cnID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return cn.CompleteDispatch(cn.DispatchAttemptID(), fixedNow()), nil
	}))
	require.NoError(t, command.NewMarkFailedHandler(repo, fixedNow).Handle(t.Context(), command.MarkFailedCommand{
		TenantID: tID, ConsignmentNoteID: cnID, Reason: "shop shut", TransitionedByMembership: actor,
	}))
	redispatch := func(s shipment) error {
		return command.NewRedispatchHandler(repo, &fakeAddress{facts: addressed}, ewayRule(false), s, fixedNow).Handle(t.Context(),
			command.RedispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, DocketNumber: "BDX-2", RequestedBy: actor})
	}

	require.ErrorIs(t, redispatch(shipment{}), consignmentnote.ErrInvalidTransition)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusFailed)
	require.NoError(t, redispatch(shipment{OutAndUnreturned: true}))
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatched)
}
