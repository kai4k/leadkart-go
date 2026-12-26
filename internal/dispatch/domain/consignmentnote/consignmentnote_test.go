package consignmentnote_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

// sendOff takes a pending note through a whole successful attempt: it is dispatched when it returns.
func sendOff(cn *consignmentnote.ConsignmentNote, docket string, actor memberid.ID, at time.Time) error {
	if err := cn.RequestDispatch(newAttempt(), docket, actor, at); err != nil {
		return err
	}
	if !cn.CompleteDispatch(cn.DispatchAttemptID(), at) {
		return errors.New("the attempt did not complete")
	}
	return nil
}

func fixedNow() time.Time { return time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC) }

func sampleNewInput(t *testing.T) consignmentnote.NewInput {
	t.Helper()
	eta := fixedNow().Add(48 * time.Hour)
	return consignmentnote.NewInput{
		ID:                    consignmentnote.ID(ids.NewV7().String()),
		TenantID:              tenancy.ID(ids.NewV7().String()),
		OrderID:               consignmentnote.OrderID(ids.NewV7().String()),
		CustomerLeadID:        consignmentnote.LeadID(ids.NewV7().String()),
		CarrierName:           "BlueDart",
		BoxCount:              3,
		WeightGrams:           7500,
		ExpectedDeliveryAt:    &eta,
		CreatedByMembershipID: memberid.ID(ids.NewV7().String()),
		Now:                   fixedNow(),
	}
}

func TestConsignmentNote_New_HappyPath(t *testing.T) {
	t.Parallel()
	cn, err := consignmentnote.New(sampleNewInput(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if cn.Status() != consignmentnote.StatusPending {
		t.Errorf("status=%s want pending", cn.Status())
	}
	if cn.DocketNumber() != "" {
		t.Errorf("docket=%q want empty on pending", cn.DocketNumber())
	}
	events := cn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events=%d want 1", len(events))
	}
	if _, ok := events[0].(consignmentnote.CreatedEvent); !ok {
		t.Errorf("event type=%T", events[0])
	}
}

func TestConsignmentNote_New_RejectsInvalid(t *testing.T) {
	t.Parallel()
	base := sampleNewInput(t)
	past := fixedNow().Add(-time.Hour)

	cases := []struct {
		name string
		mod  func(*consignmentnote.NewInput)
	}{
		{"zero id", func(in *consignmentnote.NewInput) { in.ID = "" }},
		{"zero tenant", func(in *consignmentnote.NewInput) { in.TenantID = "" }},
		{"zero order", func(in *consignmentnote.NewInput) { in.OrderID = "" }},
		{"zero customer lead", func(in *consignmentnote.NewInput) { in.CustomerLeadID = "" }},
		{"customer lead not a uuid", func(in *consignmentnote.NewInput) { in.CustomerLeadID = "lead-1" }},
		{"empty carrier", func(in *consignmentnote.NewInput) { in.CarrierName = "  " }},
		{"zero box count", func(in *consignmentnote.NewInput) { in.BoxCount = 0 }},
		{"negative box count", func(in *consignmentnote.NewInput) { in.BoxCount = -1 }},
		{"zero weight", func(in *consignmentnote.NewInput) { in.WeightGrams = 0 }},
		{"negative weight", func(in *consignmentnote.NewInput) { in.WeightGrams = -1 }},
		{"zero creator", func(in *consignmentnote.NewInput) { in.CreatedByMembershipID = "" }},
		{"zero now", func(in *consignmentnote.NewInput) { in.Now = time.Time{} }},
		{"eta in past", func(in *consignmentnote.NewInput) { in.ExpectedDeliveryAt = &past }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := base
			c.mod(&in)
			if _, err := consignmentnote.New(in); !errors.Is(err, consignmentnote.ErrInvalid) {
				t.Errorf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestConsignmentNote_MarkFailed_OnlyAfterTheGoodsLeft(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())

	// Nothing left yet: a delivery cannot fail.
	{
		cn, _ := consignmentnote.New(sampleNewInput(t))
		require.ErrorIs(t, cn.MarkFailed("address not found", actor, fixedNow().Add(time.Hour)), consignmentnote.ErrInvalidTransition)
		require.Equal(t, consignmentnote.StatusPending, cn.Status())
	}

	// From dispatched.
	{
		cn, _ := consignmentnote.New(sampleNewInput(t))
		require.NoError(t, sendOff(cn, "BDX-76", actor, fixedNow().Add(time.Hour)))
		require.ErrorIs(t, cn.MarkFailed("  ", actor, fixedNow().Add(2*time.Hour)), consignmentnote.ErrInvalid, "a failure names its reason")
		require.NoError(t, cn.MarkFailed("address not found", actor, fixedNow().Add(2*time.Hour)))
		require.Equal(t, consignmentnote.StatusFailed, cn.Status())
		require.Equal(t, "address not found", cn.FailureReason())
	}

	// From in_transit.
	{
		cn, _ := consignmentnote.New(sampleNewInput(t))
		require.NoError(t, sendOff(cn, "BDX-77", actor, fixedNow().Add(time.Hour)))
		require.NoError(t, cn.MarkInTransit(actor, fixedNow().Add(2*time.Hour)))
		cn.PullEvents()

		if err := cn.MarkFailed("damaged in transit", actor, fixedNow().Add(3*time.Hour)); err != nil {
			t.Fatalf("fail from in_transit: %v", err)
		}
		if cn.Status() != consignmentnote.StatusFailed {
			t.Errorf("status=%s", cn.Status())
		}
	}
}

func TestConsignmentNote_TerminalGuards(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())

	// Delivered → cannot fail.
	{
		cn, _ := consignmentnote.New(sampleNewInput(t))
		require.NoError(t, sendOff(cn, "BDX-1", actor, fixedNow().Add(time.Hour)))
		require.NoError(t, cn.MarkDelivered(actor, fixedNow().Add(2*time.Hour)))

		if err := cn.MarkFailed("oops", actor, fixedNow().Add(3*time.Hour)); !errors.Is(err, consignmentnote.ErrInvalidTransition) {
			t.Errorf("fail after delivered: got %v want ErrInvalidTransition", err)
		}
		if err := cn.MarkInTransit(actor, fixedNow().Add(3*time.Hour)); !errors.Is(err, consignmentnote.ErrInvalidTransition) {
			t.Errorf("in-transit after delivered: got %v want ErrInvalidTransition", err)
		}
	}

	// Failed → cannot deliver.
	{
		cn, _ := consignmentnote.New(sampleNewInput(t))
		require.NoError(t, sendOff(cn, "BDX-3", actor, fixedNow()))
		require.NoError(t, cn.MarkFailed("address bad", actor, fixedNow().Add(time.Hour)))
		if err := cn.MarkDelivered(actor, fixedNow().Add(2*time.Hour)); !errors.Is(err, consignmentnote.ErrInvalidTransition) {
			t.Errorf("deliver after failed: got %v want ErrInvalidTransition", err)
		}
	}
}

func TestConsignmentNote_SkipInTransitDirectlyToDelivered(t *testing.T) {
	t.Parallel()
	cn, _ := consignmentnote.New(sampleNewInput(t))
	actor := memberid.ID(ids.NewV7().String())
	require.NoError(t, sendOff(cn, "BDX-2", actor, fixedNow().Add(time.Hour)))

	// Some carriers skip the in-transit scan + jump dispatched → delivered.
	if err := cn.MarkDelivered(actor, fixedNow().Add(2*time.Hour)); err != nil {
		t.Fatalf("skip in-transit: %v", err)
	}
	if cn.Status() != consignmentnote.StatusDelivered {
		t.Errorf("status=%s", cn.Status())
	}
}

func TestParseStatus(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"pending", "dispatching", "dispatch_failed", "dispatched", "in_transit", "delivered", "failed"} {
		if _, err := consignmentnote.ParseStatus(ok); err != nil {
			t.Errorf("ParseStatus(%q): %v", ok, err)
		}
	}
	if _, err := consignmentnote.ParseStatus("nonsense"); !errors.Is(err, consignmentnote.ErrInvalid) {
		t.Errorf("ParseStatus bad: got %v want ErrInvalid", err)
	}
}

// I6: docket number and failure reason have DB limits (100 / 1000 characters);
// a carrier name over 200 is refused by the shared pack rules.
func TestConsignmentNote_TextLimits(t *testing.T) {
	t.Parallel()
	wantCode := func(t *testing.T, err error, code string) {
		t.Helper()
		te, ok := textlimit.Of(err)
		if !errors.Is(err, consignmentnote.ErrInvalid) || !ok || te.Code() != code {
			t.Fatalf("want ErrInvalid + %s, got %v", code, err)
		}
	}
	actor := memberid.ID(ids.NewV7().String())

	cn, err := consignmentnote.New(sampleNewInput(t))
	require.NoError(t, err)
	wantCode(t, cn.RequestDispatch(newAttempt(), strings.Repeat("d", 101), actor, fixedNow()), "docket_number_too_long")
	require.Equal(t, consignmentnote.StatusPending, cn.Status(), "a refused docket must not advance the note")
	require.NoError(t, cn.RequestDispatch(newAttempt(), strings.Repeat("é", 100), actor, fixedNow()))

	cn2, err := consignmentnote.New(sampleNewInput(t))
	require.NoError(t, err)
	require.NoError(t, sendOff(cn2, "BDX-9", actor, fixedNow()))
	wantCode(t, cn2.MarkFailed(strings.Repeat("é", 1001), actor, fixedNow()), "reason_too_long")
	require.Equal(t, consignmentnote.StatusDispatched, cn2.Status())
	require.NoError(t, cn2.MarkFailed(strings.Repeat("é", 1000), actor, fixedNow()))

	in := sampleNewInput(t)
	in.CarrierName = strings.Repeat("c", 201)
	_, err = consignmentnote.New(in)
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	var pe *parcel.Error
	require.ErrorAs(t, err, &pe)
	require.Equal(t, parcel.CodeCarrierTooLong, pe.Code)
}

// stall is the bound of the one stall rule, [messaging.SagaStalled], that the composition root hands the note.
const stall = messaging.SagaStallAfter

func newActor() memberid.ID { return memberid.ID(ids.NewV7().String()) }
func newAttempt() string    { return ids.NewV7().String() }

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
	if status == consignmentnote.StatusPending {
		return cn, ""
	}
	require.NoError(t, cn.RequestDispatch(attempt, "BDX-1", newActor(), at))
	switch status {
	case consignmentnote.StatusDispatching:
	case consignmentnote.StatusDispatchFailed:
		_, err := cn.FailDispatch(attempt, consignmentnote.FailureOrderNotInvoiced, at)
		require.NoError(t, err)
	case consignmentnote.StatusDispatched, consignmentnote.StatusInTransit, consignmentnote.StatusDelivered, consignmentnote.StatusFailed:
		require.True(t, cn.CompleteDispatch(attempt, at))
		if status == consignmentnote.StatusFailed {
			require.NoError(t, cn.MarkFailed("carrier lost it", newActor(), at))
		} else if status != consignmentnote.StatusDispatched {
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
		{consignmentnote.StatusPending, "failed", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusDispatchFailed, "in_transit", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusDispatchFailed, "delivered", consignmentnote.ErrInvalidTransition},
		{consignmentnote.StatusDispatchFailed, "failed", consignmentnote.ErrInvalidTransition},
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

// packedAt is the note's pack, t0; a reopen is at t1, a repack at t2.
var (
	t0 = fixedNow()
	t1 = t0.Add(time.Hour)
	t2 = t1.Add(time.Hour)
)

func packedNote(t *testing.T) *consignmentnote.ConsignmentNote {
	t.Helper()
	in := sampleNewInput(t)
	in.PackedAt = t0
	cn, err := consignmentnote.New(in)
	require.NoError(t, err)
	_ = cn.PullEvents()
	return cn
}

func repackAt(at time.Time) consignmentnote.Repack {
	return consignmentnote.Repack{CarrierName: "Delhivery", BoxCount: 5, WeightGrams: 9000, PackedAt: at}
}

// Apply credit plan 2 T8 (F7): the note stores the pack it serves. A reopen withdraws only a pending or dispatch_failed
// note of a pack before it; a note of a later pack is kept, and so is any note past dispatch.
func TestConsignmentNote_WithdrawOnlyANoteOfAnEarlierPack(t *testing.T) {
	t.Parallel()
	cn := packedNote(t)
	require.Equal(t, t0, cn.PackedAt())
	require.True(t, cn.Withdraw(t1))
	require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status())
	require.Equal(t, t1, *cn.WithdrawnAt())
	require.False(t, cn.Withdraw(t1), "a redelivered reopen")
	require.Empty(t, cn.PullEvents(), "a withdraw is Dispatch's own: it publishes nothing")

	failed := packedNote(t)
	require.NoError(t, failed.RequestDispatch(newAttempt(), "DKT-1", memberid.ID(ids.NewV7().String()), t0))
	_, err := failed.FailDispatch(failed.DispatchAttemptID(), consignmentnote.FailureCode("order_not_invoiced"), t0)
	require.NoError(t, err)
	require.True(t, failed.Withdraw(t1), "a dispatch_failed note")
	require.Equal(t, consignmentnote.StatusWithdrawn, failed.Status())
	require.Empty(t, failed.DispatchFailureCode(), "a withdrawn note is not dispatch_failed")

	later := packedNote(t)
	require.False(t, later.Withdraw(t0), "a reopen at the pack's own moment is not after it")
	require.False(t, later.Withdraw(t0.Add(-time.Minute)), "the note of a later pack is kept")
	require.Equal(t, consignmentnote.StatusPending, later.Status())

	sent := packedNote(t)
	require.NoError(t, sendOff(sent, "DKT-2", memberid.ID(ids.NewV7().String()), t0))
	require.False(t, sent.Withdraw(t1), "a dispatched note is past withdrawing")
}

// A newer pack refreshes a pending, withdrawn or dispatch_failed note with its own carrier, boxes, weight, ETA and pack
// time; an older or equal pack (a redelivery) changes nothing.
func TestConsignmentNote_RepackRefreshesTheNote(t *testing.T) {
	t.Parallel()
	cn := packedNote(t)
	require.True(t, cn.Withdraw(t1))
	moved, err := cn.Repack(repackAt(t2))
	require.NoError(t, err)
	require.True(t, moved)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.EqualValues(t, 5, cn.BoxCount())
	require.EqualValues(t, 9000, cn.WeightGrams())
	require.Nil(t, cn.ExpectedDeliveryAt())
	require.Equal(t, t2, cn.PackedAt())
	require.Nil(t, cn.WithdrawnAt())

	for _, at := range []time.Time{t2, t1, t0} {
		moved, err = cn.Repack(repackAt(at))
		require.NoError(t, err)
		require.False(t, moved, "a pack not newer than %s", at)
	}

	sent := packedNote(t)
	require.NoError(t, sendOff(sent, "DKT-3", memberid.ID(ids.NewV7().String()), t0))
	moved, err = sent.Repack(repackAt(t2))
	require.NoError(t, err)
	require.False(t, moved, "a dispatched note is not repacked")

	bad := packedNote(t)
	_, err = bad.Repack(consignmentnote.Repack{CarrierName: "X", BoxCount: 0, WeightGrams: 1, PackedAt: t2})
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	require.Equal(t, t0, bad.PackedAt())
}

// A withdrawn note is never dispatched (as a failed one is not); a cancelled order fails it.
func TestConsignmentNote_AWithdrawnNoteIsNotDispatchedAndFailsOnCancel(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	cn := packedNote(t)
	require.True(t, cn.Withdraw(t1))
	require.ErrorIs(t, cn.RequestDispatch(newAttempt(), "DKT-4", actor, t2), consignmentnote.ErrInvalidTransition)
	require.NoError(t, cn.CancelForOrder("customer withdrew", actor, t2))
	require.Equal(t, consignmentnote.StatusFailed, cn.Status())
}

// Task 8 re-review 2 (ruling): a newer pack of a dispatching note is recorded on the note, never applied while the
// attempt runs and never refused. A pack not newer than the note's, or not newer than the one recorded, is a no-op.
// When the attempt fails, ApplyPendingRepack makes the note serve the recorded pack; when it succeeds, the recorded
// pack stays on the dispatched note as a record.
func TestConsignmentNote_ANewerPackOfADispatchingNoteIsRecordedAndAppliedWhenTheAttemptFails(t *testing.T) {
	t.Parallel()
	by := memberid.ID(ids.NewV7().String())
	cn := packedNote(t)
	require.NoError(t, cn.RequestDispatch(newAttempt(), "DKT-4", by, t0))
	_ = cn.PullEvents()
	p := repackAt(t2)
	p.By = by
	moved, err := cn.Repack(p)
	require.NoError(t, err)
	require.True(t, moved, "the pack is recorded")
	require.Equal(t, consignmentnote.StatusDispatching, cn.Status())
	require.Equal(t, t0, cn.PackedAt())
	require.Equal(t, "BlueDart", cn.CarrierName())
	require.Equal(t, t2, cn.PendingRepack().PackedAt)
	require.Equal(t, by, cn.PendingRepack().By)
	for _, at := range []time.Time{t2, t1, t0} {
		moved, err = cn.Repack(repackAt(at))
		require.NoError(t, err)
		require.False(t, moved, "a pack not newer than the one recorded (%s)", at)
	}
	require.Equal(t, t2, cn.PendingRepack().PackedAt)
	require.Empty(t, cn.PullEvents(), "recording a pack publishes nothing")

	applied, err := cn.ApplyPendingRepack()
	require.NoError(t, err)
	require.False(t, applied, "nothing is applied while the attempt runs")
	_, err = cn.FailDispatch(cn.DispatchAttemptID(), consignmentnote.FailureCode("order_not_invoiced"), t1)
	require.NoError(t, err)
	applied, err = cn.ApplyPendingRepack()
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, t2, cn.PackedAt())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.Nil(t, cn.PendingRepack())

	sent := packedNote(t)
	attempt := newAttempt()
	require.NoError(t, sent.RequestDispatch(attempt, "DKT-5", by, t0))
	moved, err = sent.Repack(repackAt(t2))
	require.NoError(t, err)
	require.True(t, moved)
	require.True(t, sent.CompleteDispatch(attempt, t1))
	applied, err = sent.ApplyPendingRepack()
	require.NoError(t, err)
	require.False(t, applied, "a dispatched note is history")
	require.Equal(t, consignmentnote.StatusDispatched, sent.Status())
	require.Equal(t, t2, sent.PendingRepack().PackedAt, "the recorded pack stays readable")
}

// A failed delivery goes out again on the same note: same invoice, a new docket. A note that never left cannot.
func TestConsignmentNote_Redispatch(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	at := fixedNow()

	cn, _ := consignmentnote.New(sampleNewInput(t))
	require.ErrorIs(t, cn.Redispatch("D-2", actor, at), consignmentnote.ErrInvalidTransition, "pending")
	require.NoError(t, sendOff(cn, "D-1", actor, at))
	require.ErrorIs(t, cn.Redispatch("D-2", actor, at), consignmentnote.ErrInvalidTransition, "still out")
	require.NoError(t, cn.MarkFailed("door locked", actor, at.Add(time.Hour)))
	require.ErrorIs(t, cn.Redispatch(" ", actor, at), consignmentnote.ErrInvalid, "a docket is required")
	cn.PullEvents()

	require.NoError(t, cn.Redispatch(" D-2 ", actor, at.Add(2*time.Hour)))
	require.Equal(t, consignmentnote.StatusDispatched, cn.Status())
	require.Equal(t, "D-2", cn.DocketNumber())
	require.Empty(t, cn.FailureReason())
	require.Nil(t, cn.FailedAt())
	require.Equal(t, at.Add(2*time.Hour), *cn.DispatchedAt())
	require.Len(t, cn.PullEvents(), 1)

	require.NoError(t, cn.Redispatch("D-2", actor, at.Add(3*time.Hour)), "a repeated request")
	require.Empty(t, cn.PullEvents())

	// Cancelled before it left: failed, but never dispatched.
	never, _ := consignmentnote.New(sampleNewInput(t))
	require.NoError(t, never.CancelForOrder("changed their mind", actor, at))
	require.ErrorIs(t, never.Redispatch("D-9", actor, at), consignmentnote.ErrInvalidTransition)
}
