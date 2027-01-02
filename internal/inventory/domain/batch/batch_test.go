package batch_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/stretchr/testify/require"
	"slices"
	"strings"
	"testing"
	"time"
)

// fixedNow is the deterministic timestamp every batch domain test
// passes to factories + mutators per the clock-injection refactor.
// Chosen to be BEFORE the test fixture's exp = 2028-01-01 so
// IsExpired(fixedNow) is false on a happy-path batch.
var fixedNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func freshIDs(t *testing.T) (batch.ID, product.ID, tenancy.ID, memberid.ID) {
	t.Helper()
	return batch.ID(ids.NewV7().String()),
		product.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String())
}

func farFutureDates() (mfg time.Time, exp time.Time) {
	mfg = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	exp = time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)
	return
}

func validBatchSpec() batch.Spec {
	mfg, exp := farFutureDates()
	return batch.Spec{
		BatchNumber:                "LOT-001",
		ManufactureDate:            mfg,
		ExpiryDate:                 exp,
		ManufacturerName:           "Acme Pharma",
		ManufacturingLicenceNumber: "ML-12345",
		MRPPaise:                   25000,
		PurchasePricePaise:         18000,
	}
}

func freshBatch(t *testing.T) *batch.Batch {
	t.Helper()
	bid, pid, tid, actor := freshIDs(t)
	b, err := batch.New(bid, pid, tid, actor, validBatchSpec(), fixedNow)
	if err != nil {
		t.Fatalf("batch.New: %v", err)
	}
	_ = b.PullEvents()
	return b
}

func TestNew_HappyPath(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	b, err := batch.New(bid, pid, tid, actor, validBatchSpec(), fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if b.ID() != bid || b.ProductID() != pid || b.TenantID() != tid {
		t.Fatalf("ids: %q %q %q", b.ID(), b.ProductID(), b.TenantID())
	}
	if b.BatchNumber() != "LOT-001" {
		t.Fatalf("batch number: %q", b.BatchNumber())
	}
	if b.QuantityOnHand() != 0 {
		t.Fatalf("quantity must default to 0: %d", b.QuantityOnHand())
	}
	if b.Version() != 0 {
		t.Fatalf("version should start at 0: %d", b.Version())
	}
	if mrp, _ := b.MRPPaise(); mrp != 25000 {
		t.Fatalf("mrp: %d", mrp)
	}
	if cost, _ := b.PurchasePricePaise(); cost != 18000 {
		t.Fatalf("cost: %d", cost)
	}
	evs := b.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	added, ok := evs[0].(batch.Registered)
	if !ok {
		t.Fatalf("event type: %T", evs[0])
	}
	if added.ActorID != actor {
		t.Fatalf("actor: got %q want %q", added.ActorID, actor)
	}
}

func TestNew_InvalidInputs(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	mfg, exp := farFutureDates()
	cases := []struct {
		name  string
		mut   func(s *batch.Spec)
		zeroB bool
		zeroP bool
		zeroT bool
		zeroA bool
	}{
		{name: "zero id", zeroB: true},
		{name: "zero product id", zeroP: true},
		{name: "zero tenant id", zeroT: true},
		{name: "zero actor id", zeroA: true},
		{name: "empty batch number", mut: func(s *batch.Spec) { s.BatchNumber = "" }},
		{name: "batch number too long", mut: func(s *batch.Spec) { s.BatchNumber = strings.Repeat("x", 101) }},
		{name: "manufacturer empty", mut: func(s *batch.Spec) { s.ManufacturerName = "" }},
		{name: "manufacturer too long", mut: func(s *batch.Spec) { s.ManufacturerName = strings.Repeat("x", 201) }},
		{name: "manufacturing licence empty", mut: func(s *batch.Spec) { s.ManufacturingLicenceNumber = "" }},
		{name: "manufacturing licence too long", mut: func(s *batch.Spec) { s.ManufacturingLicenceNumber = strings.Repeat("x", 101) }},
		{name: "mrp negative", mut: func(s *batch.Spec) { s.MRPPaise = -1 }},
		{name: "purchase price negative", mut: func(s *batch.Spec) { s.PurchasePricePaise = -1 }},
		{name: "expiry before manufacture", mut: func(s *batch.Spec) {
			s.ManufactureDate = exp
			s.ExpiryDate = mfg
		}},
		{name: "expiry equals manufacture", mut: func(s *batch.Spec) { s.ExpiryDate = s.ManufactureDate }},
		{name: "expiry zero", mut: func(s *batch.Spec) { s.ExpiryDate = time.Time{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := validBatchSpec()
			if tc.mut != nil {
				tc.mut(&spec)
			}
			b := bid
			p := pid
			tn := tid
			a := actor
			if tc.zeroB {
				b = batch.ID("")
			}
			if tc.zeroP {
				p = product.ID("")
			}
			if tc.zeroT {
				tn = tenancy.ID("")
			}
			if tc.zeroA {
				a = memberid.ID("")
			}
			if _, err := batch.New(b, p, tn, a, spec, fixedNow); !errors.Is(err, batch.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestApplyMovement_InboundIncrements(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow); err != nil {
		t.Fatalf("Inbound: %v", err)
	}
	if b.QuantityOnHand() != 100 {
		t.Fatalf("on-hand: %d", b.QuantityOnHand())
	}
	if b.Version() != 1 {
		t.Fatalf("version: %d", b.Version())
	}
}

func TestApplyMovement_OutboundDecrements(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed Inbound: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementOutbound, 30, fixedNow, fixedNow); err != nil {
		t.Fatalf("Outbound: %v", err)
	}
	if b.QuantityOnHand() != 70 {
		t.Fatalf("on-hand: %d", b.QuantityOnHand())
	}
	if b.Version() != 2 {
		t.Fatalf("version: %d", b.Version())
	}
}

func TestApplyMovement_OutboundOverdraftRejected(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 50, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := b.ApplyMovement(batch.MovementOutbound, 51, fixedNow, fixedNow)
	if !errors.Is(err, batch.ErrInsufficientStock) {
		t.Fatalf("want ErrInsufficientStock, got %v", err)
	}
	// On-hand + version unchanged after rejection.
	if b.QuantityOnHand() != 50 {
		t.Fatalf("on-hand should be unchanged: %d", b.QuantityOnHand())
	}
	if b.Version() != 1 {
		t.Fatalf("version unchanged: %d", b.Version())
	}
}

func TestApplyMovement_InboundRejectedAfterExpiry(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	// Expiry already in the past for a freshly-constructed batch.
	mfg := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	exp := time.Date(2022, 1, 31, 0, 0, 0, 0, time.UTC)
	b, err := batch.New(bid, pid, tid, actor, batch.Spec{
		BatchNumber:                "LOT-EXPIRED",
		ManufactureDate:            mfg,
		ExpiryDate:                 exp,
		ManufacturerName:           "Acme",
		ManufacturingLicenceNumber: "ML-1",
		MRPPaise:                   10000,
		PurchasePricePaise:         8000,
	}, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_ = b.PullEvents()
	if err := b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow); !errors.Is(err, batch.ErrExpired) {
		t.Fatalf("want ErrExpired, got %v", err)
	}
	// Outbound from a batch past its printed expiry is refused (disposal is quarantine, then write-off or return to the maker).
	if b.QuantityOnHand() != 0 {
		t.Fatalf("unchanged on-hand: %d", b.QuantityOnHand())
	}
}

func TestApplyMovement_AdjustmentIsSigned(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementAdjustment, -5, fixedNow, fixedNow); err != nil {
		t.Fatalf("neg adj: %v", err)
	}
	if b.QuantityOnHand() != 95 {
		t.Fatalf("on-hand: %d", b.QuantityOnHand())
	}
	if err := b.ApplyMovement(batch.MovementAdjustment, 3, fixedNow, fixedNow); err != nil {
		t.Fatalf("pos adj: %v", err)
	}
	if b.QuantityOnHand() != 98 {
		t.Fatalf("on-hand: %d", b.QuantityOnHand())
	}
}

func TestApplyMovement_ReservationHoldsAvailableWithoutTouchingOnHand(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReservation, 25, fixedNow, fixedNow); err != nil {
		t.Fatalf("reservation: %v", err)
	}
	if b.QuantityOnHand() != 100 {
		t.Fatalf("reservation must NOT mutate on-hand: %d", b.QuantityOnHand())
	}
	if b.QuantityReserved() != 25 {
		t.Fatalf("reservation must raise reserved to 25: %d", b.QuantityReserved())
	}
	if b.AvailableQuantity() != 75 {
		t.Fatalf("available = on-hand − reserved must be 75: %d", b.AvailableQuantity())
	}
	if err := b.ApplyMovement(batch.MovementRelease, 25, fixedNow, fixedNow); err != nil {
		t.Fatalf("release: %v", err)
	}
	if b.QuantityOnHand() != 100 || b.QuantityReserved() != 0 || b.AvailableQuantity() != 100 {
		t.Fatalf("release must restore reserved=0/available=100: on-hand %d reserved %d avail %d",
			b.QuantityOnHand(), b.QuantityReserved(), b.AvailableQuantity())
	}
}

func TestApplyMovement_ReservationRejectsBeyondAvailable(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 30, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReservation, 20, fixedNow, fixedNow); err != nil {
		t.Fatalf("first reservation: %v", err)
	}
	// available is now 10; reserving 11 must fail (oversell guard).
	if err := b.ApplyMovement(batch.MovementReservation, 11, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientAvailable) {
		t.Fatalf("expected ErrInsufficientAvailable, got %v", err)
	}
	// state unchanged after the rejected reservation.
	if b.QuantityReserved() != 20 || b.AvailableQuantity() != 10 {
		t.Fatalf("rejected reservation must not mutate: reserved %d avail %d", b.QuantityReserved(), b.AvailableQuantity())
	}
}

func TestApplyMovement_ReleaseRejectsBeyondReserved(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 50, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow); err != nil {
		t.Fatalf("reservation: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementRelease, 11, fixedNow, fixedNow); !errors.Is(err, batch.ErrReleaseExceedsReserved) {
		t.Fatalf("expected ErrReleaseExceedsReserved, got %v", err)
	}
}

func TestApplyMovement_OutboundCannotShipReservedStock(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 40, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReservation, 30, fixedNow, fixedNow); err != nil {
		t.Fatalf("reservation: %v", err)
	}
	// available is 10; shipping 11 must fail (reserved units are held).
	if err := b.ApplyMovement(batch.MovementOutbound, 11, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientStock) {
		t.Fatalf("expected ErrInsufficientStock, got %v", err)
	}
	// consume path: release then outbound the freed units succeeds.
	if err := b.ApplyMovement(batch.MovementRelease, 30, fixedNow, fixedNow); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementOutbound, 40, fixedNow, fixedNow); err != nil {
		t.Fatalf("outbound after release: %v", err)
	}
	if b.QuantityOnHand() != 0 || b.QuantityReserved() != 0 {
		t.Fatalf("consumed batch must be empty: on-hand %d reserved %d", b.QuantityOnHand(), b.QuantityReserved())
	}
}

func TestApplyMovement_RejectsZeroQuantityForMutatingTypes(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	for _, tp := range []batch.MovementType{batch.MovementInbound, batch.MovementOutbound, batch.MovementAdjustment, batch.MovementReturnToMaker} {
		t.Run(string(tp), func(t *testing.T) {
			t.Parallel()
			if err := b.ApplyMovement(tp, 0, fixedNow, fixedNow); !errors.Is(err, batch.ErrInvalid) {
				t.Fatalf("%v: want ErrInvalid, got %v", tp, err)
			}
		})
	}
}

func TestUnmarshalFromDB_RoundTripsState(t *testing.T) {
	t.Parallel()
	bid, pid, tid, _ := freshIDs(t)
	mfg, exp := farFutureDates()
	b := batch.UnmarshalFromDB(batch.Snapshot{
		ID:                         bid,
		ProductID:                  pid,
		TenantID:                   tid,
		BatchNumber:                "X",
		ManufactureDate:            mfg,
		ExpiryDate:                 exp,
		ManufacturerName:           "Acme",
		ManufacturingLicenceNumber: "ML-1",
		MRPPaise:                   ptr(int64(100)),
		PurchasePricePaise:         ptr(int64(50)),
		QuantityOnHand:             42,
		QuantityReserved:           12,
		Version:                    7,
	})
	if b.QuantityOnHand() != 42 || b.Version() != 7 {
		t.Fatalf("round trip: %d v%d", b.QuantityOnHand(), b.Version())
	}
	if b.QuantityReserved() != 12 || b.AvailableQuantity() != 30 {
		t.Fatalf("reserved round trip: reserved %d avail %d", b.QuantityReserved(), b.AvailableQuantity())
	}
	if len(b.PullEvents()) != 0 {
		t.Fatal("UnmarshalFromDB should NOT emit events")
	}
}

// MARG's "no batch" row (owner, 2026-12-14): an imported batch without a batch number lands incomplete
// with its stock, and nothing of it is reserved or sold until a person sets the number (it is printed on
// every pharma invoice).
func TestImport_BatchWithoutANumberLandsIncompleteAndCannotBeSold(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	b := importedBatch(t, batch.ImportSpec{ExpiryDate: exp, MRPPaise: ptr(int64(5000))})
	require.Empty(t, b.BatchNumber())
	require.False(t, b.HasBatchNumber())
	gaps := b.MissingFields()
	require.Equal(t, "batch_number", gaps[0].Field, "the batch number is the first gap")
	require.Equal(t, []completeness.Action{completeness.ActionSelling, completeness.ActionInvoicing}, gaps[0].Blocks)

	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow), "its stock counts")
	require.ErrorIs(t, b.ApplyMovement(batch.MovementReservation, 1, fixedNow, fixedNow), batch.ErrBatchNumberMissing)
	require.ErrorIs(t, b.ApplyMovement(batch.MovementOutbound, 1, fixedNow, fixedNow), batch.ErrBatchNumberMissing)
	require.NoError(t, b.ApplyMovement(batch.MovementAdjustment, -1, fixedNow, fixedNow), "a count correction is allowed")
	require.NoError(t, b.ApplyMovement(batch.MovementQuarantine, 2, fixedNow, fixedNow), "it may be set apart")
	require.NoError(t, b.ApplyMovement(batch.MovementWriteOff, 1, fixedNow, fixedNow))
	require.Equal(t, int64(8), b.QuantityOnHand())
}

func TestFill_BatchNumberIsFillOnly(t *testing.T) {
	t.Parallel()
	_, _, _, filler := freshIDs(t)
	_, exp := farFutureDates()
	b := importedBatch(t, batch.ImportSpec{ExpiryDate: exp, MRPPaise: ptr(int64(5000))})
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	_ = b.PullEvents()

	require.ErrorIs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("  ")}, fixedNow), batch.ErrInvalid, "a fill never clears")
	require.ErrorIs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr(strings.Repeat("n", 101))}, fixedNow), batch.ErrInvalid)
	require.ErrorIs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("NB\x0024")}, fixedNow), batch.ErrInvalid)
	require.False(t, b.HasBatchNumber(), "a refused fill changes nothing")

	later := fixedNow.Add(1)
	require.NoError(t, b.Fill(filler, batch.Fill{BatchNumber: ptr(" NB24 ")}, later))
	require.Equal(t, "NB24", b.BatchNumber())
	require.NotContains(t, completeness.Fields(b.MissingFields()), "batch_number")
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(batch.FilledEvent)
	require.True(t, ok)
	require.Equal(t, []string{"batch_number"}, ev.Fields)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 1, later, fixedNow), "with its number it can be reserved")

	require.NoError(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("NB24")}, later), "the same number is no change")
	var set *completeness.AlreadySetError
	require.ErrorAs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("NB25")}, later), &set)
	require.Equal(t, []string{"batch_number"}, set.Fields)
}

func TestNew_BatchMadeByHandStillNeedsItsNumber(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	spec := validBatchSpec()
	spec.BatchNumber = " "
	_, err := batch.New(bid, pid, tid, actor, spec, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid)
	_, err = batch.NewImported(bid, pid, tid, actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: strings.Repeat("n", 101)}, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid, "a number over 100 characters is a wrong value, never a missing one")
}

// A batch without its number is named by the import source key it landed under (MARG's
// <item>|<batch>|<expiry>|<mrp>), so a refusal still tells a person which batch to open.
func TestBatch_NameIsTheNumberElseTheSourceKey(t *testing.T) {
	t.Parallel()
	id, pid, tid, actor := freshIDs(t)
	origin := testOrigin()
	origin.SourceKey = "ITEM-1||2027-03|50.00"
	numberless, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, origin, batch.ImportSpec{}, fixedNow)
	require.NoError(t, err)
	require.Equal(t, "ITEM-1||2027-03|50.00", numberless.Name())
	require.Equal(t, "NB24", importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"}).Name())
}

// M2: the batch columns are limited in CHARACTERS (CHECK on length()); the
// domain used to count bytes and refuse valid Hindi. A Devanagari value AT the
// limit is accepted, one character more is refused.
func TestBatch_LimitsCountCharactersNotBytes(t *testing.T) {
	t.Parallel()
	dev := func(n int) string { return strings.Repeat("क", n) }
	for field, c := range map[string]struct {
		max  int
		edit func(*batch.Spec, string)
	}{
		"batch_number":                 {batch.BatchNumberMaxLen, func(s *batch.Spec, v string) { s.BatchNumber = v }},
		"manufacturer_name":            {batch.ManufacturerNameMaxLen, func(s *batch.Spec, v string) { s.ManufacturerName = v }},
		"manufacturing_licence_number": {batch.ManufacturingLicenceMax, func(s *batch.Spec, v string) { s.ManufacturingLicenceNumber = v }},
	} {
		bid, pid, tid, actor := freshIDs(t)
		spec := validBatchSpec()
		c.edit(&spec, dev(c.max))
		if _, err := batch.New(bid, pid, tid, actor, spec, fixedNow); err != nil {
			t.Errorf("%s: %d Devanagari characters (%d bytes) must be accepted: %v", field, c.max, 3*c.max, err)
		}
		c.edit(&spec, dev(c.max+1))
		_, err := batch.New(bid, pid, tid, actor, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, batch.ErrInvalid) || !ok || te.Field != field || te.Unit != textlimit.UnitChars || te.Max != c.max {
			t.Errorf("%s: %d characters must be refused as too long in characters, got %v", field, c.max+1, err)
		}
	}
}

// A blank field is filled (Fill), never corrected: a correction naming one is refused whole.
func TestBatch_Correct_RefusesUnsetFields(t *testing.T) {
	t.Parallel()
	b := importedBatch(t, batch.ImportSpec{})
	_, _, _, actor := freshIDs(t)
	exp := time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)
	mfg := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	text, mrp := "X", int64(100)
	b.PullEvents()

	err := b.Correct(actor, batch.Correction{
		BatchNumber: &text, ManufactureDate: &mfg, ExpiryDate: &exp, MRPPaise: &mrp,
		ManufacturerName: &text, ManufacturingLicenceNumber: &text,
	}, "typed wrong", fixedNow)

	require.ErrorIs(t, err, completeness.ErrNotSet)
	var unset *completeness.NotSetError
	require.ErrorAs(t, err, &unset)
	require.Equal(t, completeness.KindBatch, unset.Kind)
	require.ElementsMatch(t, []string{
		batch.FieldBatchNumber, batch.FieldManufactureDate, batch.FieldExpiryDate, batch.FieldMRP,
		batch.FieldManufacturerName, batch.FieldManufacturingLicenceNumber,
	}, unset.Fields)
	require.Empty(t, b.BatchNumber())
	require.Empty(t, b.PullEvents())
}

// M1: every text field of a batch refuses U+0000 (422 validation_failed at the
// route, naming the field) instead of failing the insert as a 500.
func TestBatch_NULInTextIsRefused(t *testing.T) {
	t.Parallel()
	const nul = "bad\x00value"
	for field, edit := range map[string]func(*batch.Spec){
		"batch_number":                 func(s *batch.Spec) { s.BatchNumber = nul },
		"manufacturer_name":            func(s *batch.Spec) { s.ManufacturerName = nul },
		"manufacturing_licence_number": func(s *batch.Spec) { s.ManufacturingLicenceNumber = nul },
	} {
		bid, pid, tid, actor := freshIDs(t)
		spec := validBatchSpec()
		edit(&spec)
		_, err := batch.New(bid, pid, tid, actor, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, batch.ErrInvalid) || !ok || te.Field != field || !te.NUL {
			t.Fatalf("%s: want ErrInvalid naming the field, got %v", field, err)
		}
	}
}

// A fractional opening stock (MARG's 196.9 strips) is never rounded (owner 2026-12-14, review I-1): the
// batch lands with no stock and the gap opening_stock, which keeps the value as imported, until the
// stock is counted in. Any movement on the batch is that count and ends the gap; the gap blocks nothing
// (a batch with no stock has nothing to sell).
func TestImport_AFractionalOpeningStockIsAGapUntilAnyMovement(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	spec := batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, MRPPaise: ptr(int64(5000)), PurchasePricePaise: ptr(int64(4000)),
		ManufacturerName: "Maker", ManufacturingLicenceNumber: "ML-1", OpeningStockPending: " 196.9 "}
	for _, tc := range []struct {
		name     string
		movement batch.MovementType
		qty      int64
	}{
		{"an inbound", batch.MovementInbound, 196},
		{"an adjustment", batch.MovementAdjustment, 197},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := importedBatch(t, spec)
			require.Equal(t, "196.9", b.OpeningStockPending())
			require.Equal(t, []completeness.Gap{completeness.GapOf(completeness.KindBatch, batch.FieldOpeningStock)}, b.MissingFields(),
				"the only gap, and it blocks nothing")
			require.Empty(t, b.MissingFields()[0].Blocks)
			require.Zero(t, b.QuantityOnHand(), "never rounded")

			require.NoError(t, b.ApplyMovement(tc.movement, tc.qty, fixedNow, fixedNow))
			require.Empty(t, b.OpeningStockPending())
			require.Empty(t, b.MissingFields())
		})
	}
}

func TestImport_AFailedMovementKeepsTheOpeningStockGap(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, OpeningStockPending: "2.5"})
	require.Error(t, b.ApplyMovement(batch.MovementAdjustment, -1, fixedNow, fixedNow), "below zero")
	require.Equal(t, "2.5", b.OpeningStockPending())
}

func TestImport_OpeningStockPendingIsBounded(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	id, pid, tid, actor := freshIDs(t)
	_, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, testOrigin(),
		batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, OpeningStockPending: strings.Repeat("9", batch.OpeningStockPendingMaxLen+1)}, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid)
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, OpeningStockPending: "   "})
	require.Empty(t, b.OpeningStockPending(), "blank is no gap")
	require.NotContains(t, completeness.Fields(b.MissingFields()), batch.FieldOpeningStock)
}

// testOrigin is the provenance of one imported record: a fresh import and a source key of its own.
func testOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}

func stocked(t *testing.T, qty int64) *batch.Batch {
	t.Helper()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, qty, fixedNow, fixedNow); err != nil {
		t.Fatalf("inbound: %v", err)
	}
	return b
}

func TestNew_ExpiryMustBeTheLastDayOfAMonth(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	spec := validBatchSpec()
	spec.ExpiryDate = time.Date(2028, 1, 30, 0, 0, 0, 0, time.UTC)
	if _, err := batch.New(bid, pid, tid, actor, spec, fixedNow); !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("a mid-month expiry must be refused: %v", err)
	}
	spec.ExpiryDate = time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC) // leap February
	if _, err := batch.New(bid, pid, tid, actor, spec, fixedNow); err != nil {
		t.Fatalf("29 Feb 2028 is a month end: %v", err)
	}
}

func TestQuarantine_SetsFreeUnitsApartAndTheyAreNeverAvailable(t *testing.T) {
	t.Parallel()
	b := stocked(t, 100)
	if err := b.ApplyMovement(batch.MovementReservation, 30, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	// 70 are free; 80 is more than free.
	if err := b.ApplyMovement(batch.MovementQuarantine, 80, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientFree) {
		t.Fatalf("quarantining reserved units: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementQuarantine, 20, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	if b.QuantityOnHand() != 100 || b.QuantityQuarantined() != 20 || b.AvailableQuantity() != 50 {
		t.Fatalf("on-hand %d quarantined %d available %d", b.QuantityOnHand(), b.QuantityQuarantined(), b.AvailableQuantity())
	}
	// Quarantined units cannot be reserved, shipped or adjusted away.
	if err := b.ApplyMovement(batch.MovementReservation, 51, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientAvailable) {
		t.Fatalf("reserving quarantined units: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementOutbound, 51, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientStock) {
		t.Fatalf("shipping quarantined units: %v", err)
	}
	// An adjustment down cannot drop on-hand below the held (reserved + quarantined) units: 100 - 60 = 40 < 50.
	if err := b.ApplyMovement(batch.MovementAdjustment, -60, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientStock) {
		t.Fatalf("adjusting away held units: %v", err)
	}
}

func TestQuarantine_FiveBucketsAlwaysSumToOnHand(t *testing.T) {
	t.Parallel()
	b := stocked(t, 100)
	if err := b.ApplyMovement(batch.MovementReservation, 30, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyMovement(batch.MovementQuarantine, 20, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	for _, sellable := range []bool{true, false} {
		bk := b.Buckets(sellable)
		if bk.OnHand != bk.Reserved+bk.Available+bk.Unsellable+bk.Quarantined {
			t.Fatalf("sellable=%v: buckets %+v do not sum to on-hand", sellable, bk)
		}
		if sellable && (bk.Available != 50 || bk.Unsellable != 0) || !sellable && (bk.Available != 0 || bk.Unsellable != 50) {
			t.Fatalf("sellable=%v: %+v", sellable, bk)
		}
	}
}

func TestWriteOff_RemovesQuarantinedUnitsAndKeepsTheRow(t *testing.T) {
	t.Parallel()
	b := stocked(t, 50)
	if err := b.ApplyMovement(batch.MovementWriteOff, 5, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientQuarantined) {
		t.Fatalf("writing off units that are not set apart: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementQuarantine, 10, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyMovement(batch.MovementWriteOff, 4, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	if b.QuantityOnHand() != 46 || b.QuantityQuarantined() != 6 {
		t.Fatalf("on-hand %d quarantined %d: a write-off is a state change, never a delete", b.QuantityOnHand(), b.QuantityQuarantined())
	}
	if !batch.MovementWriteOff.IsMutating() {
		t.Fatal("a write-off changes on-hand")
	}
}

// Stock past its PRINTED expiry can only stay apart, go back or be written off:
// it cannot be released back to free stock or received into the batch.
func TestPastPrintedExpiry_OnlyQuarantineAndWriteOffRemain(t *testing.T) {
	t.Parallel()
	b := stocked(t, 20)
	if err := b.ApplyMovement(batch.MovementQuarantine, 8, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	// Business day after the printed month (batch expiry 31 Jan 2028).
	after := time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := b.ApplyMovement(batch.MovementReleaseQuarantine, 8, after, after); !errors.Is(err, batch.ErrExpired) {
		t.Fatalf("releasing quarantine past the printed expiry: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementInbound, 5, after, after); !errors.Is(err, batch.ErrExpired) {
		t.Fatalf("receiving into an expired batch: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementQuarantine, 12, after, after); err != nil {
		t.Fatalf("setting expired stock apart must stay possible: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementWriteOff, 20, after, after); err != nil {
		t.Fatalf("writing expired stock off must stay possible: %v", err)
	}
	// On the last day of the printed month everything still works.
	b2 := stocked(t, 5)
	lastDay := time.Date(2028, 1, 31, 23, 59, 0, 0, time.UTC)
	if err := b2.ApplyMovement(batch.MovementInbound, 1, lastDay, lastDay); err != nil {
		t.Fatalf("inbound on the last day of the printed month: %v", err)
	}
}

// Review B2/B3: nothing leaves as a sale or shipment past the PRINTED expiry, whoever
// calls: not an outbound, and not units that were reserved before the expiry.
func TestOutbound_PastThePrintedExpiryIsRefusedEvenForReservedUnits(t *testing.T) {
	t.Parallel()
	b := stocked(t, 20)
	if err := b.ApplyMovement(batch.MovementReservation, 8, fixedNow, fixedNow); err != nil {
		t.Fatal(err)
	}
	after := time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC) // the batch prints 01/2028
	if err := b.ApplyMovement(batch.MovementOutbound, 3, after, after); !errors.Is(err, batch.ErrExpired) {
		t.Fatalf("an outbound past the printed expiry: %v", err)
	}
	// The consume path: release the hold, then ship. The shipment is the refused half.
	if err := b.ApplyMovement(batch.MovementRelease, 8, after, after); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyMovement(batch.MovementOutbound, 8, after, after); !errors.Is(err, batch.ErrExpired) {
		t.Fatalf("shipping released units past the printed expiry: %v", err)
	}
	// On the last day of the printed month it still ships.
	if err := stocked(t, 5).ApplyMovement(batch.MovementOutbound, 5, fixedNow, time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("outbound on the last day of the printed month: %v", err)
	}
}

func TestReturnToMaker_TakesQuarantinedUnitsOutAndIsAllowedPastExpiry(t *testing.T) {
	t.Parallel()
	b := stocked(t, 30)
	after := time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := b.ApplyMovement(batch.MovementReturnToMaker, 5, after, after); !errors.Is(err, batch.ErrInsufficientQuarantined) {
		t.Fatalf("returning units that are not set apart: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementQuarantine, 12, after, after); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyMovement(batch.MovementReturnToMaker, 7, after, after); err != nil {
		t.Fatalf("return to the maker past expiry: %v", err)
	}
	if b.QuantityOnHand() != 23 || b.QuantityQuarantined() != 5 {
		t.Fatalf("on-hand %d quarantined %d", b.QuantityOnHand(), b.QuantityQuarantined())
	}
	if !batch.MovementReturnToMaker.IsValid() || !batch.MovementReturnToMaker.IsMutating() {
		t.Fatal("return_to_maker is a real, on-hand-changing movement type")
	}
	if err := b.ApplyMovement(batch.MovementReturnToMaker, 6, after, after); !errors.Is(err, batch.ErrInsufficientQuarantined) {
		t.Fatalf("returning more than is set apart: %v", err)
	}
}

func TestApplyMovement_PurchaseReversalTakesOnlyFreeUnits(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	if err := b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReservation, 25, fixedNow, fixedNow); err != nil {
		t.Fatalf("reservation: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementPurchaseReversal, 76, fixedNow, fixedNow); !errors.Is(err, batch.ErrInsufficientStock) {
		t.Fatalf("reserved units are not free: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementPurchaseReversal, 75, fixedNow, fixedNow); err != nil || b.QuantityOnHand() != 25 {
		t.Fatalf("reversal: on-hand %d, %v", b.QuantityOnHand(), err)
	}
}

// A cancelled receipt's units leave with the value they came in at, not at the blended average.
func TestReversePurchase_TakesItsValueOutOfTheAverage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ qty, value, wantCost int64 }{
		"the second receipt":            {10, 2000, 100},
		"part of it":                    {5, 1000, 133},
		"free goods carried no value":   {10, 0, 300},
		"more value than the stock has": {10, 3001, 150},
		"every unit":                    {20, 3000, 150},
	} {
		b := freshBatch(t)
		require.NoError(t, b.ReceivePurchase(10, 100, fixedNow, fixedNow))
		require.NoError(t, b.ReceivePurchase(10, 200, fixedNow, fixedNow))
		require.NoError(t, b.ReversePurchase(tc.qty, tc.value, fixedNow), name)
		cost, known := b.PurchasePricePaise()
		require.True(t, known, name)
		require.Equal(t, tc.wantCost, cost, name)
		require.Equal(t, 20-tc.qty, b.QuantityOnHand(), name)
	}
	b := freshBatch(t)
	require.ErrorIs(t, b.ReversePurchase(1, 100, fixedNow), batch.ErrInsufficientStock)
}

// PBI-23: only free units leave in a re-batch, and units arriving past expiry are quarantined.
func TestRebatch_OnlyFreeUnitsLeaveAndExpiredArrivalsAreQuarantined(t *testing.T) {
	t.Parallel()
	from := stocked(t, 10)
	require.NoError(t, from.ApplyMovement(batch.MovementQuarantine, 4, fixedNow, fixedNow))
	require.ErrorIs(t, from.ApplyMovement(batch.MovementRebatchOut, 7, fixedNow, fixedNow), batch.ErrInsufficientFree)

	to := freshBatch(t)
	_, expiry := farFutureDates()
	quarantined, err := to.ReceiveRebatched(6, 100, true, fixedNow, expiry.AddDate(0, 0, 1))
	require.NoError(t, err)
	require.True(t, quarantined)
	require.EqualValues(t, 6, to.QuantityQuarantined())
}

// A cancelled debit note's units come back set apart, past expiry too.
func TestMakerReturnReversal_ComesBackQuarantined(t *testing.T) {
	t.Parallel()
	b := stocked(t, 30)
	after := time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := b.ApplyMovement(batch.MovementMakerReturnReversal, 7, after, after); err != nil {
		t.Fatal(err)
	}
	if b.QuantityOnHand() != 37 || b.QuantityQuarantined() != 7 {
		t.Fatalf("on-hand %d quarantined %d", b.QuantityOnHand(), b.QuantityQuarantined())
	}
	if !batch.MovementMakerReturnReversal.IsValid() || !batch.MovementMakerReturnReversal.IsMutating() ||
		!slices.Contains(batch.LedgerReceived, batch.MovementMakerReturnReversal) {
		t.Fatal("it is a receipt of the stock ledger")
	}
}
