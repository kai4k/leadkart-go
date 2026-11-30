package command

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// inboundStep is the ONE "build a batch with its inbound stock" step of Inventory. Adding a batch by
// hand (AddBatch, with opening stock) and receiving purchased stock (ReceivePurchasedStock) both build
// through it, so every rule of a new batch holds on both paths: the manufacture date is not in the
// future on the company business day, the batch spec is valid, an expired batch takes no stock, and the
// inbound ledger row carries the quantity on hand after it. It writes nothing: the caller persists the
// batch and the movement in its own transaction, so a refusal leaves the database untouched.
type inboundStep struct {
	newBatchID    func() batch.ID
	newMovementID func() stockmovement.ID
}

// inboundLine is what one inbound movement records on the ledger.
type inboundLine struct {
	Actor           membership.ID
	Quantity        int64
	Reason          string
	SourceReference *string
}

// checkManufactureDate refuses a manufacture date after the company business day (a timestamp later
// today, UTC, is not tomorrow, whatever its time of day): batch.ErrManufactureDateInFuture.
func checkManufactureDate(mfg time.Time, w sellability.Window) error {
	if expiry.BusinessDay(mfg, w.OffsetMinutes).After(w.Today) {
		return fmt.Errorf("%w: manufacture_date %s", batch.ErrManufactureDateInFuture, mfg.Format(time.DateOnly))
	}
	return nil
}

// newBatch builds a batch of p from spec and, when in.Quantity > 0, applies the inbound and returns its
// ledger row (nil otherwise). Refusals: batch.ErrManufactureDateInFuture, batch.ErrInvalid,
// batch.ErrExpired.
func (s inboundStep) newBatch(p *product.Product, spec batch.Spec, in inboundLine, now time.Time, w sellability.Window) (*batch.Batch, *stockmovement.Movement, error) {
	if err := checkManufactureDate(spec.ManufactureDate, w); err != nil {
		return nil, nil, err
	}
	b, err := batch.New(s.newBatchID(), p.ID(), p.TenantID(), in.Actor, spec, now)
	if err != nil {
		return nil, nil, fmt.Errorf("construct batch: %w", err)
	}
	if in.Quantity == 0 {
		return b, nil, nil
	}
	if err := b.ApplyMovement(batch.MovementInbound, in.Quantity, now, w.Today); err != nil {
		return nil, nil, fmt.Errorf("opening stock: %w", err)
	}
	m, err := s.movement(b, in, now)
	if err != nil {
		return nil, nil, err
	}
	return b, m, nil
}

// movement is the inbound ledger row of in on b, after the movement was applied to b.
func (s inboundStep) movement(b *batch.Batch, in inboundLine, now time.Time) (*stockmovement.Movement, error) {
	m, err := stockmovement.New(s.newMovementID(), stockmovement.Spec{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: b.TenantID(), Type: batch.MovementInbound,
		Quantity: in.Quantity, QuantityOnHandAfter: b.QuantityOnHand(), Reason: in.Reason,
		ActorMembershipID: in.Actor, SourceReference: in.SourceReference,
	}, now)
	if err != nil {
		return nil, fmt.Errorf("construct inbound movement: %w", err)
	}
	return m, nil
}
