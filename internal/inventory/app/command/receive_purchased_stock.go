package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// ErrBatchMismatch is the receipt rule's refusal of a batch number the product already has under another expiry
// or MRP ([receiving.ErrBatchMismatch]).
var ErrBatchMismatch = receiving.ErrBatchMismatch

// MakerError refuses the printed maker of a NEW batch from a goods receipt ([receiving.MakerError]).
type MakerError = receiving.MakerError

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
// bridge refuses a ctx that carries none, so stock never comes in without its receipt. (The saga's
// [ReceiveGoodsReceiptHandler] runs the same step for every line of a receipt; the bridge goes at X4E-6.)
//
// A line is judged by [receiving.JudgeLine], the one rule the receipt judge shares. A new batch is built by
// the one inbound step AddBatch uses ([inboundStep]): the same rules hold on both paths (manufacture date
// not in the future, a valid spec, no stock into an expired batch). An existing batch takes the units at
// the landed rate and re-costs to the weighted average.
//
// arch-test:idempotency-via-source-reference — a replayed receipt is stopped by its own number (the
// receipt row is unique per company), never by this step.
type ReceivePurchasedStockHandler struct {
	step receiveStep
}

// NewReceivePurchasedStockHandler wires the handler. The ID factories and the clock are required.
func NewReceivePurchasedStockHandler(products product.Repository, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, now func() time.Time, newBatchID func() batch.ID, newMovementID func() stockmovement.ID) ReceivePurchasedStockHandler {
	if newBatchID == nil || newMovementID == nil {
		panic("command: NewReceivePurchasedStockHandler ID factories required")
	}
	if now == nil {
		panic("command: NewReceivePurchasedStockHandler now required")
	}
	return ReceivePurchasedStockHandler{step: receiveStep{products: products, batches: batches, movements: movements, policy: policy,
		now: now, inbound: inboundStep{newBatchID: newBatchID, newMovementID: newMovementID}}}
}

// Handle receives the stock. Refusals: product.ErrNotFound / product.ErrInactive, batch.ErrInvalid
// (a bad spec or quantity), batch.ErrManufactureDateInFuture, batch.ErrExpired (the batch is past its
// printed expiry), [ErrBatchMismatch], [*MakerError] (a new batch whose maker is unknown or over its limit),
// batch.ErrBatchNumberTaken (another receipt created the same new batch at the same moment). On any
// error the caller's transaction rolls back.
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

// receiveStep is the one receipt step both receipt handlers run: read what a line is judged against
// ([receiveStep.lookup]), then write it ([receiveStep.apply]). The caller judges between the two, so the
// saga handler can judge every line before it writes any.
type receiveStep struct {
	products  product.Repository
	batches   batch.Repository
	movements stockmovement.Repository
	policy    PolicyReader
	now       func() time.Time
	inbound   inboundStep
}

// lineOf is the receipt line a command states.
func lineOf(cmd ReceivePurchasedStockCommand) receiving.ReceiptLine {
	return receiving.ReceiptLine{ProductID: cmd.ProductID, BatchNumber: cmd.BatchNumber, ManufactureDate: cmd.ManufactureDate,
		ExpiryDate: cmd.ExpiryDate, ManufacturerName: cmd.ManufacturerName, ManufacturingLicenceNumber: cmd.ManufacturingLicenceNumber,
		MRPPaise: cmd.MRPPaise, LandedRatePaise: cmd.LandedRatePaise, Quantity: cmd.Quantity}
}

// lookup reads the product and the batch the number names: what a line is judged against
// ([receiving.FactsOf]). A product that is not the company's is a fact (ProductFound false), not an error.
func (s receiveStep) lookup(ctx context.Context, cmd ReceivePurchasedStockCommand) (*product.Product, receiving.LineFacts, error) {
	p, err := s.products.GetByID(ctx, cmd.TenantID, cmd.ProductID)
	switch {
	case err == nil:
	case errors.Is(err, product.ErrNotFound):
		return nil, receiving.FactsOf(nil, nil), nil
	default:
		return nil, receiving.LineFacts{}, fmt.Errorf("receive purchased stock: load product: %w", err)
	}
	existing, err := s.batches.GetByProductAndNumber(ctx, cmd.TenantID, cmd.ProductID, cmd.BatchNumber)
	switch {
	case err == nil:
	case errors.Is(err, batch.ErrNotFound):
		existing = nil
	default:
		return nil, receiving.LineFacts{}, fmt.Errorf("receive purchased stock: find batch: %w", err)
	}
	return p, receiving.FactsOf(p, existing), nil
}

// window is the company's expiry rule now.
func (s receiveStep) window(ctx context.Context, tenantID tenant.ID) (batch.SaleWindow, error) {
	w, err := saleWindow(ctx, s.policy, tenantID, s.now())
	if err != nil {
		return w, fmt.Errorf("receive purchased stock: %w", err)
	}
	return w, nil
}

// apply writes a judged line: the units into the batch that exists, or into a new one. sawBatch is whether
// the judge found the batch. A batch the judge did not see is another path's, committed since: it is never
// merged into on a judgement made without it ([batch.ErrBatchNumberTaken]: the retry judges again). A batch
// the judge did see is judged again under its row lock, where another path can no longer change it.
func (s receiveStep) apply(ctx context.Context, p *product.Product, cmd ReceivePurchasedStockCommand, w batch.SaleWindow, sawBatch bool) (ReceivePurchasedStockResult, error) {
	now := s.now()
	existing, err := s.batches.GetByProductAndNumber(ctx, cmd.TenantID, cmd.ProductID, cmd.BatchNumber)
	switch {
	case err == nil && !sawBatch:
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: %w: batch %s was committed after the line was judged", batch.ErrBatchNumberTaken, cmd.BatchNumber)
	case err == nil:
		return s.addToBatch(ctx, p, existing, cmd, now, w)
	case errors.Is(err, batch.ErrNotFound) && sawBatch:
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: batch %s the line was judged against is gone: %w", cmd.BatchNumber, err)
	case errors.Is(err, batch.ErrNotFound):
		return s.createBatch(ctx, p, cmd, now, w)
	default:
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: find batch: %w", err)
	}
}

func (s receiveStep) inboundLine(cmd ReceivePurchasedStockCommand) inboundLine {
	ref := cmd.SourceReference
	return inboundLine{Actor: cmd.ActorMembershipID, Quantity: cmd.Quantity, Reason: truncateReason("goods receipt " + cmd.SourceReference),
		SourceReference: &ref}
}

func (s receiveStep) addToBatch(ctx context.Context, p *product.Product, b *batch.Batch, cmd ReceivePurchasedStockCommand, now time.Time, w batch.SaleWindow) (ReceivePurchasedStockResult, error) {
	var m *stockmovement.Movement
	err := s.batches.UpdateByID(ctx, cmd.TenantID, b.ID(), func(loaded *batch.Batch) (bool, error) {
		// judged again on the batch the row lock holds: its printed facts are the ones the line is held to
		if _, jerr := receiving.JudgeLine(receiving.FactsOf(p, loaded), lineOf(cmd), w); jerr != nil {
			return false, jerr
		}
		if merr := loaded.ReceivePurchase(cmd.Quantity, cmd.LandedRatePaise, now, w.Today); merr != nil {
			return false, merr
		}
		var merr error
		m, merr = s.inbound.movement(loaded, s.inboundLine(cmd), now)
		return merr == nil, merr
	})
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: add to batch: %w", err)
	}
	if err := s.movements.Add(ctx, m); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist movement: %w", err)
	}
	return ReceivePurchasedStockResult{BatchID: b.ID()}, nil
}

func (s receiveStep) createBatch(ctx context.Context, p *product.Product, cmd ReceivePurchasedStockCommand, now time.Time, w batch.SaleWindow) (ReceivePurchasedStockResult, error) {
	maker, licence, err := receiving.PrintedMaker(p.Manufacturer(), cmd.ManufacturerName, cmd.ManufacturingLicenceNumber)
	if err != nil {
		return ReceivePurchasedStockResult{}, err
	}
	b, m, err := s.inbound.newBatch(p, batch.Spec{
		BatchNumber: cmd.BatchNumber, ManufactureDate: cmd.ManufactureDate, ExpiryDate: cmd.ExpiryDate,
		ManufacturerName: maker, ManufacturingLicenceNumber: licence,
		MRPPaise: cmd.MRPPaise, PurchasePricePaise: cmd.LandedRatePaise,
	}, s.inboundLine(cmd), now, w)
	if err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: %w", err)
	}
	// two receipts creating the same new batch at once: the second insert answers batch.ErrBatchNumberTaken
	// (the partial unique index), which the bridge maps to a conflict, never a 500
	if err := s.batches.Add(ctx, b); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist batch: %w", err)
	}
	if err := s.movements.Add(ctx, m); err != nil {
		return ReceivePurchasedStockResult{}, fmt.Errorf("receive purchased stock: persist movement: %w", err)
	}
	return ReceivePurchasedStockResult{BatchID: b.ID(), Created: true}, nil
}
