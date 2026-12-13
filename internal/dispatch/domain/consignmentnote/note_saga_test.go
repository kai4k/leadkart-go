package consignmentnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// stall is the bound of the one stall rule, [messaging.SagaStalled], that the composition root hands the note.
const stall = messaging.SagaStallAfter

func newActor() membership.ID { return membership.ID(ids.NewV7().String()) }
func newAttempt() string      { return ids.NewV7().String() }

func pendingNote(t *testing.T) *consignmentnote.ConsignmentNote {
	t.Helper()
	cn, err := consignmentnote.New(sampleNewInput(t))
	require.NoError(t, err)
	cn.PullEvents()
	return cn
}

// noteIn builds a note in the given status the only ways the code reaches it, returning the
// attempt id of the last attempt (empty for pending).
func noteIn(t *testing.T, status consignmentnote.Status) (*consignmentnote.ConsignmentNote, string) {
	t.Helper()
	cn := pendingNote(t)
	at := fixedNow().Add(time.Hour)
	attempt := newAttempt()
	switch status {
	case consignmentnote.StatusPending:
		return cn, ""
	case consignmentnote.StatusFailed:
		require.NoError(t, cn.MarkFailed("carrier lost it", newActor(), at))
		cn.PullEvents()
		return cn, ""
	}
	require.NoError(t, cn.RequestDispatch(attempt, "BDX-1", newActor(), at))
	switch status {
	case consignmentnote.StatusDispatching:
	case consignmentnote.StatusDispatchFailed:
		_, err := cn.FailDispatch(attempt, consignmentnote.FailureOrderNotInvoiced, at)
		require.NoError(t, err)
	case consignmentnote.StatusDispatched, consignmentnote.StatusInTransit, consignmentnote.StatusDelivered:
		require.True(t, cn.CompleteDispatch(attempt, at))
		if status != consignmentnote.StatusDispatched {
			require.NoError(t, cn.MarkInTransit(newActor(), at))
		}
		if status == consignmentnote.StatusDelivered {
			require.NoError(t, cn.MarkDelivered(newActor(), at))
		}
	default:
		t.Fatalf("noteIn: no route to %s", status)
	}
	cn.PullEvents()
	return cn, attempt
}

func TestNote_RequestDispatch(t *testing.T) {
	t.Parallel()
	actor, attempt, at := newActor(), newAttempt(), fixedNow().Add(time.Hour)

	cn := pendingNote(t)
	require.NoError(t, cn.RequestDispatch(attempt, "  BDX-9 ", actor, at))

	require.Equal(t, consignmentnote.StatusDispatching, cn.Status())
	require.Equal(t, "BDX-9", cn.DocketNumber())
	require.Equal(t, attempt, cn.DispatchAttemptID())
	require.Equal(t, actor, cn.DispatchRequestedBy())
	require.Equal(t, &at, cn.DispatchRequestedAt())
	require.Nil(t, cn.DispatchedAt(), "the goods have not left yet")
	evs := cn.PullEvents()
	require.Len(t, evs, 1)
	req, ok := evs[0].(consignmentnote.DispatchRequestedEvent)
	require.True(t, ok, "%T", evs[0])
	require.Equal(t, attempt, req.AttemptID)
	require.Equal(t, "BDX-9", req.DocketNumber)
	require.Equal(t, actor, req.RequestedBy)
	require.Equal(t, cn.OrderID(), req.OrderID)
}

func TestNote_RequestDispatch_Refusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  consignmentnote.Status
		docket  string
		attempt string
		want    error
	}{
		{"no docket", consignmentnote.StatusPending, " ", newAttempt(), consignmentnote.ErrInvalid},
		{"attempt not a uuid", consignmentnote.StatusPending, "D1", "attempt-1", consignmentnote.ErrInvalid},
		{"in transit", consignmentnote.StatusInTransit, "D1", newAttempt(), consignmentnote.ErrInvalidTransition},
		{"delivered", consignmentnote.StatusDelivered, "D1", newAttempt(), consignmentnote.ErrInvalidTransition},
		{"failed", consignmentnote.StatusFailed, "D1", newAttempt(), consignmentnote.ErrInvalidTransition},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cn, _ := noteIn(t, tc.status)
			prior := cn.Status()
			require.ErrorIs(t, cn.RequestDispatch(tc.attempt, tc.docket, newActor(), fixedNow().Add(2*time.Hour)), tc.want)
			require.Equal(t, prior, cn.Status())
			require.Empty(t, cn.PullEvents())
		})
	}
}

func TestNote_RequestDispatch_AnAlreadyDispatchedNoteWithTheSameDocketIsANoOp(t *testing.T) {
	t.Parallel()
	cn, _ := noteIn(t, consignmentnote.StatusDispatched)
	require.NoError(t, cn.RequestDispatch(newAttempt(), "BDX-1", newActor(), fixedNow().Add(2*time.Hour)))
	require.Empty(t, cn.PullEvents())
	require.ErrorIs(t, cn.RequestDispatch(newAttempt(), "BDX-2", newActor(), fixedNow().Add(2*time.Hour)), consignmentnote.ErrInvalid)
}

func TestNote_ARequestDuringDispatchingWithAnotherDocketIsRefused(t *testing.T) {
	t.Parallel()
	cn, attempt := noteIn(t, consignmentnote.StatusDispatching)

	// the same docket starts nothing: no second attempt, no event, the first attempt stays
	require.NoError(t, cn.RequestDispatch(newAttempt(), "BDX-1", newActor(), fixedNow().Add(2*time.Hour)))
	require.Equal(t, attempt, cn.DispatchAttemptID())
	require.Empty(t, cn.PullEvents())

	// another docket is refused
	err := cn.RequestDispatch(newAttempt(), "BDX-OTHER", newActor(), fixedNow().Add(2*time.Hour))
	require.ErrorIs(t, err, consignmentnote.ErrDispatchInProgress)
	require.Equal(t, "BDX-1", cn.DocketNumber())
	require.Equal(t, attempt, cn.DispatchAttemptID())
	require.Empty(t, cn.PullEvents())
}

func TestNote_CompleteDispatch(t *testing.T) {
	t.Parallel()
	cn, attempt := noteIn(t, consignmentnote.StatusDispatching)
	requester := cn.DispatchRequestedBy()
	at := fixedNow().Add(2 * time.Hour)

	require.True(t, cn.CompleteDispatch(attempt, at))

	require.Equal(t, consignmentnote.StatusDispatched, cn.Status())
	require.Equal(t, &at, cn.DispatchedAt())
	evs := cn.PullEvents()
	require.Len(t, evs, 1)
	sce, ok := evs[0].(consignmentnote.StatusChangedEvent)
	require.True(t, ok, "%T", evs[0])
	require.Equal(t, consignmentnote.StatusDispatching, sce.PriorStatus)
	require.Equal(t, consignmentnote.StatusDispatched, sce.NewStatus)
	require.Equal(t, requester, sce.TransitionedByMembership, "the requester is the actor of the outcome")

	require.False(t, cn.CompleteDispatch(attempt, at.Add(time.Minute)), "a repeated answer changes nothing")
	require.Empty(t, cn.PullEvents())
}

func TestNote_CompleteAndFailIgnoreAnotherAttempt(t *testing.T) {
	t.Parallel()
	for _, status := range []consignmentnote.Status{
		consignmentnote.StatusDispatching, consignmentnote.StatusDispatchFailed, consignmentnote.StatusDispatched, consignmentnote.StatusPending,
	} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			cn, attempt := noteIn(t, status)
			stale := newAttempt()
			require.NotEqual(t, attempt, stale)
			at := fixedNow().Add(2 * time.Hour)

			require.False(t, cn.CompleteDispatch(stale, at))
			changed, err := cn.FailDispatch(stale, consignmentnote.FailureOrderStockExpired, at)
			require.NoError(t, err)
			require.False(t, changed)

			require.Equal(t, status, cn.Status())
			require.Empty(t, cn.PullEvents())
		})
	}
}

func TestNote_AnAnswerForTheRightAttemptOnAnotherStateIsANoOp(t *testing.T) {
	t.Parallel()
	// a late answer of the attempt that already settled changes nothing
	failed, failedAttempt := noteIn(t, consignmentnote.StatusDispatchFailed)
	require.False(t, failed.CompleteDispatch(failedAttempt, fixedNow().Add(3*time.Hour)))
	require.Equal(t, consignmentnote.StatusDispatchFailed, failed.Status())

	done, doneAttempt := noteIn(t, consignmentnote.StatusDispatched)
	changed, err := done.FailDispatch(doneAttempt, consignmentnote.FailureOrderStockNotHeld, fixedNow().Add(3*time.Hour))
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, consignmentnote.StatusDispatched, done.Status())
}

func TestNote_FailDispatch(t *testing.T) {
	t.Parallel()
	cn, attempt := noteIn(t, consignmentnote.StatusDispatching)
	at := fixedNow().Add(2 * time.Hour)

	changed, err := cn.FailDispatch(attempt, consignmentnote.FailureOrderStockMismatch, at)

	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, consignmentnote.StatusDispatchFailed, cn.Status())
	require.Equal(t, consignmentnote.FailureOrderStockMismatch, cn.DispatchFailureCode())
	require.Equal(t, &at, cn.DispatchFailedAt())
	require.Nil(t, cn.DispatchedAt())
	evs := cn.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(consignmentnote.DispatchFailedEvent)
	require.True(t, ok, "%T", evs[0])
	require.Equal(t, attempt, ev.AttemptID)
	require.Equal(t, consignmentnote.FailureOrderStockMismatch, ev.Code)

	changed, err = cn.FailDispatch(attempt, consignmentnote.FailureOrderStockMismatch, at.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, changed, "a repeated refusal changes nothing")
}

func TestNote_FailDispatch_TheCodeIsFromTheClosedList(t *testing.T) {
	t.Parallel()
	cn, attempt := noteIn(t, consignmentnote.StatusDispatching)
	_, err := cn.FailDispatch(attempt, consignmentnote.FailureCode("nope"), fixedNow().Add(2*time.Hour))
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	require.Equal(t, consignmentnote.StatusDispatching, cn.Status())

	for _, c := range []string{"order_not_invoiced", "order_not_dispatchable", "order_stock_mismatch", "order_stock_not_held", "order_stock_expired"} {
		got, err := consignmentnote.ParseFailureCode(c)
		require.NoError(t, err, c)
		require.Equal(t, c, got.String())
	}
	_, err = consignmentnote.ParseFailureCode("product_not_found")
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
}

func TestNote_DispatchFailedMayBeRequestedAgain(t *testing.T) {
	t.Parallel()
	cn, first := noteIn(t, consignmentnote.StatusDispatchFailed)
	second, at := newAttempt(), fixedNow().Add(3*time.Hour)

	require.NoError(t, cn.RequestDispatch(second, "BDX-NEW", newActor(), at))

	require.Equal(t, consignmentnote.StatusDispatching, cn.Status())
	require.Equal(t, second, cn.DispatchAttemptID())
	require.Equal(t, "BDX-NEW", cn.DocketNumber())
	require.Empty(t, cn.DispatchFailureCode(), "the new attempt starts without the old failure")
	require.Nil(t, cn.DispatchFailedAt())
	evs := cn.PullEvents()
	require.Len(t, evs, 1)
	require.IsType(t, consignmentnote.DispatchRequestedEvent{}, evs[0])

	// the first attempt's late answers no longer apply
	require.False(t, cn.CompleteDispatch(first, at))
	changed, err := cn.FailDispatch(first, consignmentnote.FailureOrderNotInvoiced, at)
	require.NoError(t, err)
	require.False(t, changed)
	require.True(t, cn.CompleteDispatch(second, at))
}

func TestNote_NoPersonMovesADispatchingNote(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]func(*consignmentnote.ConsignmentNote) error{
		"in transit": func(cn *consignmentnote.ConsignmentNote) error {
			return cn.MarkInTransit(newActor(), fixedNow().Add(2*time.Hour))
		},
		"delivered": func(cn *consignmentnote.ConsignmentNote) error {
			return cn.MarkDelivered(newActor(), fixedNow().Add(2*time.Hour))
		},
		"failed": func(cn *consignmentnote.ConsignmentNote) error {
			return cn.MarkFailed("changed my mind", newActor(), fixedNow().Add(2*time.Hour))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cn, _ := noteIn(t, consignmentnote.StatusDispatching)
			require.ErrorIs(t, move(cn), consignmentnote.ErrDispatchInProgress)
			require.Equal(t, consignmentnote.StatusDispatching, cn.Status())
			require.Empty(t, cn.PullEvents())
		})
	}
}

// Every edge a person drives: the table names each (from, to) pair and whether the note moves.
func TestNote_PersonEdges(t *testing.T) {
	t.Parallel()
	person := map[string]func(*consignmentnote.ConsignmentNote) error{
		"in_transit": func(cn *consignmentnote.ConsignmentNote) error {
			return cn.MarkInTransit(newActor(), fixedNow().Add(2*time.Hour))
		},
		"delivered": func(cn *consignmentnote.ConsignmentNote) error {
			return cn.MarkDelivered(newActor(), fixedNow().Add(2*time.Hour))
		},
		"failed": func(cn *consignmentnote.ConsignmentNote) error {
			return cn.MarkFailed("lost", newActor(), fixedNow().Add(2*time.Hour))
		},
	}
	for _, tc := range []struct {
		from consignmentnote.Status
		to   string
		want error // nil: the edge exists
	}{
		{consignmentnote.StatusPending, "in_transit", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusPending, "delivered", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusPending, "failed", nil},
		{consignmentnote.StatusDispatchFailed, "in_transit", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusDispatchFailed, "delivered", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusDispatchFailed, "failed", nil},
		{consignmentnote.StatusDispatched, "in_transit", nil},
		{consignmentnote.StatusDispatched, "delivered", nil},
		{consignmentnote.StatusDispatched, "failed", nil},
		{consignmentnote.StatusInTransit, "in_transit", nil},
		{consignmentnote.StatusInTransit, "delivered", nil},
		{consignmentnote.StatusInTransit, "failed", nil},
		{consignmentnote.StatusDelivered, "in_transit", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusDelivered, "failed", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusFailed, "delivered", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusFailed, "in_transit", consignmentnote.ErrInvalidTransition},
	} {
		t.Run(string(tc.from)+"_to_"+tc.to, func(t *testing.T) {
			t.Parallel()
			cn, _ := noteIn(t, tc.from)
			err := person[tc.to](cn)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestNote_ResendOnlyWhenStalled(t *testing.T) {
	t.Parallel()
	cn, attempt := noteIn(t, consignmentnote.StatusDispatching)
	requestedAt := *cn.DispatchRequestedAt()

	// inside the stall bound: nothing is sent again
	soon := requestedAt.Add(stall - time.Second)
	require.False(t, cn.Stalled(soon, messaging.SagaStalled))
	require.False(t, cn.ResendDispatch(soon, messaging.SagaStalled))
	require.Empty(t, cn.PullEvents())

	// at the bound it is stalled: the one rule counts the bound in (>=), as every saga record does
	require.True(t, cn.Stalled(requestedAt.Add(stall), messaging.SagaStalled))

	// past it: the same attempt is sent again, and the clock restarts
	late := requestedAt.Add(stall + time.Second)
	require.True(t, cn.Stalled(late, messaging.SagaStalled))
	require.True(t, cn.ResendDispatch(late, messaging.SagaStalled))
	evs := cn.PullEvents()
	require.Len(t, evs, 1)
	req, ok := evs[0].(consignmentnote.DispatchRequestedEvent)
	require.True(t, ok, "%T", evs[0])
	require.Equal(t, attempt, req.AttemptID, "the same attempt, so the participants answer from their ledgers")
	require.Equal(t, attempt, cn.DispatchAttemptID())
	require.False(t, cn.Stalled(late, messaging.SagaStalled))
	require.False(t, cn.ResendDispatch(late, messaging.SagaStalled), "not twice in a row")
	require.Empty(t, cn.PullEvents())
}

func TestNote_OnlyADispatchingNoteIsStalledOrResent(t *testing.T) {
	t.Parallel()
	way := fixedNow().Add(24 * time.Hour)
	for _, status := range []consignmentnote.Status{
		consignmentnote.StatusPending, consignmentnote.StatusDispatchFailed, consignmentnote.StatusDispatched,
	} {
		cn, _ := noteIn(t, status)
		require.False(t, cn.Stalled(way, messaging.SagaStalled), status)
		require.False(t, cn.ResendDispatch(way, messaging.SagaStalled), status)
		require.Empty(t, cn.PullEvents())
	}
}

func TestNote_CancelForOrder(t *testing.T) {
	t.Parallel()
	actor := newActor()
	for _, status := range []consignmentnote.Status{
		consignmentnote.StatusPending, consignmentnote.StatusDispatching, consignmentnote.StatusDispatchFailed,
		consignmentnote.StatusDispatched, consignmentnote.StatusInTransit,
	} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			cn, attempt := noteIn(t, status)
			require.NoError(t, cn.CancelForOrder("customer left", actor, fixedNow().Add(2*time.Hour)))
			require.Equal(t, consignmentnote.StatusFailed, cn.Status())
			require.Equal(t, "order cancelled: customer left", cn.FailureReason())
			if attempt != "" {
				require.False(t, cn.CompleteDispatch(attempt, fixedNow().Add(3*time.Hour)), "a late success of the attempt no longer applies")
				require.Equal(t, consignmentnote.StatusFailed, cn.Status())
			}
		})
	}
	for _, status := range []consignmentnote.Status{consignmentnote.StatusDelivered} {
		cn, _ := noteIn(t, status)
		require.ErrorIs(t, cn.CancelForOrder("late", actor, fixedNow().Add(2*time.Hour)), consignmentnote.ErrInvalidTransition)
	}
	failed, _ := noteIn(t, consignmentnote.StatusFailed)
	require.NoError(t, failed.CancelForOrder("again", actor, fixedNow().Add(2*time.Hour)), "an already failed note stays failed")
}

func TestNote_TheWholeLifecycle(t *testing.T) {
	t.Parallel()
	cn := pendingNote(t)
	actor := newActor()
	require.NoError(t, sendOff(cn, "BDX-12345", actor, fixedNow().Add(time.Hour)))
	require.Equal(t, consignmentnote.StatusDispatched, cn.Status())
	require.Equal(t, "BDX-12345", cn.DocketNumber())
	cn.PullEvents()
	require.NoError(t, cn.MarkInTransit(actor, fixedNow().Add(2*time.Hour)))
	cn.PullEvents()
	require.NoError(t, cn.MarkDelivered(actor, fixedNow().Add(3*time.Hour)))
	evs := cn.PullEvents()
	require.Len(t, evs, 1)
	sce, ok := evs[0].(consignmentnote.StatusChangedEvent)
	require.True(t, ok)
	require.Equal(t, consignmentnote.StatusDelivered, sce.NewStatus)
}
