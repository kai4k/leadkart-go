package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

// ShipOrderStockCommand realises an order's hold as a physical shipment when the goods leave
// (ADR 0072): for every holding batch it releases the hold AND ships the units out, so
// reserved-q and on-hand-q, with both movement rows. After the shipment the order's
// outstanding hold is zero.
type ShipOrderStockCommand struct {
	TenantID          tenant.ID
	OrderID           string
	ActorMembershipID membership.ID
	// Expected is what the order confirmed, per product (required). The hold read under the
	// batch locks must equal it, product by product, or nothing ships.
	Expected []ProductQuantity
}

// ShipOrderStockResult reports across how many batches the order shipped.
type ShipOrderStockResult struct {
	BatchCount int
}

// ShipOrderStockHandler ships an order's hold across all holding batches. It is ONE STEP of
// Dispatch's dispatch transaction and owns no transaction: every repository it calls joins the
// transaction in ctx, and the composition-root bridge refuses a ctx that carries none, so the
// stock cannot move without the order and the consignment note moving with it. (The saga's
// [ShipOrderForDispatchHandler] runs the same [shipStep]; the bridge goes at X4E-6.)
//
// It reads the hold with the shared lock-then-read routine ([lockedOrderHold]), so two
// concurrent runs drain a hold once and never touch another order's hold.
//
// arch-test:idempotency-via-outstanding-ledger — a second shipment of the same order sees an
// empty hold (the first zeroed it) and is refused with [ErrOrderStockNotHeld]; the dispatch
// transaction's note lock makes that case unreachable for one note.
type ShipOrderStockHandler struct {
	step shipStep
}

// NewShipOrderStockHandler wires the handler. newMovementID and the clock are required.
func NewShipOrderStockHandler(batches batch.Repository, movements stockmovement.Repository, ledger ReservationLedger, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) ShipOrderStockHandler {
	if newMovementID == nil {
		panic("command: NewShipOrderStockHandler newMovementID required")
	}
	if now == nil {
		panic("command: NewShipOrderStockHandler now required")
	}
	return ShipOrderStockHandler{step: shipStep{
		batches: batches, movements: movements, ledger: ledger, policy: policy,
		now: now, newMovementID: newMovementID,
	}}
}

// Handle ships the order's outstanding hold. No hold: [ErrOrderStockNotHeld]. A held batch
// past its printed expiry on the company business day: [batch.ErrExpired] (the outbound is
// refused). Either way the caller's transaction rolls back.
func (h ShipOrderStockHandler) Handle(ctx context.Context, cmd ShipOrderStockCommand) (ShipOrderStockResult, error) {
	if cmd.TenantID.IsZero() {
		return ShipOrderStockResult{}, fmt.Errorf("%w: tenant id required", batch.ErrInvalid)
	}
	if cmd.OrderID == "" {
		return ShipOrderStockResult{}, fmt.Errorf("%w: order id required", batch.ErrInvalid)
	}
	if len(cmd.Expected) == 0 {
		return ShipOrderStockResult{}, fmt.Errorf("%w: expected quantities required", batch.ErrInvalid)
	}
	plan, err := h.step.plan(ctx, cmd.TenantID, cmd.OrderID, cmd.Expected)
	if err != nil {
		return ShipOrderStockResult{}, err
	}
	if err := h.step.ship(ctx, cmd.TenantID, cmd.OrderID, cmd.ActorMembershipID, plan); err != nil {
		return ShipOrderStockResult{}, err
	}
	return ShipOrderStockResult{BatchCount: len(plan.holds)}, nil
}

// holdFault is a refusal of the shipment with what it found: the product the hold and the order
// disagree on, the batch past its expiry. It wraps the sentinel, so errors.Is still answers.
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
// batch within its printed expiry on the company business day ([batch.ErrExpired]; a batch with no expiry is
// a [completeness.MissingError]). Refusals are a [*holdFault] where they name a product or batch.
func (s shipStep) plan(ctx context.Context, tenantID tenant.ID, orderID string, expected []ProductQuantity) (shipPlan, error) {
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
	// The shipment is judged on the company business day: units reserved before the
	// printed expiry cannot ship after it.
	w, err := saleWindow(ctx, s.policy, tenantID, s.now())
	if err != nil {
		return shipPlan{}, fmt.Errorf("ship order stock: %w", err)
	}
	for _, o := range outstanding {
		b, err := s.batches.GetByID(ctx, tenantID, o.BatchID)
		if err != nil {
			return shipPlan{}, fmt.Errorf("ship order stock: read batch %s: %w", o.BatchID, err)
		}
		if !b.HasExpiry() {
			// Unreachable through a reservation (one is refused on such a batch), kept as the rule.
			return shipPlan{}, missingExpiry(b)
		}
		if w.IsPastPrintedExpiry(b.ExpiryDate()) {
			return shipPlan{}, &holdFault{err: fmt.Errorf("%w: batch %s", batch.ErrExpired, o.BatchID), productID: o.ProductID.String(), batchID: o.BatchID.String()}
		}
	}
	return shipPlan{holds: outstanding, w: w}, nil
}

// ship releases the hold and ships the units out of every held batch, writing both ledger rows.
func (s shipStep) ship(ctx context.Context, tenantID tenant.ID, orderID string, actor membership.ID, plan shipPlan) error {
	now := s.now()
	ref := orderID
	releaseReason := truncateReason("order shipped (release hold): " + orderID)
	shipReason := truncateReason("order shipped: " + orderID)
	for _, o := range plan.holds {
		var releaseOnHand, shipOnHand int64
		updErr := s.batches.UpdateByID(ctx, tenantID, o.BatchID, func(b *batch.Batch) (bool, error) {
			if !b.HasExpiry() {
				return false, missingExpiry(b)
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
