package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// LogStockMovementCommand is the payload for POST
// /v1/inventory/batches/{id}/movements.
//
// Quantity is the magnitude (positive); the handler applies the signed ledger
// convention before persisting (Outbound becomes negative).
//
// TenantID is the caller's tenant scope; per ADR 0062 (TDL canon) it flows
// through an explicit field, never via context smuggling.
type LogStockMovementCommand struct {
	TenantID          tenancy.ID
	BatchID           batch.ID
	ActorMembershipID memberid.ID
	Type              batch.MovementType
	Quantity          int64
	// Direction says which way an adjustment goes (C-6). Required for [batch.MovementAdjustment],
	// refused for every other type (batch.Direction.CheckFor): their sign is fixed by the type.
	Direction       batch.Direction
	Reason          string
	SourceReference *string
	// Correctable and ReversesMovementID are set by this package only: Handle overwrites them.
	Correctable        bool
	ReversesMovementID stockmovement.ID
}

// LogStockMovementResult carries the new MovementID and the batch's
// post-mutation quantity_on_hand (for SPA optimistic-update reconciliation).
type LogStockMovementResult struct {
	// QuantityQuarantinedAfter is the batch quarantined bucket after the movement.
	QuantityQuarantinedAfter int64
	MovementID               stockmovement.ID
	QuantityOnHandAfter      int64
}

// LogStockMovementHandler is the slice's central orchestration: a
// multi-aggregate single-tx write (ADR 0008 + Vernon ch.10) that updates the
// Batch and adds a StockMovement in the same UoW tx, emitting LoggedEvent.
//
// No retry loop. Batch UpdateByID takes a pessimistic row lock
// (SELECT ... FOR UPDATE), so concurrent writers serialise at the DB and
// batch.ErrConcurrencyConflict is unreachable; ApplyMovement guards always run
// against the latest committed state. Per Postgres §13.3.2, the Stripe ledger
// pattern, and DDIA Ch.7, pessimistic locks beat optimistic retries for
// hot-row counters where contention is the norm.
//
// Idempotency: per ADR 0031 the X-Command-Id middleware dedupes at the HTTP
// boundary; this handler does not re-check.
type LogStockMovementHandler struct {
	uow           pg.UnitOfWork
	batches       batch.Repository
	movements     stockmovement.Repository
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewLogStockMovementHandler wires the handler. now is the injected clock
// (required). newMovementID is the StockMovement-ID factory required by
// TestArch_HandlersInjectIDFactory; tests inject a deterministic one.
func NewLogStockMovementHandler(uow pg.UnitOfWork, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) LogStockMovementHandler {
	if newMovementID == nil {
		panic("command: NewLogStockMovementHandler newMovementID required")
	}
	if now == nil {
		panic("command: NewLogStockMovementHandler now required")
	}
	return LogStockMovementHandler{
		uow: uow, batches: batches, movements: movements, policy: policy,
		now: now, newMovementID: newMovementID,
	}
}

// Handle persists a stock movement against the supplied batch.
func (h LogStockMovementHandler) Handle(ctx context.Context, cmd LogStockMovementCommand) (LogStockMovementResult, error) {
	if cmd.TenantID.IsZero() {
		return LogStockMovementResult{}, errors.New("log_stock_movement: tenant id required")
	}
	if !cmd.Type.IsValid() {
		return LogStockMovementResult{}, fmt.Errorf("%w: unknown movement type %q", batch.ErrInvalid, cmd.Type)
	}
	if cmd.Quantity == 0 {
		return LogStockMovementResult{}, fmt.Errorf("%w: quantity must be non-zero", batch.ErrInvalid)
	}
	// Magnitude must be positive; the handler owns the sign convention.
	magnitude := cmd.Quantity
	if magnitude < 0 {
		return LogStockMovementResult{}, fmt.Errorf("%w: quantity must be a positive magnitude (got %d)", batch.ErrInvalid, magnitude)
	}
	switch cmd.Type {
	case batch.MovementInbound, batch.MovementOutbound, batch.MovementWriteOff, batch.MovementAdjustment, batch.MovementRebatchOut, batch.MovementRebatchIn:
		return LogStockMovementResult{}, stockchange.ErrApprovalRequired
	}
	if err := cmd.Direction.CheckFor(cmd.Type); err != nil {
		return LogStockMovementResult{}, err
	}
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, h.now())
	if err != nil {
		return LogStockMovementResult{}, fmt.Errorf("log stock movement: %w", err)
	}
	// A hand-logged quarantine or release is the only direct movement that can be taken back.
	cmd.Correctable = cmd.Type == batch.MovementQuarantine || cmd.Type == batch.MovementReleaseQuarantine
	cmd.ReversesMovementID = ""
	return h.persist(ctx, cmd, magnitude, h.now(), w)
}

// persist runs the multi-aggregate single-tx write. Batch UpdateByID acquires
// SELECT FOR UPDATE; the concurrency story lives in [BatchRepository.updateOnTx].
//
// now is captured once in Handle so Batch.ApplyMovement's updatedAt and
// StockMovement.occurredAt match exactly in audit/ledger queries.
func (h LogStockMovementHandler) persist(ctx context.Context, cmd LogStockMovementCommand, magnitude int64, now time.Time, w batch.SaleWindow) (LogStockMovementResult, error) {
	var result LogStockMovementResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var err error
		result, err = applyMovement(ctx, h.batches, h.movements, cmd, magnitude, h.newMovementID(), now, w)
		return err
	})
	if err != nil {
		return LogStockMovementResult{}, err
	}
	return result, nil
}

// applyMovement changes the batch and writes its ledger row inside the caller's transaction.
func applyMovement(ctx context.Context, batches batch.Repository, movements stockmovement.Repository,
	cmd LogStockMovementCommand, magnitude int64, id stockmovement.ID, now time.Time, w batch.SaleWindow,
) (LogStockMovementResult, error) {
	var loaded *batch.Batch
	err := batches.UpdateByID(ctx, cmd.TenantID, cmd.BatchID, func(b *batch.Batch) (bool, error) {
		if err := b.ApplyMovement(cmd.Type, appliedQuantity(cmd, magnitude), now, w.Today); err != nil {
			return false, namedSaleGap(b, err)
		}
		loaded = b
		// Persist always: ApplyMovement bumps version on every
		// successful call, so the row write must follow.
		return true, nil
	})
	if err != nil {
		return LogStockMovementResult{}, err
	}
	// Construct the StockMovement from the post-ApplyMovement state
	// with the signed quantity and new on-hand snapshot.
	m, err := stockmovement.New(id, stockmovement.Spec{
		BatchID:             loaded.ID(),
		ProductID:           loaded.ProductID(),
		TenantID:            loaded.TenantID(),
		Type:                cmd.Type,
		Quantity:            signedQuantityForType(cmd.Type, appliedQuantity(cmd, magnitude)),
		QuantityOnHandAfter: loaded.QuantityOnHand(),
		Reason:              cmd.Reason,
		ActorMembershipID:   cmd.ActorMembershipID,
		SourceReference:     cmd.SourceReference,
		Correctable:         cmd.Correctable,
		ReversesMovementID:  cmd.ReversesMovementID,
	}, now)
	if err != nil {
		return LogStockMovementResult{}, fmt.Errorf("log stock movement: construct: %w", err)
	}
	if err := movements.Add(ctx, m); err != nil {
		return LogStockMovementResult{}, fmt.Errorf("log stock movement: persist movement: %w", err)
	}
	return LogStockMovementResult{
		MovementID:               m.ID(),
		QuantityOnHandAfter:      loaded.QuantityOnHand(),
		QuantityQuarantinedAfter: loaded.QuantityQuarantined(),
	}, nil
}

// appliedQuantity is the quantity handed to the batch: the positive magnitude, except an adjustment,
// whose sign is its direction (a count-down is negative).
func appliedQuantity(cmd LogStockMovementCommand, magnitude int64) int64 {
	if cmd.Type == batch.MovementAdjustment {
		return cmd.Direction.Signed(magnitude)
	}
	return magnitude
}

// signedQuantityForType applies the ledger sign convention: Outbound, WriteOff, ReturnToMaker, PurchaseReversal and
// RebatchOut negate,
// everything else keeps the quantity it is given (an adjustment arrives already signed by its direction).
func signedQuantityForType(mt batch.MovementType, magnitude int64) int64 {
	if mt == batch.MovementOutbound || mt == batch.MovementWriteOff || mt == batch.MovementReturnToMaker || mt == batch.MovementPurchaseReversal || mt == batch.MovementCustomerReturnReversal || mt == batch.MovementCustomerReturnQuarantineReversal || mt == batch.MovementRebatchOut {
		return -magnitude
	}
	return magnitude
}
