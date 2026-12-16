package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

func chequeRef() order.TokenRef {
	return order.TokenRef{Kind: order.TokenChequePayment, ID: ids.NewV7().String()}
}

// An order takes one token, named by its ref: the same ref again changes nothing and records nothing, another ref is
// refused, and an order that is not waiting for its token says why.
func TestOrder_RecordTokenIsIdempotentOnItsRef(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)

	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	_ = o.PullEvents()
	_, has := o.TokenRef()
	require.False(t, has, "a new order has no token")

	ref := chequeRef()
	require.NoError(t, o.RecordToken(ref, actor, at))
	require.Equal(t, order.StateTokenPaid, o.State())
	got, has := o.TokenRef()
	require.True(t, has)
	require.Equal(t, ref, got)
	require.Len(t, o.PullEvents(), 1, "the token moves the order once")

	require.NoError(t, o.RecordToken(ref, actor, at.Add(time.Minute)), "the same ref again")
	require.Empty(t, o.PullEvents(), "a redelivered token records nothing")

	require.ErrorIs(t, o.RecordToken(chequeRef(), actor, at), order.ErrTokenAlreadyRecorded, "another ref")
	require.ErrorIs(t, o.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: ref.ID}, actor, at), order.ErrTokenAlreadyRecorded,
		"the same id of another kind is another ref")

	// a token taken by hand (the retiring route) carries no ref: a ref is another token
	byHand, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, byHand.RecordTokenPayment(actor, at))
	require.ErrorIs(t, byHand.RecordToken(ref, actor, at), order.ErrTokenAlreadyRecorded)

	cancelled, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, cancelled.Cancel("customer withdrew", "", nil, actor, "", at))
	require.ErrorIs(t, cancelled.RecordToken(ref, actor, at), order.ErrCancelled)

	confirmed, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, confirmed.RecordTokenPayment(actor, at))
	require.NoError(t, confirmed.Confirm(actor, at, ids.NewV7().String()))
	require.ErrorIs(t, confirmed.RecordToken(ref, actor, at), order.ErrNotAwaitingToken)

	fresh, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.ErrorIs(t, fresh.RecordToken(order.TokenRef{Kind: "card", ID: ref.ID}, actor, at), order.ErrInvalid, "an unknown kind")
	require.ErrorIs(t, fresh.RecordToken(order.TokenRef{Kind: order.TokenChequePayment}, actor, at), order.ErrInvalid, "no id")
	require.Equal(t, order.StateQuotationApproved, fresh.State(), "a refused token changes nothing")
}

// A token is reopened only by the ref that paid it: any other ref, or an order that moved on, is left alone.
func TestOrder_ReopenTokenOnlyForItsRef(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)

	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	ref := chequeRef()
	require.NoError(t, o.RecordToken(ref, actor, at))
	_ = o.PullEvents()

	changed, err := o.ReopenToken(chequeRef(), actor, at)
	require.NoError(t, err)
	require.False(t, changed, "another ref")
	require.Equal(t, order.StateTokenPaid, o.State(), "the state is kept")
	require.Empty(t, o.PullEvents())

	changed, err = o.ReopenToken(ref, actor, at)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, order.StateQuotationApproved, o.State())
	_, has := o.TokenRef()
	require.False(t, has, "the ref is cleared with the token")
	require.Len(t, o.PullEvents(), 1)

	changed, err = o.ReopenToken(ref, actor, at)
	require.NoError(t, err)
	require.False(t, changed, "a second return changes nothing")

	// the order took the token again and moved on: a late return of its ref leaves it where it is
	require.NoError(t, o.RecordToken(ref, actor, at))
	require.NoError(t, o.Confirm(actor, at, ids.NewV7().String()))
	changed, err = o.ReopenToken(ref, actor, at)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, order.StateConfirmed, o.State())

	// a hand token has no ref: no ref reopens it
	byHand, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, byHand.RecordTokenPayment(actor, at))
	changed, err = byHand.ReopenToken(ref, actor, at)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, order.StateTokenPaid, byHand.State())
}

// When the money that paid the token is returned but other live money of the order can pay it, the token moves to that
// money: the order stays token_paid, the ref changes, and one event says so. Only the ref that paid it moves it.
func TestOrder_MoveTokenOnlyFromItsRef(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	at := fixedNow().Add(time.Hour)

	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	from, to := chequeRef(), chequeRef()

	moved, err := o.MoveToken(from, to, actor, at)
	require.NoError(t, err)
	require.False(t, moved, "an order with no token has none to move")

	require.NoError(t, o.RecordToken(from, actor, at))
	_ = o.PullEvents()

	moved, err = o.MoveToken(chequeRef(), to, actor, at)
	require.NoError(t, err)
	require.False(t, moved, "another ref moves nothing")

	_, err = o.MoveToken(from, order.TokenRef{Kind: order.TokenChequePayment}, actor, at)
	require.ErrorIs(t, err, order.ErrInvalid, "a token moves to named money")
	_, err = o.MoveToken(from, from, actor, at)
	require.ErrorIs(t, err, order.ErrInvalid, "a token moves to other money")

	moved, err = o.MoveToken(from, to, actor, at)
	require.NoError(t, err)
	require.True(t, moved)
	require.Equal(t, order.StateTokenPaid, o.State(), "the order keeps its token")
	got, _ := o.TokenRef()
	require.Equal(t, to, got)
	evs := o.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(order.TokenMovedEvent)
	require.True(t, ok)
	require.Equal(t, from, ev.Prior)
	require.Equal(t, to, ev.Token)
	require.Equal(t, actor, ev.MovedByMembership)

	moved, err = o.MoveToken(from, chequeRef(), actor, at)
	require.NoError(t, err)
	require.False(t, moved, "a redelivered move finds the ref already moved")
}
