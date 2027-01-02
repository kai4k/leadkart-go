package batch_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestReverseMovement(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                string
		original            batch.MovementType
		quantity            int64
		onHand, quarantined int64
		wantHand, wantQuar  int64
		wantErr             error
		expired, blocked    bool
	}{
		{name: "stock in leaves", original: batch.MovementInbound, quantity: 4, onHand: 10, wantHand: 6},
		{name: "stock in already used", original: batch.MovementInbound, quantity: 4, onHand: 10, quarantined: 8, wantHand: 10, wantQuar: 8, wantErr: batch.ErrInsufficientStock},
		{name: "stock out returns even past expiry", original: batch.MovementOutbound, quantity: -4, onHand: 1, wantHand: 5, expired: true},
		{name: "count up is taken back", original: batch.MovementAdjustment, quantity: 3, onHand: 10, wantHand: 7},
		{name: "count down is put back", original: batch.MovementAdjustment, quantity: -3, onHand: 10, wantHand: 13},
		{name: "count up cannot take held units", original: batch.MovementAdjustment, quantity: 3, onHand: 10, quarantined: 9, wantHand: 10, wantQuar: 9, wantErr: batch.ErrInsufficientStock},
		{name: "write-off returns to quarantine", original: batch.MovementWriteOff, quantity: -2, onHand: 5, quarantined: 1, wantHand: 7, wantQuar: 3},
		{name: "rebatch out returns", original: batch.MovementRebatchOut, quantity: -2, onHand: 5, wantHand: 7},
		{name: "rebatch in leaves", original: batch.MovementRebatchIn, quantity: 2, onHand: 5, wantHand: 3},
		{name: "rebatch quarantine lifts even past expiry", original: batch.MovementQuarantine, quantity: 2, onHand: 5, quarantined: 2, wantHand: 5, expired: true},
		{name: "units of a recalled batch stay", original: batch.MovementRebatchIn, quantity: 2, onHand: 5, wantHand: 5, wantErr: batch.ErrBlocked, blocked: true},
		{name: "a sale's reservation has no reversal", original: batch.MovementReservation, quantity: 1, onHand: 5, wantHand: 5, wantErr: batch.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expiry := now.AddDate(1, 0, 0)
			if tc.expired {
				expiry = now.AddDate(-1, 0, 0)
			}
			var blockedAt time.Time
			if tc.blocked {
				blockedAt = now
			}
			b := batch.UnmarshalFromDB(batch.Snapshot{ID: "b", TenantID: tenancy.ID("t"), BatchNumber: "B1", ExpiryDate: expiry, BlockedAt: blockedAt, QuantityOnHand: tc.onHand, QuantityQuarantined: tc.quarantined})
			err := b.ReverseMovement(tc.original, tc.quantity, now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if b.QuantityOnHand() != tc.wantHand || b.QuantityQuarantined() != tc.wantQuar {
				t.Fatalf("on hand %d quarantined %d, want %d %d", b.QuantityOnHand(), b.QuantityQuarantined(), tc.wantHand, tc.wantQuar)
			}
		})
	}
}

// Units re-batched in at 300 leave again at 300, so the average is what it was before them.
func TestReturnRebatchedTakesItsCostOut(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	b := batch.UnmarshalFromDB(batch.Snapshot{ID: "b", TenantID: tenancy.ID("t"), BatchNumber: "B1", ExpiryDate: now.AddDate(1, 0, 0), QuantityOnHand: 10, PurchasePricePaise: new(int64(100))})
	if _, err := b.ReceiveRebatched(10, 300, true, now, now); err != nil {
		t.Fatal(err)
	}
	if err := b.ReturnRebatched(10, 300, true, now); err != nil {
		t.Fatal(err)
	}
	price, _ := b.PurchasePricePaise()
	if b.QuantityOnHand() != 10 || price != 100 {
		t.Fatalf("on hand %d at %d, want 10 at 100", b.QuantityOnHand(), price)
	}
}
