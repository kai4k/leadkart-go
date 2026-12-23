package subscribers

import (
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// The zero handlers carry no repositories: every case here must be decided before
// a handler touches storage, so a call that got further would panic. The handlers'
// own release and replay behaviour is covered by the command package's tests.
func newReleaseSubscriber() *ReleaseStockSubscriber {
	return NewReleaseStockSubscriber(command.ReleaseOrderStockHandler{}, command.ReleaseReopenedOrderStockHandler{}, slog.New(slog.DiscardHandler))
}

func TestReleaseStock_HandleRefusesACancelWithoutAnOrderID(t *testing.T) {
	t.Parallel()
	err := newReleaseSubscriber().Handle(t.Context(), &ordersevents.OrderCancelledV1{TenantIDClaim: uuid.New()})
	require.ErrorIs(t, err, batch.ErrInvalid)
}

func TestReleaseStock_HandleReopenedMalformedIDsAreNonRetryable(t *testing.T) {
	t.Parallel()
	good := uuid.NewString()
	for name, evt := range map[string]*ordersevents.OrderReopenedV1{
		"order id":       {OrderID: "nope", ReleaseRequestID: good},
		"release id":     {OrderID: good, ReleaseRequestID: "nope"},
		"release empty":  {OrderID: good},
		"reservation id": {OrderID: good, ReleaseRequestID: good, ReservationRequestID: "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			evt.TenantIDClaim = uuid.New()
			err := newReleaseSubscriber().HandleReopened(t.Context(), evt)
			require.Error(t, err)
			require.True(t, messaging.IsNonRetryable(err), "a malformed event never succeeds on redelivery")
		})
	}
}

func TestReleaseStock_HandleReopenedAcceptsAnEmptyReservationIDAndAsksForAnOrderID(t *testing.T) {
	t.Parallel()
	// An empty reservation id is valid (no reserve to void): it reaches the handler,
	// which refuses the nil order id before any storage call, and that is not NonRetryable-by-parse.
	err := newReleaseSubscriber().HandleReopened(t.Context(), &ordersevents.OrderReopenedV1{
		TenantIDClaim: uuid.New(), OrderID: uuid.Nil.String(), ReleaseRequestID: uuid.NewString(),
	})
	require.ErrorIs(t, err, batch.ErrInvalid)
	require.False(t, messaging.IsNonRetryable(err))
}
