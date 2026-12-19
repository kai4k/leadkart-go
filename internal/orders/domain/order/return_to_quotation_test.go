package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
)

func receiptRef() order.TokenRef {
	return order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}
}

// tokenOrderAt is an order whose token is ref, driven to state (token_paid, or on from confirmed: packed, invoiced, the
// dispatch states, complete, or cancelled once confirmed), confirmed under reservation request reserve with 30-day terms
// and a credit override.
func tokenOrderAt(t *testing.T, state order.State, ref order.TokenRef, reserve string) *order.Order {
	t.Helper()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, o.RecordToken(ref, actor, at))
	if state != order.StateTokenPaid {
		require.NoError(t, o.SnapshotCreditTerms(30))
		require.NoError(t, o.RecordCreditOverride(actor, "known customer", at))
		require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: at, ReservationRequestID: reserve}))
	}
	past := map[order.State]int{order.StateInvoiced: 1, order.StateDispatching: 2, order.StateDispatched: 3, order.StateDelivered: 4, order.StateComplete: 5}
	if state == order.StatePacked || past[state] > 0 {
		require.NoError(t, ordertest.Pack(o, actor, at))
	}
	if past[state] >= 1 {
		require.NoError(t, o.AttachInvoice(ids.NewV7().String(), actor, at))
	}
	if past[state] >= 2 {
		require.NoError(t, o.StartDispatch(actor, at))
	}
	if past[state] >= 3 {
		require.NoError(t, o.ConfirmDispatch(ids.NewV7().String(), actor, at))
	}
	if past[state] >= 4 {
		require.NoError(t, o.MarkDelivered(actor, at))
	}
	if past[state] >= 5 {
		require.NoError(t, o.MarkComplete(actor, at))
	}
	if state == order.StateCancelled {
		require.NoError(t, o.Cancel("x", "", nil, actor, "", at))
	}
	_ = o.PullEvents()
	return o
}

// Apply credit plan 2 T8: an order goes back to quotation only on the token that paid it. A token_paid order goes back
// with nothing to release; a confirmed or packed order holds stock, so it records the release it asks Inventory for and
// says so in one event; an invoiced order, or another token, is left alone. The first confirm's facts go with it (F19).
func TestOrder_ReturnToQuotation(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)
	for _, tc := range []struct {
		name    string
		state   order.State
		ref     func(held order.TokenRef) order.TokenRef
		moved   bool
		release bool
	}{
		{name: "token_paid goes back with no release", state: order.StateTokenPaid, ref: same, moved: true},
		{name: "confirmed releases its stock", state: order.StateConfirmed, ref: same, moved: true, release: true},
		{name: "packed releases its stock", state: order.StatePacked, ref: same, moved: true, release: true},
		{name: "another token is left alone", state: order.StatePacked, ref: func(order.TokenRef) order.TokenRef { return receiptRef() }},
		{name: "an invoiced order is left alone", state: order.StateInvoiced, ref: same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held, reserve, releaseID := receiptRef(), ids.NewV7().String(), ids.NewV7().String()
			o := tokenOrderAt(t, tc.state, held, reserve)

			moved, err := o.ReturnToQuotation(tc.ref(held), releaseID, actor, at)
			require.NoError(t, err)
			require.Equal(t, tc.moved, moved)
			if !tc.moved {
				require.Equal(t, tc.state, o.State())
				got, has := o.TokenRef()
				require.True(t, has)
				require.Equal(t, held, got)
				require.Empty(t, o.PullEvents())
				return
			}
			require.Equal(t, order.StateQuotationApproved, o.State())
			_, has := o.TokenRef()
			require.False(t, has, "the token ref is cleared")
			pending, since := o.StockReleasePending()
			evs := o.PullEvents()
			require.Len(t, evs, 1, "one event per fact")
			if !tc.release {
				require.Empty(t, pending, "a token_paid order holds no stock")
				require.Nil(t, since)
				require.IsType(t, order.AdvancedEvent{}, evs[0])
				return
			}
			require.Equal(t, releaseID, pending)
			require.Equal(t, at, *since)
			require.Equal(t, order.ReopenedEvent{
				OrderID: o.ID(), TenantID: o.TenantID(), PriorState: tc.state, ReservationRequestID: reserve, ReleaseRequestID: releaseID,
				Reason: order.ReopenReasonTokenWithdrawn, ReopenedAt: at, ReopenedByMembership: actor,
			}, evs[0])
			// F19: a reconfirm re-runs every first-confirm fact.
			require.Nil(t, o.ConfirmedAt())
			require.Nil(t, o.PackedAt())
			require.Nil(t, o.CreditTermsDays())
			by, reason, overrideAt := o.CreditOverride()
			require.Empty(t, by)
			require.Empty(t, reason)
			require.Nil(t, overrideAt)
			require.Empty(t, o.ReservationRequestID(), "the reservation went with the stock")
		})
	}

	t.Run("a packed order reconfirmed after the release snapshots its terms again", func(t *testing.T) {
		t.Parallel()
		held, releaseID := receiptRef(), ids.NewV7().String()
		o := tokenOrderAt(t, order.StatePacked, held, ids.NewV7().String())
		moved, err := o.ReturnToQuotation(held, releaseID, actor, at)
		require.NoError(t, err)
		require.True(t, moved)
		require.True(t, o.StockReleased(releaseID))
		require.NoError(t, o.RecordToken(receiptRef(), actor, at))
		require.NoError(t, o.SnapshotCreditTerms(45))
		again := ids.NewV7().String()
		later := at.Add(time.Hour)
		require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: later, ReservationRequestID: again}))
		require.Equal(t, 45, *o.CreditTermsDays(), "the new terms, not the first confirm's")
		require.Equal(t, later, *o.ConfirmedAt())
		require.Equal(t, again, o.ReservationRequestID())
	})

	t.Run("a release request id is required when stock is held", func(t *testing.T) {
		t.Parallel()
		held := receiptRef()
		o := tokenOrderAt(t, order.StateConfirmed, held, ids.NewV7().String())
		_, err := o.ReturnToQuotation(held, "", actor, at)
		require.ErrorIs(t, err, order.ErrInvalid)
		require.Equal(t, order.StateConfirmed, o.State())
	})
}

func same(held order.TokenRef) order.TokenRef { return held }

// A confirm waits for the stock of the last reopen to be released: only the matching reply clears the wait; a stale reply
// (of an earlier reopen) changes nothing.
func TestOrder_ConfirmWaitsForItsStockRelease(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)
	held, releaseID := receiptRef(), ids.NewV7().String()
	o := tokenOrderAt(t, order.StateConfirmed, held, ids.NewV7().String())
	_, err := o.ReturnToQuotation(held, releaseID, actor, at)
	require.NoError(t, err)
	require.NoError(t, o.RecordToken(receiptRef(), actor, at))

	require.ErrorIs(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: at, ReservationRequestID: ids.NewV7().String()}), order.ErrStockReleasePending)
	require.Equal(t, order.StateTokenPaid, o.State())
	require.False(t, o.StockReleased(ids.NewV7().String()), "a stale reply")
	require.ErrorIs(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: at, ReservationRequestID: ids.NewV7().String()}), order.ErrStockReleasePending)
	require.True(t, o.StockReleased(releaseID))
	require.False(t, o.StockReleased(releaseID), "a redelivered reply changes nothing")
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: at, ReservationRequestID: ids.NewV7().String()}))
}

// A live order past its token (confirmed, packed, invoiced, dispatching, dispatched, delivered) keeps going without its
// token when the person keeps it: only the ref goes (M1: an order that went on while the choice travelled did what the
// person chose). A token_paid order goes back instead, a complete one is kept (applied), and a cancelled one is not.
func TestOrder_KeepWithoutToken(t *testing.T) {
	t.Parallel()
	for _, state := range []order.State{order.StateConfirmed, order.StatePacked, order.StateInvoiced, order.StateDispatching, order.StateDispatched,
		order.StateDelivered, order.StateComplete} {
		held := receiptRef()
		o := tokenOrderAt(t, state, held, ids.NewV7().String())
		require.False(t, o.KeepWithoutToken(receiptRef()), "another token")
		require.True(t, o.KeepWithoutToken(held), state)
		_, has := o.TokenRef()
		require.False(t, has)
		require.Equal(t, state, o.State())
		require.Empty(t, o.PullEvents())
		require.False(t, o.KeepWithoutToken(held), "already kept")
	}
	held := receiptRef()
	paid := tokenOrderAt(t, order.StateTokenPaid, held, "")
	require.False(t, paid.KeepWithoutToken(held), "a token_paid order goes back instead")
	for _, state := range []order.State{order.StateCancelled} {
		over := tokenOrderAt(t, state, held, ids.NewV7().String())
		require.False(t, over.KeepWithoutToken(held), state)
		_, has := over.TokenRef()
		require.True(t, has, "%s keeps its ref: the step clears it", state)
	}
}

// The reservation request is the first confirm's: a confirm again (idempotent) keeps it.
func TestOrder_ConfirmKeepsItsReservationRequest(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	first := ids.NewV7().String()
	o := tokenOrderAt(t, order.StateConfirmed, receiptRef(), first)
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: fixedNow(), ReservationRequestID: ids.NewV7().String()}))
	require.Equal(t, first, o.ReservationRequestID())

	fresh, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, fresh.RecordToken(receiptRef(), actor, fixedNow()))
	require.ErrorIs(t, fresh.Confirm(order.ConfirmInput{Actor: actor, Now: fixedNow(), ReservationRequestID: ""}), order.ErrInvalid, "a confirm names its reservation")
}

// Try again of a stalled stock release (ADR 0086 §5): the order asks Inventory again under the release the return kept,
// with the facts of the first ask (what the order was, what it had reserved, when and by whom it went back), and restarts
// its stall clock. An order that waits for nothing has nothing to send.
func TestOrder_ResendStockRelease(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)
	held, reserve, releaseID := receiptRef(), ids.NewV7().String(), ids.NewV7().String()
	o := tokenOrderAt(t, order.StatePacked, held, reserve)
	_, err := o.ReturnToQuotation(held, releaseID, actor, at)
	require.NoError(t, err)
	first := o.PullEvents()
	require.Len(t, first, 1)

	later := at.Add(time.Hour)
	require.NoError(t, o.ResendStockRelease(later))
	pending, since := o.StockReleasePending()
	require.Equal(t, releaseID, pending, "the same release")
	require.Equal(t, later, *since, "the stall clock restarts")
	require.Equal(t, first, o.PullEvents(), "the same request, as the first ask made it")

	require.True(t, o.StockReleased(releaseID))
	require.ErrorIs(t, o.ResendStockRelease(later), order.ErrNoStockReleasePending)

	token := tokenOrderAt(t, order.StateTokenPaid, receiptRef(), "")
	require.ErrorIs(t, token.ResendStockRelease(later), order.ErrNoStockReleasePending)
}
