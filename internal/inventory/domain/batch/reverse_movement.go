package batch

import (
	"fmt"
	"time"
)

// ReverseMovement takes back a movement made in error; quantity is the original ledger row's, signed. It
// corrects the books, so neither the expiry nor a block stops it, except that units never leave a blocked
// batch they were re-batched into. MovementQuarantine is the one set on an expired re-batch.
func (b *Batch) ReverseMovement(original MovementType, quantity int64, now time.Time) error {
	next, err := b.reversedLevels(original, quantity)
	if err != nil {
		return err
	}
	b.commitLevels(next, MovementReversal, now)
	return nil
}

func (b *Batch) reversedLevels(original MovementType, quantity int64) (stockLevels, error) {
	if b.IsBlocked() && (original == MovementRebatchIn || original == MovementQuarantine) {
		return stockLevels{}, fmt.Errorf("%w: batch %s", ErrBlocked, b.batchNumber)
	}
	return b.levels().reversed(original, quantity)
}

func (l stockLevels) reversed(original MovementType, quantity int64) (stockLevels, error) {
	switch original {
	case MovementInbound, MovementRebatchIn, MovementOutbound, MovementRebatchOut, MovementAdjustment:
		l.onHand -= quantity
	case MovementWriteOff:
		l.onHand -= quantity
		l.quarantined -= quantity
	case MovementQuarantine:
		l.quarantined -= quantity
	default:
		return l, fmt.Errorf("%w: a %s movement cannot be reversed", ErrInvalid, original)
	}
	switch {
	case l.quarantined < 0:
		return l, ErrInsufficientQuarantined
	case l.available() < 0:
		return l, fmt.Errorf("%w: the units are no longer free", ErrInsufficientStock)
	}
	return l, nil
}

// ReturnRebatched undoes [Batch.ReceiveRebatched]: the units leave again with the cost they brought in.
func (b *Batch) ReturnRebatched(quantity, cost int64, costKnown bool, now time.Time) error {
	before := b.quantityOnHand
	if err := b.ReverseMovement(MovementRebatchIn, quantity, now); err != nil {
		return err
	}
	if costKnown {
		b.unblendCost(quantity*cost, before)
	}
	return nil
}
