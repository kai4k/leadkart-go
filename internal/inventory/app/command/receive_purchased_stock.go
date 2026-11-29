package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// ErrBatchMismatch is returned when goods arrive under a batch number the product already has, but
// with another printed expiry or MRP: the manufacturer's batch number names one batch, so the two
// cannot both be right and the receipt is refused rather than merged.
var ErrBatchMismatch = errors.New("inventory: the batch exists with another expiry or MRP")

// ReceivePurchasedStockCommand takes goods from a supplier into stock: the quantity (accepted plus
// free units; rejected units never come in) goes into the batch the manufacturer's batch number
// names, created on the first receipt.
type ReceivePurchasedStockCommand struct {
	TenantID          tenant.ID
	ProductID         product.ID
	ActorMembershipID membership.ID
	// Batch facts as printed on the carton and the supplier's licence.
	BatchNumber                string
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	// LandedRatePaise is the cost of one unit with the free units counted (rate × qty / (qty + free)).
	LandedRatePaise int64
	Quantity        int64
	// SourceReference is the goods receipt number (GRN-0001); the ledger row keeps it.
	SourceReference string
}

// ReceivePurchasedStockResult names the batch the stock went into.
type ReceivePurchasedStockResult struct {
	BatchID batch.ID
	// Created is true when this receipt created the batch.
	Created bool
	// Warnings: see [WarningPastSellableCutoff].
	Warnings []string
}

// ReceivePurchasedStockHandler is ONE STEP of the goods-receipt transaction (ADR 0072 shape): it owns
// no transaction. Every repository it calls joins the transaction in ctx, and the composition-root
// bridge refuses a ctx that carries none, so stock never comes in without its receipt.
//
// arch-test:idempotency-via-source-reference — a replayed receipt is stopped by its own number (the
// receipt row is unique per company), never by this step.
type ReceivePurchasedStockHandler struct {
	products      product.Repository
	batches       batch.Repository
	movements     stockmovement.Repository
	window        sellability.Resolver
	now           func() time.Time
	newBatchID    func() batch.ID
	newMovementID func() stockmovement.ID
}

// NewReceivePurchasedStockHandler wires the handler. The ID factories are required; now nil → time.Now.
func NewReceivePurchasedStockHandler(products product.Repository, batches batch.Repository, movements stockmovement.Repository, window sellability.Resolver, now func() time.Time, newBatchID func() batch.ID, newMovementID func() stockmovement.ID) ReceivePurchasedStockHandler {
	if newBatchID == nil || newMovementID == nil {
		panic("command: NewReceivePurchasedStockHandler ID factories required")
	}
	if now == nil {
		now = time.Now
	}
	return ReceivePurchasedStockHandler{products: products, batches: batches, movements: movements, window: window,
		now: now, newBatchID: newBatchID, newMovementID: newMovementID}
}

// Handle receives the stock. Refusals: product.ErrNotFound / product.ErrInactive, batch.ErrInvalid
// (a bad spec or quantity), batch.ErrExpired (the batch is past its printed expiry),
// [ErrBatchMismatch]. On any error the caller's transaction rolls back.
func (h ReceivePurchasedStockHandler) Handle(ctx context.Context, cmd ReceivePurchasedStockCommand) (ReceivePurchasedStockResult, error) {
	if cmd.TenantID.IsZero() {
		return ReceivePurchasedStockResult{}, fmt.Errorf("%w: tenant id required", batch.ErrInvalid)
	}
	if cmd.Quantity <= 0 {
		return ReceivePurchasedStockResult{}, fmt.Errorf("%w: quantity must be > 0 (got %d)", batch.ErrInvalid, cmd.Quantity)
	}
	p, err := h.products.GetByID(ctx, cmd.TenantID, cmd.ProductID)
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: load product: %w", err)
	}
	if !p.IsActive() {
		return ReceivePurchasedStockResult{}, product.ErrInactive
	}
	w, err := h.window.Resolve(ctx, cmd.TenantID)
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: %w", err)
	}
	now := h.now()
	existing, err := h.batches.GetByProductAndNumber(ctx, cmd.TenantID, cmd.ProductID, cmd.BatchNumber)
	switch {
	case err == nil:
		return h.addToBatch(ctx, existing, cmd, now, w)
	case errors.Is(err, batch.ErrNotFound):
		return h.createBatch(ctx, p, cmd, now, w)
	default:
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: find batch: %w", err)
	}
}

func (h ReceivePurchasedStockHandler) addToBatch(ctx context.Context, b *batch.Batch, cmd ReceivePurchasedStockCommand, now time.Time, w sellability.Window) (ReceivePurchasedStockResult, error) {
	if !b.ExpiryDate().Equal(cmd.ExpiryDate.UTC()) || b.MRPPaise() != cmd.MRPPaise {
		return ReceivePurchasedStockResult{}, fmt.Errorf("%w: batch %s", ErrBatchMismatch, cmd.BatchNumber)
	}
	var onHand int64
	err := h.batches.UpdateByID(ctx, cmd.TenantID, b.ID(), func(loaded *batch.Batch) (bool, error) {
		if merr := loaded.ApplyMovement(batch.MovementInbound, cmd.Quantity, now, w.Today); merr != nil {
			return false, merr
		}
		onHand = loaded.QuantityOnHand()
		return true, nil
	})
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: add to batch: %w", err)
	}
	if err := h.logInbound(ctx, cmd, b.ID(), onHand, now); err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	return ReceivePurchasedStockResult{BatchID: b.ID(), Warnings: sellableWarnings(w, b.ExpiryDate())}, nil
}

func (h ReceivePurchasedStockHandler) createBatch(ctx context.Context, p *product.Product, cmd ReceivePurchasedStockCommand, now time.Time, w sellability.Window) (ReceivePurchasedStockResult, error) {
	b, err := batch.New(h.newBatchID(), p.ID(), p.TenantID(), cmd.ActorMembershipID, batch.Spec{
		BatchNumber: cmd.BatchNumber, ManufactureDate: cmd.ManufactureDate, ExpiryDate: cmd.ExpiryDate,
		ManufacturerName: cmd.ManufacturerName, ManufacturingLicenceNumber: cmd.ManufacturingLicenceNumber,
		MRPPaise: cmd.MRPPaise, PurchasePricePaise: cmd.LandedRatePaise,
	}, now)
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: construct batch: %w", err)
	}
	if merr := b.ApplyMovement(batch.MovementInbound, cmd.Quantity, now, w.Today); merr != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: %w", merr)
	}
	if err := h.batches.Add(ctx, b); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist batch: %w", err)
	}
	if err := h.logInbound(ctx, cmd, b.ID(), b.QuantityOnHand(), now); err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	return ReceivePurchasedStockResult{BatchID: b.ID(), Created: true, Warnings: sellableWarnings(w, b.ExpiryDate())}, nil
}

func (h ReceivePurchasedStockHandler) logInbound(ctx context.Context, cmd ReceivePurchasedStockCommand, id batch.ID, onHand int64, now time.Time) error {
	ref := cmd.SourceReference
	m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
		BatchID: id, ProductID: cmd.ProductID, TenantID: cmd.TenantID, Type: batch.MovementInbound,
		Quantity: cmd.Quantity, QuantityOnHandAfter: onHand, Reason: truncateReason("goods receipt " + cmd.SourceReference),
		ActorMembershipID: cmd.ActorMembershipID, SourceReference: &ref,
	}, now)
	if err != nil {
		return fmt.Errorf("receive purchased stock: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("receive purchased stock: persist movement: %w", err)
	}
	return nil
}

func sellableWarnings(w sellability.Window, expiryDate time.Time) []string {
	if w.IsSellable(expiryDate) {
		return nil
	}
	return []string{WarningPastSellableCutoff}
}
