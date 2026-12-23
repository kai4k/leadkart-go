//go:build integration

package adapters_test

import (
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// arch-test:no-timeout-needed — bounded by the fixture's own context and the test binary timeout.
func TestReleaseStockSubscriber_CancelReleasesTheHoldOnceAndAReplayReleasesNothing(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	orderID := uuid.NewString()
	_, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, RequestID: uuid.New(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.EqualValues(t, 40, rig.reserved(t, b))

	sub := subscribers.NewReleaseStockSubscriber(rig.release, rig.reopened, slog.New(slog.DiscardHandler))
	evt := &ordersevents.OrderCancelledV1{
		TenantIDClaim: uuid.MustParse(rig.tid.String()), OrderID: orderID, Reason: "customer cancelled",
		CancelledByMembership: rig.actor.String(),
	}

	require.NoError(t, sub.Handle(rig.ctx, evt))
	require.Zero(t, rig.reserved(t, b), "the cancel returns the whole hold to available")
	require.NoError(t, sub.Handle(rig.ctx, evt), "a redelivered cancel is a no-op")
	require.Zero(t, rig.reserved(t, b))
}

// arch-test:no-timeout-needed — bounded by the fixture's own context and the test binary timeout.
func TestReleaseStockSubscriber_ReopenReleasesOncePerReleaseRequest(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	orderID, reservation, release := uuid.New(), uuid.New(), uuid.New()
	_, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID.String(), RequestID: reservation, ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 25}},
	})
	require.NoError(t, err)
	require.EqualValues(t, 25, rig.reserved(t, b))

	sub := subscribers.NewReleaseStockSubscriber(rig.release, rig.reopened, slog.New(slog.DiscardHandler))
	evt := &ordersevents.OrderReopenedV1{
		TenantIDClaim: uuid.MustParse(rig.tid.String()), OrderID: orderID.String(),
		ReservationRequestID: reservation.String(), ReleaseRequestID: release.String(),
		ByMembershipID: rig.actor.String(),
	}

	require.NoError(t, sub.HandleReopened(rig.ctx, evt))
	require.Zero(t, rig.reserved(t, b), "the reopen returns the order's hold to available")
	require.NoError(t, sub.HandleReopened(rig.ctx, evt), "a redelivered reopen answers from the request row")
	require.Zero(t, rig.reserved(t, b))
}
