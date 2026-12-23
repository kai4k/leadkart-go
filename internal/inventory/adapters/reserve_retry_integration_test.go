//go:build integration

package adapters_test

import (
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// arch-test:no-timeout-needed — bounded by the fixture's own context and the test binary timeout.
func TestReserveStockOnRetry_ReservesUnderTheNewRequest(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	evt := &ordersevents.OrderStockReservationRetriedV1{
		TenantIDClaim: uuid.MustParse(rig.tid.String()), OrderID: uuid.NewString(), ReservationRequestID: uuid.NewString(),
		Items:                 []ordersevents.OrderLineItem{{ProductID: p.ID().String(), Quantity: 40}},
		RetriedByMembershipID: rig.actor.String(),
	}
	sub := subscribers.NewReserveStockSubscriber(rig.reserve, slog.New(slog.DiscardHandler))

	require.NoError(t, sub.HandleRetried(rig.ctx, evt))
	require.NoError(t, sub.HandleRetried(rig.ctx, evt), "a redelivery reserves nothing again")

	require.Equal(t, int64(40), rig.reserved(t, b))
}
