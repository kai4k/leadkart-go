package subscribers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func buildCancelHandler(t *testing.T) (*subscribers.OrderCancelledSubscriber, *consignmentnotetest.FakeRepository) {
	t.Helper()
	repo := consignmentnotetest.NewFakeRepository()
	return buildCancelHandlerOn(t, repo, consignmentnotetest.NewFakeCancellationRepository()), repo
}

func buildCancelHandlerOn(
	t *testing.T, repo *consignmentnotetest.FakeRepository, cancellations *consignmentnotetest.FakeCancellationRepository,
) *subscribers.OrderCancelledSubscriber {
	t.Helper()
	return subscribers.NewOrderCancelledSubscriber(
		command.NewCancelForOrderHandler(fakeUoW{}, repo, &consignmentnotetest.FakeOrderNotesLocker{}, cancellations, fixedNow),
		silentLog(),
	)
}

func seedPendingNote(t *testing.T, repo *consignmentnotetest.FakeRepository, tenantID tenant.ID, orderID consignmentnote.OrderID) *consignmentnote.ConsignmentNote {
	t.Helper()
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID:                    consignmentnote.ID(ids.NewV7().String()),
		TenantID:              tenantID,
		OrderID:               orderID,
		CustomerLeadID:        consignmentnote.LeadID(ids.NewV7().String()),
		CarrierName:           "BlueDart",
		BoxCount:              1,
		WeightGrams:           500,
		CreatedByMembershipID: membership.ID(ids.NewV7().String()),
		Now:                   fixedNow(),
	})
	require.NoError(t, err)
	cn.PullEvents()
	require.NoError(t, repo.Add(t.Context(), cn))
	return cn
}

func cancelledEvent(tenantID, orderID, priorState string) *ordersevents.OrderCancelledV1 {
	return &ordersevents.OrderCancelledV1{
		OrderID:               orderID,
		TenantIDClaim:         uuid.MustParse(tenantID),
		PriorState:            priorState,
		Reason:                "customer withdrew",
		CancelledAtUTC:        fixedNow(),
		CancelledByMembership: ids.NewV7().String(),
	}
}

// TestOrderCancelled_FailsConsignment: order cancelled at `packed` with the
// consignment slot already minted → the note flips to failed with the
// cancellation reason; replay is a self-idempotent ack.
func TestOrderCancelled_FailsConsignment(t *testing.T) {
	t.Parallel()
	h, repo := buildCancelHandler(t)
	tenantID := tenant.ID(ids.NewV7().String())
	orderID := consignmentnote.OrderID(ids.NewV7().String())
	cn := seedPendingNote(t, repo, tenantID, orderID)
	evt := cancelledEvent(tenantID.String(), orderID.String(), "packed")

	require.NoError(t, h.Handle(t.Context(), evt))
	got := repo.Store[cn.ID()]
	require.Equal(t, consignmentnote.StatusFailed, got.Status())
	require.Equal(t, "order cancelled: customer withdrew", got.FailureReason())

	require.NoError(t, h.Handle(t.Context(), evt), "replay must ack")
}

// TestOrderCancelled_PreConsignmentStatesAck: cancels before packing never
// have a consignment — the handler acks immediately instead of retrying for a
// slot that will never exist.
func TestOrderCancelled_PreConsignmentStatesAck(t *testing.T) {
	t.Parallel()
	h, _ := buildCancelHandler(t)
	for _, prior := range []string{"quotation_approved", "token_paid", "confirmed"} {
		evt := cancelledEvent(ids.NewV7().String(), ids.NewV7().String(), prior)
		require.NoError(t, h.Handle(t.Context(), evt), "prior=%s", prior)
	}
}

// TestOrderCancelled_SlotNotYetVisibleRetries: PriorState says a slot exists
// (packed) but the order_packed ingestor hasn't minted it yet → the handler
// errors so the broker redelivers until the slot is visible.
func TestOrderCancelled_SlotNotYetVisibleRetries(t *testing.T) {
	t.Parallel()
	h, _ := buildCancelHandler(t)
	evt := cancelledEvent(ids.NewV7().String(), ids.NewV7().String(), "packed")
	require.Error(t, h.Handle(t.Context(), evt))
}

// A note whose attempt is running fails with the cancelled order: the attempt's late success no longer applies.
func TestOrderCancelled_FailsADispatchingNote(t *testing.T) {
	t.Parallel()
	h, repo := buildCancelHandler(t)
	cn, attempt := dispatchingNote(t, repo)

	require.NoError(t, h.Handle(t.Context(), cancelledEvent(cn.TenantID().String(), cn.OrderID().String(), "invoiced")))

	require.Equal(t, consignmentnote.StatusFailed, repo.Store[cn.ID()].Status())
	require.False(t, repo.Store[cn.ID()].CompleteDispatch(attempt.String(), fixedNow()))
}

// Task 8 review minor 3: an order cancelled before its note exists, at a state with no note to wait for, is recorded in
// Dispatch's own schema (the order's note lock taken first), so a reopened order's first pack that reaches Dispatch
// after the cancel lands failed, as the cancel would have made it.
func TestOrderCancelled_WithNoNoteRecordsTheCancel(t *testing.T) {
	t.Parallel()
	repo, cancellations := consignmentnotetest.NewFakeRepository(), consignmentnotetest.NewFakeCancellationRepository()
	h := buildCancelHandlerOn(t, repo, cancellations)
	evt := cancelledEvent(ids.NewV7().String(), ids.NewV7().String(), "quotation_approved")
	require.NoError(t, h.Handle(t.Context(), evt))
	got, ok := cancellations.ByOrder[consignmentnote.OrderID(evt.OrderID)]
	require.True(t, ok)
	require.Equal(t, "customer withdrew", got.Reason)
	require.Equal(t, membership.ID(evt.CancelledByMembership), got.By)
	require.Equal(t, fixedNow(), got.At)
	require.NoError(t, h.Handle(t.Context(), evt), "a redelivery acks")
}
