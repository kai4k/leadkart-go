package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// The three stock steps are private to the saga handlers (no exported handler is a step of another
// module's transaction). These wrappers let the step tests drive one step on its own, without the
// request ledger and the outbox the saga handlers add. They compile into the test binary only.

// ReceivePurchasedStockHandler runs the receipt step for one line.
type ReceivePurchasedStockHandler struct{ step receiveStep }

// NewReceivePurchasedStockHandler wires the receipt step.
func NewReceivePurchasedStockHandler(products product.Repository, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, now func() time.Time, newBatchID func() batch.ID, newMovementID func() stockmovement.ID) ReceivePurchasedStockHandler {
	return ReceivePurchasedStockHandler{step: receiveStep{products: products, batches: batches, movements: movements, policy: policy,
		now: now, inbound: inboundStep{newBatchID: newBatchID, newMovementID: newMovementID}}}
}

// Handle judges one line ([receiving.JudgeLine]) and writes it, as the saga does for every line.
func (h ReceivePurchasedStockHandler) Handle(ctx context.Context, cmd ReceivePurchasedStockCommand) (ReceivePurchasedStockResult, error) {
	if cmd.TenantID.IsZero() {
		return ReceivePurchasedStockResult{}, fmt.Errorf("%w: tenant id required", batch.ErrInvalid)
	}
	if cmd.Quantity <= 0 {
		return ReceivePurchasedStockResult{}, fmt.Errorf("%w: quantity must be > 0 (got %d)", batch.ErrInvalid, cmd.Quantity)
	}
	p, facts, err := h.step.lookup(ctx, cmd)
	if err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	w, err := h.step.window(ctx, cmd.TenantID)
	if err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	warnings, err := receiving.JudgeLine(facts, lineOf(cmd), w)
	if err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	res, err := h.step.apply(ctx, p, cmd, w, facts.Batch != nil)
	res.Warnings = warnings
	return res, err
}

// ReturnStockToMakerHandler runs the return step for one batch.
type ReturnStockToMakerHandler struct{ step returnStep }

// NewReturnStockToMakerHandler wires the return step.
func NewReturnStockToMakerHandler(batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) ReturnStockToMakerHandler {
	return ReturnStockToMakerHandler{step: returnStep{batches: batches, movements: movements, policy: policy, now: now, newMovementID: newMovementID}}
}

// Handle writes the return_to_maker movement.
func (h ReturnStockToMakerHandler) Handle(ctx context.Context, cmd ReturnStockToMakerCommand) error {
	return h.step.returnBatch(ctx, cmd)
}

// ShipOrderStockCommand ships an order's hold: for every holding batch it releases the hold and ships
// the units out. Expected is what the order confirmed, per product (required).
type ShipOrderStockCommand struct {
	TenantID          tenant.ID
	OrderID           string
	ActorMembershipID membership.ID
	Expected          []ProductQuantity
}

// ShipOrderStockResult reports across how many batches the order shipped.
type ShipOrderStockResult struct{ BatchCount int }

// ShipOrderStockHandler runs the shipment step.
type ShipOrderStockHandler struct{ step shipStep }

// NewShipOrderStockHandler wires the shipment step.
func NewShipOrderStockHandler(batches batch.Repository, movements stockmovement.Repository, ledger ReservationLedger, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) ShipOrderStockHandler {
	return ShipOrderStockHandler{step: shipStep{batches: batches, movements: movements, ledger: ledger, policy: policy, now: now, newMovementID: newMovementID}}
}

// Handle plans and ships the order's outstanding hold.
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
