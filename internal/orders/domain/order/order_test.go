package order_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
		TenantID:              tenant.ID(ids.NewV7().String()),
		ApprovedQuotationID:   quotation.ID(ids.NewV7().String()),
		CustomerLeadID:        quotation.CustomerLeadID(ids.NewV7().String()),
		ConfirmedItems:        sampleItems(),
		CreatedByMembershipID: membership.ID(ids.NewV7().String()),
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
	actor := membership.ID(ids.NewV7().String())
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
	actor := membership.ID(ids.NewV7().String())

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
	actor := membership.ID(ids.NewV7().String())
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
	actor := membership.ID(ids.NewV7().String())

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
	actor := membership.ID(ids.NewV7().String())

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
	actor := membership.ID(ids.NewV7().String())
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
	actor := membership.ID(ids.NewV7().String())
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
	actor := membership.ID(ids.NewV7().String())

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
func invoicedOrder(t *testing.T) (*order.Order, membership.ID) {
	t.Helper()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	actor := membership.ID(ids.NewV7().String())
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
		actor := membership.ID(ids.NewV7().String())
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
