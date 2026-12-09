package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// MakerRequiredError refuses a NEW batch from a goods receipt whose printed maker is unknown: the
// manufacturer name (when neither the receipt nor the product names one) or the manufacturing licence
// (it has no default). Field is the batch member: manufacturer_name or manufacturing_licence_number.
// An existing batch keeps its maker and needs neither.
type MakerRequiredError struct{ Field string }

func (e *MakerRequiredError) Error() string {
	return "inventory: a new batch needs its " + e.Field
}

// ReceivePurchasedStockCommand takes goods from a supplier into stock: the quantity (accepted plus
// free units; rejected units never come in) goes into the batch the manufacturer's batch number
// names, created on the first receipt.
type ReceivePurchasedStockCommand struct {
	TenantID          tenant.ID
	ProductID         product.ID
	ActorMembershipID membership.ID
	// Batch facts as printed on the carton. The maker (name and manufacturing licence) is read only
	// for a new batch; an empty name falls back to the product's manufacturer.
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
// A new batch is built by the one inbound step AddBatch uses ([inboundStep]): the same rules hold on
// both paths (manufacture date not in the future, a valid spec, no stock into an expired batch). An
// existing batch takes the units at the landed rate and re-costs to the weighted average.
//
// arch-test:idempotency-via-source-reference — a replayed receipt is stopped by its own number (the
// receipt row is unique per company), never by this step.
type ReceivePurchasedStockHandler struct {
	products  product.Repository
	batches   batch.Repository
	movements stockmovement.Repository
	window    sellability.Resolver
	now       func() time.Time
	step      inboundStep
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
		now: now, step: inboundStep{newBatchID: newBatchID, newMovementID: newMovementID}}
}

// Handle receives the stock. Refusals: product.ErrNotFound / product.ErrInactive, batch.ErrInvalid
// (a bad spec or quantity), batch.ErrManufactureDateInFuture, batch.ErrExpired (the batch is past its
// printed expiry), [ErrBatchMismatch], [*MakerRequiredError] (a new batch whose maker is unknown),
// batch.ErrBatchNumberTaken (another receipt created the same new batch at the same moment). On any
// error the caller's transaction rolls back.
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

func (h ReceivePurchasedStockHandler) inbound(cmd ReceivePurchasedStockCommand) inboundLine {
	ref := cmd.SourceReference
	return inboundLine{Actor: cmd.ActorMembershipID, Quantity: cmd.Quantity, Reason: truncateReason("goods receipt " + cmd.SourceReference),
		SourceReference: &ref}
}

func (h ReceivePurchasedStockHandler) addToBatch(ctx context.Context, b *batch.Batch, cmd ReceivePurchasedStockCommand, now time.Time, w sellability.Window) (ReceivePurchasedStockResult, error) {
	// A batch missing its expiry or MRP (an imported batch) is not the receipt's batch either: the
	// printed facts are filled on the batch first (PATCH /inventory/batches/{id}), never guessed here.
	if mrp, hasMRP := b.MRPPaise(); !b.ExpiryDate().Equal(cmd.ExpiryDate.UTC()) || !hasMRP || mrp != cmd.MRPPaise {
		return ReceivePurchasedStockResult{}, fmt.Errorf("%w: batch %s", ErrBatchMismatch, cmd.BatchNumber)
	}
	var m *stockmovement.Movement
	err := h.batches.UpdateByID(ctx, cmd.TenantID, b.ID(), func(loaded *batch.Batch) (bool, error) {
		if merr := loaded.ReceivePurchase(cmd.Quantity, cmd.LandedRatePaise, now, w.Today); merr != nil {
			return false, merr
		}
		var merr error
		m, merr = h.step.movement(loaded, h.inbound(cmd), now)
		return merr == nil, merr
	})
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: add to batch: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist movement: %w", err)
	}
	return ReceivePurchasedStockResult{BatchID: b.ID(), Warnings: sellableWarnings(w, b.ExpiryDate())}, nil
}

func (h ReceivePurchasedStockHandler) createBatch(ctx context.Context, p *product.Product, cmd ReceivePurchasedStockCommand, now time.Time, w sellability.Window) (ReceivePurchasedStockResult, error) {
	maker, licence, err := printedMaker(p, cmd)
	if err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	b, m, err := h.step.newBatch(p, batch.Spec{
		BatchNumber: cmd.BatchNumber, ManufactureDate: cmd.ManufactureDate, ExpiryDate: cmd.ExpiryDate,
		ManufacturerName: maker, ManufacturingLicenceNumber: licence,
		MRPPaise: cmd.MRPPaise, PurchasePricePaise: cmd.LandedRatePaise,
	}, h.inbound(cmd), now, w)
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: %w", err)
	}
	// two receipts creating the same new batch at once: the second insert answers batch.ErrBatchNumberTaken
	// (the partial unique index), which the bridge maps to a conflict, never a 500
	if err := h.batches.Add(ctx, b); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist batch: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist movement: %w", err)
	}
	return ReceivePurchasedStockResult{BatchID: b.ID(), Created: true, Warnings: sellableWarnings(w, b.ExpiryDate())}, nil
}

func sellableWarnings(w sellability.Window, expiryDate time.Time) []string {
	if w.IsSellable(expiryDate) {
		return nil
	}
	return []string{WarningPastSellableCutoff}
}

// printedMaker answers the maker a new batch carries: the receipt's, the name falling back to the
// product's manufacturer. A missing one is a [*MakerRequiredError], never a guess.
func printedMaker(p *product.Product, cmd ReceivePurchasedStockCommand) (name, licence string, err error) {
	name, licence = strings.TrimSpace(cmd.ManufacturerName), strings.TrimSpace(cmd.ManufacturingLicenceNumber)
	if name == "" {
		name = p.Manufacturer()
	}
	switch {
	case name == "":
		return "", "", &MakerRequiredError{Field: "manufacturer_name"}
	case licence == "":
		return "", "", &MakerRequiredError{Field: "manufacturing_licence_number"}
	}
	return name, licence, nil
}
