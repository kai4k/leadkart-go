package subscribers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func newOutcome(repo *consignmentnotetest.FakeRepository) *subscribers.DispatchOutcomeSubscriber {
	return subscribers.NewDispatchOutcomeSubscriber(command.NewCompleteDispatchHandler(repo, fixedNow), command.NewFailDispatchHandler(repo, fixedNow))
}

// dispatchingNote is a note with an attempt running.
func dispatchingNote(t *testing.T, repo *consignmentnotetest.FakeRepository) (*consignmentnote.ConsignmentNote, uuid.UUID) {
	t.Helper()
	cn := seedPendingNote(t, repo, tenant.ID(ids.NewV7().String()), consignmentnote.OrderID(ids.NewV7().String()))
	attempt := uuid.New()
	require.NoError(t, cn.RequestDispatch(attempt.String(), "BDX-1", membership.ID(ids.NewV7().String()), fixedNow()))
	cn.PullEvents()
	return cn, attempt
}

func dispatchedEvent(cn *consignmentnote.ConsignmentNote, attempt uuid.UUID) *ordersevents.OrderDispatchedV1 {
	return &ordersevents.OrderDispatchedV1{
		OrderID: uuid.MustParse(cn.OrderID().String()), ConsignmentNoteID: uuid.MustParse(cn.ID().String()), AttemptID: attempt,
		TenantIDClaim: uuid.MustParse(cn.TenantID().String()),
	}
}

func refusedEvent(cn *consignmentnote.ConsignmentNote, attempt uuid.UUID, reason string) *ordersevents.OrderDispatchRefusedV1 {
	return &ordersevents.OrderDispatchRefusedV1{
		OrderID: uuid.MustParse(cn.OrderID().String()), ConsignmentNoteID: uuid.MustParse(cn.ID().String()), AttemptID: attempt,
		Reason: reason, TenantIDClaim: uuid.MustParse(cn.TenantID().String()),
	}
}

func TestOrderDispatched_CompletesTheNoteOnce(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	cn, attempt := dispatchingNote(t, repo)
	s := newOutcome(repo)

	require.NoError(t, s.HandleDispatched(t.Context(), dispatchedEvent(cn, attempt)))
	require.NoError(t, s.HandleDispatched(t.Context(), dispatchedEvent(cn, attempt)), "a redelivery acks")

	require.Equal(t, consignmentnote.StatusDispatched, repo.Store[cn.ID()].Status())
	require.Len(t, repo.DrainedEvents, 1)
}

func TestOrderDispatched_AnOlderAttemptChangesNothing(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	cn, _ := dispatchingNote(t, repo)
	require.NoError(t, newOutcome(repo).HandleDispatched(t.Context(), dispatchedEvent(cn, uuid.New())))
	require.Equal(t, consignmentnote.StatusDispatching, repo.Store[cn.ID()].Status())
}

func TestOrderDispatchRefused_FailsTheNoteWithTheReason(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	cn, attempt := dispatchingNote(t, repo)

	require.NoError(t, newOutcome(repo).HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_stock_expired")))

	got := repo.Store[cn.ID()]
	require.Equal(t, consignmentnote.StatusDispatchFailed, got.Status())
	require.Equal(t, consignmentnote.FailureOrderStockExpired, got.DispatchFailureCode())
}

func TestOrderDispatchRefused_AReasonOutsideTheClosedListGoesStraightToTheDeadLetter(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	cn, attempt := dispatchingNote(t, repo)

	err := newOutcome(repo).HandleRefused(t.Context(), refusedEvent(cn, attempt, "made_up"))

	require.Error(t, err)
	require.True(t, messaging.IsNonRetryable(err), "no retry can change an unknown code")
	require.Equal(t, consignmentnote.StatusDispatching, repo.Store[cn.ID()].Status())
}

func TestDispatchOutcomeHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.DispatchOutcomeHandlers(newOutcome(consignmentnotetest.NewFakeRepository()))
	require.ElementsMatch(t,
		[]string{subscribers.HandlerOrderDispatched, subscribers.HandlerOrderDispatchRefused},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Empty(t, subscribers.DispatchOutcomeHandlers(nil))
}
