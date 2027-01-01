package batch_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestBatch_BlockStopsReserveShipReleaseAndRebatch(t *testing.T) {
	t.Parallel()
	b := stocked(t, 10)
	_, _, _, actor := freshIDs(t)
	for m, q := range map[batch.MovementType]int64{batch.MovementReservation: 3, batch.MovementQuarantine: 2} {
		if err := b.ApplyMovement(m, q, fixedNow, fixedNow); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	b.PullEvents()

	if err := b.Block(actor, " maker recall ", fixedNow); err != nil {
		t.Fatalf("Block: %v", err)
	}
	if !b.IsBlocked() || b.BlockReason() != "maker recall" {
		t.Fatalf("blocked = %v, reason %q", b.IsBlocked(), b.BlockReason())
	}
	for _, m := range []batch.MovementType{batch.MovementReservation, batch.MovementOutbound, batch.MovementReleaseQuarantine, batch.MovementRebatchOut} {
		if err := b.ApplyMovement(m, 1, fixedNow, fixedNow); !errors.Is(err, batch.ErrBlocked) {
			t.Errorf("%s on a blocked batch: %v, want ErrBlocked", m, err)
		}
	}
	// A hold is still let go (an order is cancelled), and the units are still set apart.
	for _, m := range []batch.MovementType{batch.MovementRelease, batch.MovementQuarantine} {
		if err := b.ApplyMovement(m, 1, fixedNow, fixedNow); err != nil {
			t.Errorf("%s on a blocked batch: %v", m, err)
		}
	}
	if err := b.Block(actor, "again", fixedNow); !errors.Is(err, batch.ErrBlocked) {
		t.Errorf("second block: %v, want ErrBlocked", err)
	}

	if err := b.Unblock(actor, "maker cleared it", fixedNow); err != nil {
		t.Fatalf("Unblock: %v", err)
	}
	if b.IsBlocked() || b.BlockReason() != "" {
		t.Fatalf("still blocked: %q", b.BlockReason())
	}
	if err := b.ApplyMovement(batch.MovementReservation, 1, fixedNow, fixedNow); err != nil {
		t.Fatalf("reserve after unblock: %v", err)
	}
	events := b.PullEvents()
	if len(events) != 2 {
		t.Fatalf("events = %#v", events)
	}
	if e, ok := events[0].(batch.BlockedEvent); !ok || e.Reason != "maker recall" || e.ActorID != actor {
		t.Errorf("first event = %#v", events[0])
	}
	if e, ok := events[1].(batch.UnblockedEvent); !ok || e.Reason != "maker cleared it" {
		t.Errorf("second event = %#v", events[1])
	}
}

func TestBatch_BlockNeedsAReasonAndUnblockABlock(t *testing.T) {
	t.Parallel()
	b := stocked(t, 1)
	_, _, _, actor := freshIDs(t)
	if err := b.Block(actor, "  ", fixedNow); !errors.Is(err, batch.ErrInvalid) {
		t.Errorf("block without a reason: %v", err)
	}
	if err := b.Unblock(actor, "why", fixedNow); !errors.Is(err, batch.ErrNotBlocked) {
		t.Errorf("unblock of a batch not blocked: %v", err)
	}
}

func TestBatch_BlockedFreeUnitsAreUnsellable(t *testing.T) {
	t.Parallel()
	b := stocked(t, 10)
	_, _, _, actor := freshIDs(t)
	if err := b.Block(actor, "recall", fixedNow); err != nil {
		t.Fatalf("Block: %v", err)
	}
	if got := b.Buckets(true); got.Available != 0 || got.Unsellable != 10 {
		t.Errorf("buckets = %+v", got)
	}
}
