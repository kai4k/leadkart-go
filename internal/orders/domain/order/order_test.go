package order_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

func fixedNow() time.Time { return time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC) }

func sampleItems() []quotation.LineItem {
	return []quotation.LineItem{
		{
			ProductID:     ids.NewV7().String(),
			SKU:           "AMOX-500-T10",
			Description:   "Amoxicillin 500mg Tablet",
			Quantity:      100,
			UnitMrpPaise:  9500,
			UnitSalePaise: 6500,
			GstRateBps:    1800,
			HSN:           "30049099",
		},
		{
			ProductID:     ids.NewV7().String(),
			SKU:           "PARA-500-T15",
			Description:   "Paracetamol 500mg Tablet",
			Quantity:      50,
			UnitMrpPaise:  4500,
			UnitSalePaise: 3000,
			GstRateBps:    1800,
			HSN:           "30049099",
		},
	}
}

func sampleNewInput(t *testing.T) order.NewInput {
	t.Helper()
	return order.NewInput{
		NumberSeq:             1,
		ID:                    order.ID(ids.NewV7().String()),
		TenantID:              tenancy.ID(ids.NewV7().String()),
		ApprovedQuotationID:   quotation.ID(ids.NewV7().String()),
		CustomerLeadID:        quotation.CustomerLeadID(ids.NewV7().String()),
		ConfirmedItems:        sampleItems(),
		CreatedByMembershipID: memberid.ID(ids.NewV7().String()),
		Now:                   fixedNow(),
		TaxRule:               gsttax.Sales{},
		TaxBasis:              quotationtest.Within,
	}
}

// PUR-I26: the order is taxed on the basis its quotation revision froze, by head, and keeps it.
func TestOrder_New_TaxesOnTheQuotationsBasis(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	in.ConfirmedItems = []quotation.LineItem{{ProductID: "p1", SKU: "A", Quantity: 1, UnitSalePaise: 3530, GstRateBps: 500, HSN: "3004"}}
	in.TaxBasis = quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}
	o, err := order.New(in)
	require.NoError(t, err)
	require.Equal(t, in.TaxBasis, o.TaxBasis())
	// 35.30 + IGST 1.77 = 37.07, rounded to ₹37 with a -0.07 round-off
	want := quotation.Totals{SubtotalPaise: 3530, Tax: quotation.Tax{IGST: 177}, RoundOffPaise: -7, GrandTotalPaise: 3700}
	require.Equal(t, want, o.Totals())
	require.Equal(t, int64(177), o.TaxPaise())
	require.Equal(t, int64(3700), o.GrandTotalPaise())

	in.TaxBasis = quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}
	o, err = order.New(in)
	require.NoError(t, err)
	require.Equal(t, quotation.Tax{CGST: 88, SGST: 88}, o.Totals().Tax)

	in.TaxBasis = quotation.TaxBasis{CompanyState: "KA", PlaceOfSupply: "29"}
	_, err = order.New(in)
	require.ErrorIs(t, err, order.ErrInvalid)

	// GOR-I1/I2: an order is never made on a basis missing either state
	in.TaxBasis = quotation.TaxBasis{CompanyState: "29"}
	_, err = order.New(in)
	require.ErrorIs(t, err, quotation.ErrInvalid)
	require.ErrorContains(t, err, "place_of_supply required")
	in.TaxBasis = quotation.TaxBasis{PlaceOfSupply: "29"}
	_, err = order.New(in)
	require.ErrorIs(t, err, quotation.ErrInvalid)
	require.ErrorContains(t, err, "company_state required")

	// the rule is injected by the app layer (the domain is free of common/gsttax): no rule, no order
	in.TaxBasis, in.TaxRule = quotationtest.Within, nil
	_, err = order.New(in)
	require.ErrorIs(t, err, quotation.ErrNoTaxRule)
}

func TestOrder_New_ComputesTotals(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	o, err := order.New(in)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 100 * 6500 = 650000 + 50 * 3000 = 150000 → subtotal 800000
	// tax = 650000 * 0.18 + 150000 * 0.18 = 117000 + 27000 = 144000
	// grand = 944000
	const wantSubtotal int64 = 800000
	const wantTax int64 = 144000
	const wantGrand int64 = 944000
	if o.SubtotalPaise() != wantSubtotal {
		t.Errorf("subtotal=%d want %d", o.SubtotalPaise(), wantSubtotal)
	}
	if o.TaxPaise() != wantTax {
		t.Errorf("tax=%d want %d", o.TaxPaise(), wantTax)
	}
	if o.GrandTotalPaise() != wantGrand {
		t.Errorf("grand=%d want %d", o.GrandTotalPaise(), wantGrand)
	}
	if o.State() != order.StateQuotationApproved {
		t.Errorf("state=%s want quotation_approved", o.State())
	}
	if got := len(o.PullEvents()); got != 1 {
		t.Errorf("events=%d want 1 (CreatedEvent)", got)
	}
}

func TestOrder_New_RejectsInvalid(t *testing.T) {
	t.Parallel()
	base := sampleNewInput(t)
	cases := []struct {
		name string
		mod  func(*order.NewInput)
	}{
		{"zero id", func(in *order.NewInput) { in.ID = "" }},
		{"zero tenant", func(in *order.NewInput) { in.TenantID = "" }},
		{"zero quotation", func(in *order.NewInput) { in.ApprovedQuotationID = "" }},
		{"zero lead", func(in *order.NewInput) { in.CustomerLeadID = "" }},
		{"empty items", func(in *order.NewInput) { in.ConfirmedItems = nil }},
		{"zero creator", func(in *order.NewInput) { in.CreatedByMembershipID = "" }},
		{"zero now", func(in *order.NewInput) { in.Now = time.Time{} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := base
			c.mod(&in)
			if _, err := order.New(in); !errors.Is(err, order.ErrInvalid) {
				t.Errorf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestOrder_HappyPath_FullLifecycle(t *testing.T) {
	t.Parallel()
	o, _ := order.New(sampleNewInput(t))
	o.PullEvents()
	actor := memberid.ID(ids.NewV7().String())
	now := fixedNow()

	steps := []struct {
		name string
		fn   func() error
		want order.State
	}{
		{"token-paid", func() error { return o.RecordToken(chequeRef(), actor, now.Add(1*time.Hour)) }, order.StateTokenPaid},
		{"confirmed", func() error {
			return o.Confirm(order.ConfirmInput{Actor: actor, Now: now.Add(2 * time.Hour), ReservationRequestID: ids.NewV7().String()})
		}, order.StateConfirmed},
		{"packed", func() error { return ordertest.Pack(o, actor, now.Add(3*time.Hour)) }, order.StatePacked},
		{"invoiced", func() error { return o.AttachInvoice("inv-uuid-1", actor, now.Add(4*time.Hour)) }, order.StateInvoiced},
		{"dispatching", func() error { return o.StartDispatch(actor, now.Add(5*time.Hour)) }, order.StateDispatching},
		{"dispatched", func() error { return o.ConfirmDispatch("cn-uuid-1", actor, now.Add(5*time.Hour)) }, order.StateDispatched},
		{"delivered", func() error { return o.MarkDelivered(actor, now.Add(6*time.Hour)) }, order.StateDelivered},
		{"complete", func() error { return o.MarkComplete(actor, now.Add(7*time.Hour)) }, order.StateComplete},
	}
	for _, s := range steps {
		if err := s.fn(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if o.State() != s.want {
			t.Fatalf("after %s state=%s want %s", s.name, o.State(), s.want)
		}
		if got := len(o.PullEvents()); got != 1 {
			t.Errorf("after %s events=%d want 1 (AdvancedEvent)", s.name, got)
		}
	}

	if o.InvoiceID() != "inv-uuid-1" {
		t.Errorf("InvoiceID=%q want inv-uuid-1", o.InvoiceID())
	}
	if o.ConsignmentNoteID() != "cn-uuid-1" {
		t.Errorf("ConsignmentNoteID=%q want cn-uuid-1", o.ConsignmentNoteID())
	}
	if o.ConfirmedAt() == nil || o.CompletedAt() == nil {
		t.Errorf("timestamps unset: confirmedAt=%v completedAt=%v", o.ConfirmedAt(), o.CompletedAt())
	}
}

func TestOrder_RejectsSkippingStates(t *testing.T) {
	t.Parallel()
	o, _ := order.New(sampleNewInput(t))
	actor := memberid.ID(ids.NewV7().String())

	// quotation_approved → packed skips states.
	err := ordertest.Pack(o, actor, fixedNow().Add(time.Hour))
	if !errors.Is(err, order.ErrInvalidTransition) {
		t.Errorf("skip MarkPacked: got %v want ErrInvalidTransition", err)
	}

	// quotation_approved → confirmed is a credit sale: refused only while an advance is due.
	err = o.Confirm(order.ConfirmInput{Actor: actor, Now: fixedNow().Add(time.Hour), ReservationRequestID: ids.NewV7().String(), AdvanceRequiredPaise: 1})
	if !errors.Is(err, order.ErrAdvanceNotMet) {
		t.Errorf("short Confirm: got %v want ErrAdvanceNotMet", err)
	}
}

func TestOrder_SelfTransitionIsIdempotent(t *testing.T) {
	t.Parallel()
	o, _ := order.New(sampleNewInput(t))
	o.PullEvents()
	actor := memberid.ID(ids.NewV7().String())
	ref := chequeRef()
	require.NoError(t, o.RecordToken(ref, actor, fixedNow().Add(time.Hour)))
	o.PullEvents()

	// Re-call: no error, no event.
	if err := o.RecordToken(ref, actor, fixedNow().Add(2*time.Hour)); err != nil {
		t.Fatalf("re-RecordToken: %v", err)
	}
	if got := len(o.PullEvents()); got != 0 {
		t.Errorf("re-RecordToken events=%d want 0", got)
	}
}

func TestOrder_Cancel_FromVariousStates(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())

	// From quotation_approved.
	{
		o, _ := order.New(sampleNewInput(t))
		o.PullEvents()
		if err := o.Cancel("customer changed mind", "", nil, actor, "", fixedNow().Add(time.Hour)); err != nil {
			t.Fatalf("cancel from quotation_approved: %v", err)
		}
		if o.State() != order.StateCancelled {
			t.Errorf("state=%s want cancelled", o.State())
		}
		events := o.PullEvents()
		if len(events) != 1 {
			t.Fatalf("events=%d want 1", len(events))
		}
		ce, ok := events[0].(order.CancelledEvent)
		if !ok {
			t.Fatalf("event type=%T want CancelledEvent", events[0])
		}
		if ce.PriorState != order.StateQuotationApproved {
			t.Errorf("PriorState=%s want quotation_approved", ce.PriorState)
		}
	}

	// From invoiced — drives CreditNote compensation.
	{
		o, _ := order.New(sampleNewInput(t))
		require.NoError(t, o.RecordToken(chequeRef(), actor, fixedNow().Add(time.Hour)))
		require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: fixedNow().Add(2 * time.Hour), ReservationRequestID: ids.NewV7().String()}))
		require.NoError(t, ordertest.Pack(o, actor, fixedNow().Add(3*time.Hour)))
		require.NoError(t, o.AttachInvoice("inv-1", actor, fixedNow().Add(4*time.Hour)))
		o.PullEvents()

		if err := o.Cancel("warehouse damage", "", nil, actor, "", fixedNow().Add(5*time.Hour)); err != nil {
			t.Fatalf("cancel from invoiced: %v", err)
		}
		events := o.PullEvents()
		if len(events) != 1 {
			t.Fatalf("events=%d want 1", len(events))
		}
		ce := events[0].(order.CancelledEvent)
		if ce.PriorState != order.StateInvoiced {
			t.Errorf("PriorState=%s want invoiced (drives CreditNote compensation per ADR 0063 §4)", ce.PriorState)
		}
	}
}

func TestOrder_CancelFromCompleteIsRejected(t *testing.T) {
	t.Parallel()
	o, _ := order.New(sampleNewInput(t))
	actor := memberid.ID(ids.NewV7().String())

	// Walk to complete.
	require.NoError(t, o.RecordToken(chequeRef(), actor, fixedNow().Add(time.Hour)))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: fixedNow().Add(2 * time.Hour), ReservationRequestID: ids.NewV7().String()}))
	require.NoError(t, ordertest.Pack(o, actor, fixedNow().Add(3*time.Hour)))
	require.NoError(t, o.AttachInvoice("inv-1", actor, fixedNow().Add(4*time.Hour)))
	require.NoError(t, o.StartDispatch(actor, fixedNow().Add(5*time.Hour)))
	require.NoError(t, o.ConfirmDispatch("cn-1", actor, fixedNow().Add(5*time.Hour)))
	require.NoError(t, o.MarkDelivered(actor, fixedNow().Add(6*time.Hour)))
	require.NoError(t, o.MarkComplete(actor, fixedNow().Add(7*time.Hour)))

	if err := o.Cancel("too late", "", nil, actor, "", fixedNow().Add(8*time.Hour)); !errors.Is(err, order.ErrInvalidTransition) {
		t.Errorf("cancel from complete: got %v want ErrInvalidTransition", err)
	}
}

func TestOrder_CancelIdempotent(t *testing.T) {
	t.Parallel()
	o, _ := order.New(sampleNewInput(t))
	actor := memberid.ID(ids.NewV7().String())
	require.NoError(t, o.Cancel("first", "", nil, actor, "", fixedNow().Add(time.Hour)))
	o.PullEvents()

	if err := o.Cancel("second", "", nil, actor, "", fixedNow().Add(2*time.Hour)); err != nil {
		t.Fatalf("second Cancel: %v", err)
	}
	if got := len(o.PullEvents()); got != 0 {
		t.Errorf("re-Cancel events=%d want 0", got)
	}
	if o.CancellationReason() != "first" {
		t.Errorf("reason=%q want \"first\" (idempotent must NOT overwrite)", o.CancellationReason())
	}
}

func TestOrder_AttachInvoiceRequiresInvoiceID(t *testing.T) {
	t.Parallel()
	o, _ := order.New(sampleNewInput(t))
	actor := memberid.ID(ids.NewV7().String())
	require.NoError(t, o.RecordToken(chequeRef(), actor, fixedNow().Add(time.Hour)))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: fixedNow().Add(2 * time.Hour), ReservationRequestID: ids.NewV7().String()}))
	require.NoError(t, ordertest.Pack(o, actor, fixedNow().Add(3*time.Hour)))

	if err := o.AttachInvoice("", actor, fixedNow().Add(4*time.Hour)); !errors.Is(err, order.ErrInvalid) {
		t.Errorf("AttachInvoice empty: got %v want ErrInvalid", err)
	}
}

func TestParseState(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"quotation_draft", "complete", "cancelled"} {
		if _, err := order.ParseState(ok); err != nil {
			t.Errorf("ParseState(%q) err=%v", ok, err)
		}
	}
	if _, err := order.ParseState("nonsense"); !errors.Is(err, order.ErrInvalid) {
		t.Errorf("ParseState bad: got %v want ErrInvalid", err)
	}
}

func TestOrder_UnmarshalFromDB_DoesNotEmit(t *testing.T) {
	t.Parallel()
	original, _ := order.New(sampleNewInput(t))
	original.PullEvents()

	snap := order.Snapshot{
		ID:                    original.ID(),
		TenantID:              original.TenantID(),
		ApprovedQuotationID:   original.ApprovedQuotationID(),
		CustomerLeadID:        original.CustomerLeadID(),
		State:                 order.StateConfirmed,
		ConfirmedItems:        original.ConfirmedItems(),
		TaxBasis:              original.TaxBasis(),
		Totals:                original.Totals(),
		CreatedAt:             original.CreatedAt(),
		CreatedByMembershipID: original.CreatedByMembershipID(),
	}
	hydrated := order.UnmarshalFromDB(snap)
	if hydrated.State() != order.StateConfirmed {
		t.Errorf("state=%s want confirmed", hydrated.State())
	}
	if got := len(hydrated.PullEvents()); got != 0 {
		t.Errorf("events=%d want 0 (rehydration must not emit)", got)
	}
}

// I6: the cancellation reason has a DB limit (1000 characters).
func TestOrder_Cancel_ReasonTooLong(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	actor := memberid.ID(ids.NewV7().String())

	err = o.Cancel(strings.Repeat("é", 1001), "", nil, actor, "", fixedNow())
	te, ok := textlimit.Of(err)
	if !errors.Is(err, order.ErrInvalid) || !ok || te.Code() != "reason_too_long" {
		t.Fatalf("want ErrInvalid + reason_too_long, got %v", err)
	}
	if o.State() == order.StateCancelled {
		t.Fatal("a refused cancel must not change the state")
	}
	if err := o.Cancel(strings.Repeat("é", 1000), "", nil, actor, "", fixedNow()); err != nil {
		t.Fatalf("1000 characters must be accepted: %v", err)
	}
}

// invoicedOrder walks a new order to invoiced, drains its events.
func invoicedOrder(t *testing.T) (*order.Order, memberid.ID) {
	t.Helper()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	actor := memberid.ID(ids.NewV7().String())
	now := fixedNow()
	require.NoError(t, o.RecordToken(chequeRef(), actor, now))
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: actor, Now: now, ReservationRequestID: ids.NewV7().String()}))
	require.NoError(t, ordertest.Pack(o, actor, now))
	require.NoError(t, o.AttachInvoice("inv-1", actor, now))
	o.PullEvents()
	return o, actor
}

// X4E-3: the dispatch saga's three edges, each with its event, and refusal from every other state.
func TestOrder_StartConfirmReverseDispatch(t *testing.T) {
	t.Parallel()
	later := fixedNow().Add(time.Hour)

	t.Run("start locks an invoiced order", func(t *testing.T) {
		t.Parallel()
		o, actor := invoicedOrder(t)
		require.NoError(t, o.StartDispatch(actor, later))
		require.Equal(t, order.StateDispatching, o.State())
		evs := o.PullEvents()
		require.Len(t, evs, 1)
		adv, ok := evs[0].(order.AdvancedEvent)
		require.True(t, ok)
		require.Equal(t, order.StateInvoiced, adv.PriorState)
		require.Equal(t, order.StateDispatching, adv.NewState)
	})

	t.Run("confirm dispatches, stamps and attaches the note", func(t *testing.T) {
		t.Parallel()
		o, actor := invoicedOrder(t)
		require.NoError(t, o.StartDispatch(actor, later))
		o.PullEvents()
		require.NoError(t, o.ConfirmDispatch("cn-1", actor, later.Add(time.Minute)))
		require.Equal(t, order.StateDispatched, o.State())
		require.NotNil(t, o.DispatchedAt())
		require.True(t, o.DispatchedAt().Equal(later.Add(time.Minute)))
		require.Equal(t, "cn-1", o.ConsignmentNoteID())
		evs := o.PullEvents()
		require.Len(t, evs, 1)
		adv, ok := evs[0].(order.AdvancedEvent)
		require.True(t, ok)
		require.Equal(t, order.StateDispatching, adv.PriorState)
		require.Equal(t, order.StateDispatched, adv.NewState)
	})

	t.Run("reverse puts the order back to invoiced", func(t *testing.T) {
		t.Parallel()
		o, actor := invoicedOrder(t)
		require.NoError(t, o.StartDispatch(actor, later))
		o.PullEvents()
		require.NoError(t, o.ReverseDispatch(actor, later.Add(time.Minute)))
		require.Equal(t, order.StateInvoiced, o.State())
		require.Nil(t, o.DispatchedAt())
		evs := o.PullEvents()
		require.Len(t, evs, 1)
		adv, ok := evs[0].(order.AdvancedEvent)
		require.True(t, ok)
		require.Equal(t, order.StateDispatching, adv.PriorState)
		require.Equal(t, order.StateInvoiced, adv.NewState)
		// and it can be started again
		require.NoError(t, o.StartDispatch(actor, later.Add(2*time.Minute)))
	})

	t.Run("every other state refuses each edge", func(t *testing.T) {
		t.Parallel()
		actor := memberid.ID(ids.NewV7().String())
		for _, st := range []order.State{
			order.StateQuotationApproved, order.StateTokenPaid, order.StateConfirmed, order.StatePacked,
			order.StateDispatched, order.StateDelivered, order.StateComplete, order.StateCancelled,
		} {
			base, _ := order.New(sampleNewInput(t))
			snap := order.Snapshot{
				ID: base.ID(), TenantID: base.TenantID(), ApprovedQuotationID: base.ApprovedQuotationID(),
				CustomerLeadID: base.CustomerLeadID(), State: st, ConfirmedItems: base.ConfirmedItems(),
				TaxBasis: base.TaxBasis(), Totals: base.Totals(), CreatedAt: base.CreatedAt(),
			}
			require.ErrorIs(t, order.UnmarshalFromDB(snap).StartDispatch(actor, later), order.ErrInvalidTransition, "start from %s", st)
			require.ErrorIs(t, order.UnmarshalFromDB(snap).ConfirmDispatch("cn", actor, later), order.ErrInvalidTransition, "confirm from %s", st)
			require.ErrorIs(t, order.UnmarshalFromDB(snap).ReverseDispatch(actor, later), order.ErrInvalidTransition, "reverse from %s", st)
		}
		// an invoiced order cannot be confirmed or reversed either: only a dispatching one can
		o, a := invoicedOrder(t)
		require.ErrorIs(t, o.ConfirmDispatch("cn", a, later), order.ErrInvalidTransition)
		require.ErrorIs(t, o.ReverseDispatch(a, later), order.ErrInvalidTransition)
		// nor can a dispatching order be started again
		require.NoError(t, o.StartDispatch(a, later))
		require.ErrorIs(t, o.StartDispatch(a, later), order.ErrInvalidTransition)
	})

	t.Run("inputs are checked", func(t *testing.T) {
		t.Parallel()
		o, actor := invoicedOrder(t)
		require.ErrorIs(t, o.StartDispatch("", later), order.ErrInvalid)
		require.ErrorIs(t, o.StartDispatch(actor, time.Time{}), order.ErrInvalid)
		require.NoError(t, o.StartDispatch(actor, later))
		require.ErrorIs(t, o.ConfirmDispatch(" ", actor, later), order.ErrInvalid)
	})
}

func TestOrder_CancelWhileDispatchingIsRefused(t *testing.T) {
	t.Parallel()
	o, actor := invoicedOrder(t)
	require.NoError(t, o.StartDispatch(actor, fixedNow().Add(time.Hour)))
	o.PullEvents()
	err := o.Cancel("changed my mind", "", nil, actor, "", fixedNow().Add(2*time.Hour))
	require.ErrorIs(t, err, order.ErrDispatchInProgress)
	require.Equal(t, order.StateDispatching, o.State())
	require.Empty(t, o.PullEvents())
}

// The confirmed items summed per product, in first-seen order: what a dispatch hands to Inventory.
func TestOrder_ConfirmedPerProduct_SumsLinesOfAProduct(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	a, b := ids.NewV7().String(), ids.NewV7().String()
	mk := func(p string, q int32) quotation.LineItem {
		li := sampleItems()[0]
		li.ProductID, li.Quantity = p, q
		return li
	}
	in.ConfirmedItems = []quotation.LineItem{mk(a, 4), mk(b, 7), mk(a, 6)}
	o, err := order.New(in)
	require.NoError(t, err)

	require.Equal(t, []order.ProductQuantity{{ProductID: a, Quantity: 10}, {ProductID: b, Quantity: 7}}, o.ConfirmedPerProduct())
}

func TestOrder_SnapshotCreditTerms(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.Nil(t, o.CreditTermsDays())
	require.ErrorIs(t, o.SnapshotCreditTerms(366), order.ErrInvalid)
	require.ErrorIs(t, o.SnapshotCreditTerms(-1), order.ErrInvalid)
	require.NoError(t, o.SnapshotCreditTerms(45))
	require.NoError(t, o.SnapshotCreditTerms(90), "a second call is a no-op: the terms are snapshotted once")
	require.Equal(t, 45, *o.CreditTermsDays())
}

func TestOrder_RecordCreditOverride(t *testing.T) {
	t.Parallel()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.ErrorIs(t, o.RecordCreditOverride("m1", "  ", fixedNow()), order.ErrInvalid)
	require.NoError(t, o.RecordCreditOverride("m1", " owner approved ", fixedNow()))
	by, reason, at := o.CreditOverride()
	require.EqualValues(t, "m1", by)
	require.Equal(t, "owner approved", reason)
	require.NotNil(t, at)
}

// advanceTo drives a fresh order to the named state and drains its events.
func advanceTo(t *testing.T, target order.State) *order.Order {
	t.Helper()
	o, err := order.New(sampleNewInput(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	actor := memberid.ID(ids.NewV7().String())
	now := fixedNow()
	steps := []struct {
		state order.State
		fn    func() error
	}{
		{order.StateTokenPaid, func() error { return o.RecordToken(chequeRef(), actor, now) }},
		{order.StateConfirmed, func() error {
			return o.Confirm(order.ConfirmInput{Actor: actor, Now: now, ReservationRequestID: ids.NewV7().String()})
		}},
		{order.StatePacked, func() error { return ordertest.Pack(o, actor, now) }},
		{order.StateInvoiced, func() error { return o.AttachInvoice("inv-1", actor, now) }},
		{order.StateDispatched, func() error {
			if err := o.StartDispatch(actor, now); err != nil {
				return err
			}
			return o.ConfirmDispatch("cn-1", actor, now)
		}},
		{order.StateDelivered, func() error { return o.MarkDelivered(actor, now) }},
		{order.StateComplete, func() error { return o.MarkComplete(actor, now) }},
	}
	for _, s := range steps {
		if o.State() == target {
			break
		}
		if err := s.fn(); err != nil {
			t.Fatalf("advance to %s via %s: %v", target, s.state, err)
		}
	}
	o.PullEvents()
	return o
}

// TestOrder_AttachConsignment_ReplayTolerant pins the saga's at-least-once
// contract: re-attaching the SAME consignment is a silent no-op at every later
// state (dispatched, delivered, complete) — no error, no state change, no event.
func TestOrder_AttachConsignment_ReplayTolerant(t *testing.T) {
	t.Parallel()
	for _, state := range []order.State{order.StateInvoiced, order.StateDispatched, order.StateDelivered, order.StateComplete} {
		o := advanceTo(t, state)
		if err := o.AttachConsignment("cn-1"); err != nil {
			t.Fatalf("replay attach at %s: %v", state, err)
		}
		if o.State() != state {
			t.Fatalf("replay attach at %s changed state to %s", state, o.State())
		}
		if n := len(o.PullEvents()); n != 0 {
			t.Fatalf("replay attach at %s emitted %d events, want 0", state, n)
		}
	}
}

// TestOrder_AttachConsignment_RejectsDifferentConsignment pins the one-note-
// per-order invariant: a SECOND consignment ID is a producer bug → ErrInvalid,
// never a silent replacement.
func TestOrder_AttachConsignment_RejectsDifferentConsignment(t *testing.T) {
	t.Parallel()
	o := advanceTo(t, order.StateDispatched)
	err := o.AttachConsignment("cn-OTHER")
	if !errors.Is(err, order.ErrInvalid) {
		t.Fatalf("attach different consignment: err=%v want ErrInvalid", err)
	}
	if o.ConsignmentNoteID() != "cn-1" {
		t.Fatalf("consignment overwritten to %q", o.ConsignmentNoteID())
	}
}

// TestOrder_MarkDelivered_ReplayTolerant pins delivery replay: once
// deliveredAt is stamped, replays no-op even after the order completes
// (terminal) — at-least-once redelivery must never error.
func TestOrder_MarkDelivered_ReplayTolerant(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	later := fixedNow().Add(24 * time.Hour)

	for _, state := range []order.State{order.StateDelivered, order.StateComplete} {
		o := advanceTo(t, state)
		before := *o.DeliveredAt()
		if err := o.MarkDelivered(actor, later); err != nil {
			t.Fatalf("replay deliver at %s: %v", state, err)
		}
		if o.State() != state {
			t.Fatalf("replay deliver at %s changed state to %s", state, o.State())
		}
		if !o.DeliveredAt().Equal(before) {
			t.Fatalf("replay deliver at %s moved deliveredAt %v → %v", state, before, *o.DeliveredAt())
		}
		if n := len(o.PullEvents()); n != 0 {
			t.Fatalf("replay deliver at %s emitted %d events, want 0", state, n)
		}
	}
}

// TestOrder_AttachConsignment_OnlyLinksTheNote pins review G2g: creating the consignment
// note links it to the order and nothing else. The order stays invoiced (the goods are
// still in the warehouse), no event is emitted and dispatchedAt stays unset.
func TestOrder_AttachConsignment_OnlyLinksTheNote(t *testing.T) {
	t.Parallel()
	o := advanceTo(t, order.StateInvoiced)
	if err := o.AttachConsignment("cn-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if o.State() != order.StateInvoiced {
		t.Fatalf("attach moved the order to %s", o.State())
	}
	if o.ConsignmentNoteID() != "cn-1" {
		t.Fatalf("consignment = %q", o.ConsignmentNoteID())
	}
	if o.DispatchedAt() != nil {
		t.Fatal("attach stamped dispatchedAt")
	}
	if n := len(o.PullEvents()); n != 0 {
		t.Fatalf("attach emitted %d events, want 0", n)
	}
}

// TestOrder_DispatchedIsReachedOnlyThroughDispatching pins the one edge into dispatched: the
// order leaves invoiced by StartDispatch and is dispatched by ConfirmDispatch only from
// dispatching. Any other state is an invalid transition, and a dispatched order is not
// dispatched a second time.
func TestOrder_DispatchedIsReachedOnlyThroughDispatching(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	now := fixedNow()

	o := advanceTo(t, order.StateInvoiced)
	if err := o.ConfirmDispatch("cn-1", actor, now); !errors.Is(err, order.ErrInvalidTransition) {
		t.Fatalf("confirm from invoiced: err=%v want ErrInvalidTransition", err)
	}
	if err := o.StartDispatch(actor, now); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := o.ConfirmDispatch("cn-1", actor, now); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if o.State() != order.StateDispatched || o.DispatchedAt() == nil || !o.DispatchedAt().Equal(now) {
		t.Fatalf("state=%s dispatchedAt=%v", o.State(), o.DispatchedAt())
	}

	for _, state := range []order.State{order.StatePacked, order.StateDispatched, order.StateDelivered} {
		o := advanceTo(t, state)
		if err := o.ConfirmDispatch("cn-1", actor, now); !errors.Is(err, order.ErrInvalidTransition) {
			t.Errorf("confirm from %s: err=%v want ErrInvalidTransition", state, err)
		}
	}
	c := advanceTo(t, order.StateInvoiced)
	if err := c.Cancel("changed mind", "", nil, actor, "", now); err != nil {
		t.Fatal(err)
	}
	if err := c.StartDispatch(actor, now); !errors.Is(err, order.ErrInvalidTransition) {
		t.Errorf("start dispatch of a cancelled order: err=%v want ErrInvalidTransition", err)
	}
}

func receiptRef() order.TokenRef {
	return order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}
}

// tokenOrderAt is an order whose token is ref, driven to state (token_paid, or on from confirmed: packed, invoiced, the
// dispatch states, complete, or cancelled once confirmed), confirmed under reservation request reserve with 30-day terms
// and a credit override.
func tokenOrderAt(t *testing.T, state order.State, ref order.TokenRef, reserve string) *order.Order {
	t.Helper()
	actor := memberid.ID(ids.NewV7().String())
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
	actor := memberid.ID(ids.NewV7().String())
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
	actor := memberid.ID(ids.NewV7().String())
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
	actor := memberid.ID(ids.NewV7().String())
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
// try-again: stock_release
func TestOrder_ResendStockRelease(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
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
