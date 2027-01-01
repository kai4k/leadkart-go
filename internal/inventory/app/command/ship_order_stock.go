package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// ErrOrderStockNotHeld is returned when an order holds no stock at the moment goods leave
// for it: goods never leave without a deduction, so the shipment is refused rather than
// recorded as a no-op.
var ErrOrderStockNotHeld = errors.New("inventory: the order holds no stock to ship")

// ErrOrderStockMismatch is returned when, for some product, the order's outstanding hold is not
// EQUAL to the quantity the order confirmed: less (a lost or partial reservation) or more (a
// reservation applied twice) than ordered. Goods leave only for what was ordered.
var ErrOrderStockMismatch = errors.New("inventory: the order's hold does not equal its confirmed quantity")

// ProductQuantity is a quantity of one product.
type ProductQuantity struct {
	ProductID string
	Quantity  int64
}

// holdFault is a refusal of the shipment with what it found: the product the hold and the order
// disagree on, the batch no longer sellable. It wraps the sentinel, so errors.Is still answers.
type holdFault struct {
	err       error
	productID string
	batchID   string
}

func (f *holdFault) Error() string { return f.err.Error() }
func (f *holdFault) Unwrap() error { return f.err }

// shipStep is the one shipment of an order's hold, in two phases the caller keeps apart: [shipStep.plan]
// reads and judges everything (it writes nothing, so a refusal leaves the database untouched), then
// [shipStep.ship] writes.
type shipStep struct {
	batches       batch.Repository
	movements     stockmovement.Repository
	ledger        ReservationLedger
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// shipPlan is a judged shipment: the hold, per batch in batch-id order, and the expiry rule it was judged by.
type shipPlan struct {
	holds []stockmovement.OutstandingReservation
	w     batch.SaleWindow
}

// plan locks the batches, THEN reads the hold (see lockedOrderHold), and judges it: held at all
// ([ErrOrderStockNotHeld]), equal to what the order confirmed ([ErrOrderStockMismatch]), and every held
// batch still sellable on the company business day ([batch.ErrExpired]: nothing ships inside the no-sale window
// before the printed expiry; a batch with no expiry is a [completeness.MissingError]). Refusals are a [*holdFault] where they name a product or batch.
func (s shipStep) plan(ctx context.Context, tenantID tenancy.ID, orderID string, expected []ProductQuantity) (shipPlan, error) {
	outstanding, err := lockedOrderHold(ctx, s.batches, s.ledger, tenantID, orderID)
	if err != nil {
		return shipPlan{}, fmt.Errorf("ship order stock: %w", err)
	}
	if len(outstanding) == 0 {
		return shipPlan{}, ErrOrderStockNotHeld
	}
	if err := holdEqualsConfirmed(outstanding, expected); err != nil {
		return shipPlan{}, err
	}
	// The shipment is judged on the company business day: units reserved while the batch was
	// sellable cannot ship once it is not.
	w, err := saleWindow(ctx, s.policy, tenantID, s.now())
	if err != nil {
		return shipPlan{}, fmt.Errorf("ship order stock: %w", err)
	}
	for _, o := range outstanding {
		b, err := s.batches.GetByID(ctx, tenantID, o.BatchID)
		if err != nil {
			return shipPlan{}, fmt.Errorf("ship order stock: read batch %s: %w", o.BatchID, err)
		}
		if gap := missingToSell(b); gap != nil {
			// Unreachable through a reservation (one is refused on such a batch), kept as the rule.
			return shipPlan{}, gap
		}
		// A blocked batch answers as stock that may no longer be sold: pick another, or cancel.
		if b.IsBlocked() {
			return shipPlan{}, &holdFault{err: fmt.Errorf("%w: batch %s", batch.ErrBlocked, o.BatchID), productID: o.ProductID.String(), batchID: o.BatchID.String()}
		}
		if !w.IsSellable(b.ExpiryDate()) {
			return shipPlan{}, &holdFault{err: fmt.Errorf("%w: batch %s", batch.ErrExpired, o.BatchID), productID: o.ProductID.String(), batchID: o.BatchID.String()}
		}
	}
	return shipPlan{holds: outstanding, w: w}, nil
}

// ship releases the hold and ships the units out of every held batch, writing both ledger rows.
func (s shipStep) ship(ctx context.Context, tenantID tenancy.ID, orderID string, actor memberid.ID, plan shipPlan) error {
	now := s.now()
	ref := orderID
	releaseReason := truncateReason("order shipped (release hold): " + orderID)
	shipReason := truncateReason("order shipped: " + orderID)
	for _, o := range plan.holds {
		var releaseOnHand, shipOnHand int64
		updErr := s.batches.UpdateByID(ctx, tenantID, o.BatchID, func(b *batch.Batch) (bool, error) {
			if gap := missingToSell(b); gap != nil {
				return false, gap
			}
			if merr := b.ApplyMovement(batch.MovementRelease, o.Quantity, now, plan.w.Today); merr != nil {
				return false, merr
			}
			releaseOnHand = b.QuantityOnHand() // unchanged by release
			if merr := b.ApplyMovement(batch.MovementOutbound, o.Quantity, now, plan.w.Today); merr != nil {
				return false, merr
			}
			shipOnHand = b.QuantityOnHand() // reduced by outbound
			return true, nil
		})
		if updErr != nil {
			return fmt.Errorf("ship order stock: ship batch %s: %w", o.BatchID, updErr)
		}
		// Two ledger rows: the released hold, then the physical outbound.
		rel, merr := stockmovement.New(s.newMovementID(), stockmovement.Spec{
			BatchID:             o.BatchID,
			ProductID:           o.ProductID,
			TenantID:            tenantID,
			Type:                batch.MovementRelease,
			Quantity:            o.Quantity,
			QuantityOnHandAfter: releaseOnHand,
			Reason:              releaseReason,
			ActorMembershipID:   actor,
			SourceReference:     &ref,
		}, now)
		if merr != nil {
			return fmt.Errorf("ship order stock: construct release: %w", merr)
		}
		if aerr := s.movements.Add(ctx, rel); aerr != nil {
			return fmt.Errorf("ship order stock: persist release: %w", aerr)
		}
		out, merr := stockmovement.New(s.newMovementID(), stockmovement.Spec{
			BatchID:             o.BatchID,
			ProductID:           o.ProductID,
			TenantID:            tenantID,
			Type:                batch.MovementOutbound,
			Quantity:            signedQuantityForType(batch.MovementOutbound, o.Quantity),
			QuantityOnHandAfter: shipOnHand,
			Reason:              shipReason,
			ActorMembershipID:   actor,
			SourceReference:     &ref,
		}, now)
		if merr != nil {
			return fmt.Errorf("ship order stock: construct outbound: %w", merr)
		}
		if aerr := s.movements.Add(ctx, out); aerr != nil {
			return fmt.Errorf("ship order stock: persist outbound: %w", aerr)
		}
	}
	return nil
}

// holdEqualsConfirmed compares the hold (summed per product over its batches) with what the
// order confirmed (summed per product over its lines): every product on either side must be on
// both with the same quantity.
func holdEqualsConfirmed(held []stockmovement.OutstandingReservation, expected []ProductQuantity) error {
	want := map[string]int64{}
	for _, e := range expected {
		want[e.ProductID] += e.Quantity
	}
	have := map[string]int64{}
	for _, h := range held {
		have[string(h.ProductID)] += h.Quantity
	}
	for p, w := range want {
		if have[p] != w {
			return &holdFault{err: fmt.Errorf("%w: product %s holds %d, confirmed %d", ErrOrderStockMismatch, p, have[p], w), productID: p}
		}
	}
	for p, h := range have {
		if _, ok := want[p]; !ok {
			return &holdFault{err: fmt.Errorf("%w: product %s holds %d, not on the order", ErrOrderStockMismatch, p, h), productID: p}
		}
	}
	return nil
}
