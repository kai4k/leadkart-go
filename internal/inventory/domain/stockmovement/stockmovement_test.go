package stockmovement_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/stretchr/testify/require"
)

// fixedNow is the deterministic timestamp every test passes to
// stockmovement.New. Avoids any reliance on a package-level clock —
// each test fixes the instant explicitly per the clock-injection refactor.
var fixedNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func freshIDs(t *testing.T) (stockmovement.ID, batch.ID, product.ID, tenancy.ID, memberid.ID) {
	t.Helper()
	return stockmovement.ID(ids.NewV7().String()),
		batch.ID(ids.NewV7().String()),
		product.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String())
}

func TestNew_InboundHappyPath(t *testing.T) {
	t.Parallel()
	mid, bid, pid, tid, actor := freshIDs(t)
	src := "po-123"
	m, err := stockmovement.New(mid, stockmovement.Spec{
		BatchID:             bid,
		ProductID:           pid,
		TenantID:            tid,
		Type:                batch.MovementInbound,
		Quantity:            100,
		QuantityOnHandAfter: 100,
		Reason:              "Initial stock-in",
		ActorMembershipID:   actor,
		SourceReference:     &src,
	}, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m.Quantity() != 100 {
		t.Fatalf("an inbound movement carries a positive quantity: got %d", m.Quantity())
	}
	want := stockmovement.LoggedEvent{
		MovementID: mid, BatchID: bid, ProductID: pid, TenantID: tid, Type: batch.MovementInbound,
		Quantity: 100, QuantityOnHandAfter: 100, ActorMembershipID: actor, SourceReference: &src, At: fixedNow,
	}
	if diff := cmp.Diff([]stockmovement.Event{want}, m.PullEvents()); diff != "" {
		t.Fatalf("events (-want +got):\n%s", diff)
	}
}

func TestNew_NilSourceReference_OK(t *testing.T) {
	t.Parallel()
	mid, bid, pid, tid, actor := freshIDs(t)
	m, err := stockmovement.New(mid, stockmovement.Spec{
		BatchID:             bid,
		ProductID:           pid,
		TenantID:            tid,
		Type:                batch.MovementAdjustment,
		Quantity:            -5,
		QuantityOnHandAfter: 95,
		Reason:              "shrinkage",
		ActorMembershipID:   actor,
	}, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m.SourceReference() != nil {
		t.Fatalf("source ref should be nil: %v", m.SourceReference())
	}
}

func TestNew_InvalidInputs(t *testing.T) {
	t.Parallel()
	mid, bid, pid, tid, actor := freshIDs(t)
	baseline := stockmovement.Spec{
		BatchID:             bid,
		ProductID:           pid,
		TenantID:            tid,
		Type:                batch.MovementInbound,
		Quantity:            100,
		QuantityOnHandAfter: 100,
		Reason:              "test",
		ActorMembershipID:   actor,
	}
	cases := []struct {
		name string
		mut  func(s *stockmovement.Spec)
		zid  bool
	}{
		{name: "zero id", zid: true},
		{name: "zero batch", mut: func(s *stockmovement.Spec) { s.BatchID = batch.ID("") }},
		{name: "zero product", mut: func(s *stockmovement.Spec) { s.ProductID = product.ID("") }},
		{name: "zero tenant", mut: func(s *stockmovement.Spec) { s.TenantID = tenancy.ID("") }},
		{name: "zero actor", mut: func(s *stockmovement.Spec) { s.ActorMembershipID = memberid.ID("") }},
		{name: "empty reason", mut: func(s *stockmovement.Spec) { s.Reason = "" }},
		{name: "reason too long", mut: func(s *stockmovement.Spec) { s.Reason = strings.Repeat("x", 501) }},
		{name: "unknown type", mut: func(s *stockmovement.Spec) { s.Type = batch.MovementType("frob") }},
		{name: "inbound zero qty", mut: func(s *stockmovement.Spec) { s.Quantity = 0 }},
		{name: "inbound negative qty", mut: func(s *stockmovement.Spec) { s.Quantity = -1 }},
		{name: "outbound zero qty", mut: func(s *stockmovement.Spec) { s.Type = batch.MovementOutbound; s.Quantity = 0 }},
		{name: "outbound positive qty", mut: func(s *stockmovement.Spec) { s.Type = batch.MovementOutbound; s.Quantity = 5 }},
		{name: "adjustment zero qty", mut: func(s *stockmovement.Spec) { s.Type = batch.MovementAdjustment; s.Quantity = 0 }},
		{name: "reservation negative qty", mut: func(s *stockmovement.Spec) { s.Type = batch.MovementReservation; s.Quantity = -1 }},
		{name: "negative on-hand-after", mut: func(s *stockmovement.Spec) { s.QuantityOnHandAfter = -1 }},
		{name: "source ref too long", mut: func(s *stockmovement.Spec) {
			x := strings.Repeat("x", 201)
			s.SourceReference = &x
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := baseline
			if tc.mut != nil {
				tc.mut(&spec)
			}
			id := mid
			if tc.zid {
				id = stockmovement.ID("")
			}
			if _, err := stockmovement.New(id, spec, fixedNow); !errors.Is(err, stockmovement.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestNew_OutboundQuantityIsStoredAsSignedNegative(t *testing.T) {
	// Convention check: Outbound is the canonical "minus" movement.
	// Test that the Spec.Quantity convention is "outbound writes a
	// negative number" so the ledger SUM(quantity) = batch.on-hand
	// without per-row type-switching at read time.
	t.Parallel()
	mid, bid, pid, tid, actor := freshIDs(t)
	m, err := stockmovement.New(mid, stockmovement.Spec{
		BatchID:             bid,
		ProductID:           pid,
		TenantID:            tid,
		Type:                batch.MovementOutbound,
		Quantity:            -30,
		QuantityOnHandAfter: 70,
		Reason:              "order fulfilment",
		ActorMembershipID:   actor,
	}, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m.Quantity() != -30 {
		t.Fatalf("quantity: %d", m.Quantity())
	}
}

func TestNew_AdjustmentAcceptsAnyNonZero(t *testing.T) {
	t.Parallel()
	for _, q := range []int64{1, -1, 100, -100} {
		mid, bid, pid, tid, actor := freshIDs(t)
		// QuantityOnHandAfter must be >= 0 so we offset to make it valid.
		base := int64(100)
		_, err := stockmovement.New(mid, stockmovement.Spec{
			BatchID:             bid,
			ProductID:           pid,
			TenantID:            tid,
			Type:                batch.MovementAdjustment,
			Quantity:            q,
			QuantityOnHandAfter: base + q,
			Reason:              "adj",
			ActorMembershipID:   actor,
		}, fixedNow)
		if err != nil {
			t.Fatalf("Adjustment qty=%d: %v", q, err)
		}
	}
}

func TestUnmarshalFromDB_DoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	mid, bid, pid, tid, actor := freshIDs(t)
	m := stockmovement.UnmarshalFromDB(stockmovement.Snapshot{
		ID:                  mid,
		BatchID:             bid,
		ProductID:           pid,
		TenantID:            tid,
		Type:                batch.MovementInbound,
		Quantity:            10,
		QuantityOnHandAfter: 10,
		Reason:              "x",
		ActorMembershipID:   actor,
	})
	if len(m.PullEvents()) != 0 {
		t.Fatal("UnmarshalFromDB should NOT emit events")
	}
}

// M2: a movement's reason (500) and source reference (200) are limited in
// CHARACTERS (CHECK on length()); the domain used to count bytes, so a Hindi
// reason of 167 letters was refused. A Devanagari value AT the limit is
// accepted, one character more is refused.
func TestMovement_LimitsCountCharactersNotBytes(t *testing.T) {
	t.Parallel()
	dev := func(n int) string { return strings.Repeat("क", n) }
	for field, c := range map[string]struct {
		max  int
		edit func(*stockmovement.Spec, string)
	}{
		"reason":           {stockmovement.ReasonMaxLength, func(s *stockmovement.Spec, v string) { s.Reason = v }},
		"source_reference": {stockmovement.SourceReferenceMax, func(s *stockmovement.Spec, v string) { s.SourceReference = &v }},
	} {
		mid, bid, pid, tid, actor := freshIDs(t)
		spec := stockmovement.Spec{
			BatchID: bid, ProductID: pid, TenantID: tid, Type: batch.MovementInbound,
			Quantity: 100, QuantityOnHandAfter: 100, Reason: "Initial stock-in", ActorMembershipID: actor,
		}
		c.edit(&spec, dev(c.max))
		if _, err := stockmovement.New(mid, spec, fixedNow); err != nil {
			t.Errorf("%s: %d Devanagari characters (%d bytes) must be accepted: %v", field, c.max, 3*c.max, err)
		}
		c.edit(&spec, dev(c.max+1))
		_, err := stockmovement.New(mid, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, stockmovement.ErrInvalid) || !ok || te.Field != field || te.Unit != textlimit.UnitChars || te.Max != c.max {
			t.Errorf("%s: %d characters must be refused as too long in characters, got %v", field, c.max+1, err)
		}
	}
}

// M1: a movement's reason and source reference refuse U+0000 (422
// validation_failed at the route, naming the field) instead of failing the
// insert as a 500.
func TestMovement_NULInTextIsRefused(t *testing.T) {
	t.Parallel()
	nul := "bad\x00value"
	for field, edit := range map[string]func(*stockmovement.Spec){
		"reason":           func(s *stockmovement.Spec) { s.Reason = nul },
		"source_reference": func(s *stockmovement.Spec) { s.SourceReference = &nul },
	} {
		mid, bid, pid, tid, actor := freshIDs(t)
		spec := stockmovement.Spec{
			BatchID: bid, ProductID: pid, TenantID: tid, Type: batch.MovementInbound,
			Quantity: 100, QuantityOnHandAfter: 100, Reason: "Initial stock-in", ActorMembershipID: actor,
		}
		edit(&spec)
		_, err := stockmovement.New(mid, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, stockmovement.ErrInvalid) || !ok || te.Field != field || !te.NUL {
			t.Fatalf("%s: want ErrInvalid naming the field, got %v", field, err)
		}
	}
}

func TestReversalRow(t *testing.T) {
	t.Parallel()
	mid, bid, pid, tid, actor := freshIDs(t)
	original, _, _, _, _ := freshIDs(t)
	spec := stockmovement.Spec{
		BatchID: bid, ProductID: pid, TenantID: tid, Type: batch.MovementReversal, Quantity: -4,
		Reason: "entered twice", ActorMembershipID: actor,
	}
	_, err := stockmovement.New(mid, spec, fixedNow)
	require.ErrorIs(t, err, stockmovement.ErrInvalid, "a reversal names the movement it reverses")

	spec.ReversesMovementID = original
	m, err := stockmovement.New(mid, spec, fixedNow)
	require.NoError(t, err)
	require.Equal(t, original, m.ReversesMovementID())
	require.ErrorIs(t, m.CheckReversible(), stockmovement.ErrNotReversible, "a reversal is not reversed again")

	spec.Correctable = true
	_, err = stockmovement.New(mid, spec, fixedNow)
	require.ErrorIs(t, err, stockmovement.ErrInvalid)

	spec.ReversesMovementID, spec.Type, spec.Quantity = "", batch.MovementInbound, 4
	m, err = stockmovement.New(mid, spec, fixedNow)
	require.NoError(t, err)
	require.NoError(t, m.CheckReversible())
}
