package batch_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// A movement that changes stock on hand is in exactly one ledger column, so closing ties to on hand.
func TestLedgerColumns_CoverEveryMutatingMovement(t *testing.T) {
	t.Parallel()
	all := slices.Concat(batch.LedgerReceived, batch.LedgerIssued, batch.LedgerAdjusted)
	for _, m := range []batch.MovementType{
		batch.MovementInbound, batch.MovementOutbound, batch.MovementAdjustment, batch.MovementReservation,
		batch.MovementRelease, batch.MovementQuarantine, batch.MovementReleaseQuarantine, batch.MovementWriteOff,
		batch.MovementReturnToMaker, batch.MovementPurchaseReversal, batch.MovementRebatchOut, batch.MovementRebatchIn,
		batch.MovementCustomerReturn, batch.MovementCustomerReturnQuarantine,
	} {
		n := 0
		for _, a := range all {
			if a == m {
				n++
			}
		}
		want := 0
		if m.IsMutating() {
			want = 1
		}
		if n != want {
			t.Errorf("%s is in %d columns, want %d", m, n, want)
		}
	}
}
