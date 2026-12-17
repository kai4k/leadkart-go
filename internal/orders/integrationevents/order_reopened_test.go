package integrationevents_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// Apply credit plan 2 T8: an order sent back to quotation is orders.order_reopened.v1, carrying the release Inventory
// answers and the reservation it voids, and the prior state Dispatch withdraws a packed order's note on.
func TestFromDomainEvent_Reopened(t *testing.T) {
	t.Parallel()
	tid, oid, by, reserve, release := uuid.New(), newUUID(), newUUID(), newUUID(), newUUID()
	ev, err := integrationevents.FromDomainEvent(order.ReopenedEvent{
		OrderID: order.ID(oid), TenantID: tenant.ID(tid.String()), PriorState: order.StatePacked, ReservationRequestID: reserve,
		ReleaseRequestID: release, Reason: order.ReopenReasonTokenWithdrawn, ReopenedAt: creditAt, ReopenedByMembership: membership.ID(by),
	})
	require.NoError(t, err)
	require.Equal(t, integrationevents.OrderReopenedV1{
		TenantIDClaim: tid, OrderID: oid, ReservationRequestID: reserve, ReleaseRequestID: release, PriorState: "packed",
		Reason: "token_withdrawn", ByMembershipID: by, ReopenedAtUTC: creditAt,
	}, ev)
	require.Equal(t, "orders.order_reopened.v1", ev.Topic())
	require.Equal(t, creditAt, ev.OccurredAt())

	_, err = integrationevents.FromDomainEvent(order.ReopenedEvent{OrderID: "not-a-uuid", TenantID: tenant.ID(tid.String())})
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID)
}

// The confirm's reservation request is optional on the released orders.order_confirmed.v1 (ADR 0082).
func TestOrderConfirmed_ReservationRequestIDIsOptional(t *testing.T) {
	t.Parallel()
	require.NotContains(t, wireKeys(t, integrationevents.OrderConfirmedV1{}), "reservation_request_id")
	id := newUUID()
	require.Equal(t, id, wireKeys(t, integrationevents.OrderConfirmedV1{ReservationRequestID: id})["reservation_request_id"])
}
