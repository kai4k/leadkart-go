package batch

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrBlocked — the batch is blocked (recall), so none of its units is reserved, shipped, released from
// quarantine or moved to another batch, and it is not blocked a second time.
var ErrBlocked = errs.New(errs.KindConflict, "batch", "batch is blocked")

// ErrNotBlocked — an unblock of a batch that is not blocked.
var ErrNotBlocked = errs.New(errs.KindConflict, "batch", "batch is not blocked")

// IsBlocked reports whether the batch is blocked.
func (b *Batch) IsBlocked() bool { return !b.blockedAt.IsZero() }

// BlockedAt is when the batch was blocked; the zero time while it is not.
func (b *Batch) BlockedAt() time.Time { return b.blockedAt }

// BlockReason is why the batch is blocked; "" while it is not.
func (b *Batch) BlockReason() string { return b.blockReason }

// Block stops all of the batch, the units already held for orders too. Records [BlockedEvent].
func (b *Batch) Block(actorID memberid.ID, reason string, now time.Time) error {
	reason, err := blockInput(actorID, reason)
	if err != nil {
		return err
	}
	if b.IsBlocked() {
		return fmt.Errorf("%w: batch %s", ErrBlocked, b.id)
	}
	b.blockedAt, b.blockReason = now.UTC(), reason
	b.version++
	b.updatedAt = now.UTC()
	b.recordEvent(BlockedEvent{BatchID: b.id, ProductID: b.productID, TenantID: b.tenantID, ActorID: actorID, Reason: reason, At: b.updatedAt})
	return nil
}

// Unblock lifts [Batch.Block]. Records [UnblockedEvent].
func (b *Batch) Unblock(actorID memberid.ID, reason string, now time.Time) error {
	reason, err := blockInput(actorID, reason)
	if err != nil {
		return err
	}
	if !b.IsBlocked() {
		return fmt.Errorf("%w: batch %s", ErrNotBlocked, b.id)
	}
	b.blockedAt, b.blockReason = time.Time{}, ""
	b.version++
	b.updatedAt = now.UTC()
	b.recordEvent(UnblockedEvent{BatchID: b.id, ProductID: b.productID, TenantID: b.tenantID, ActorID: actorID, Reason: reason, At: b.updatedAt})
	return nil
}

func blockInput(actorID memberid.ID, reason string) (string, error) {
	if actorID.IsZero() {
		return "", fmt.Errorf("%w: actorID required", ErrInvalid)
	}
	reason, err := textlimit.CorrectionReason(reason)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return reason, nil
}

// stoppedByBlock reports whether a blocked batch refuses the movement. Release stays allowed, so an
// order holding the stock can still be cancelled; set-apart, write-off and return stay allowed too.
func stoppedByBlock(movement MovementType) bool {
	return sells(movement) || movement == MovementReleaseQuarantine || movement == MovementRebatchOut
}
