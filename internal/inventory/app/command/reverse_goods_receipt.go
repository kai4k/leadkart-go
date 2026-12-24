package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// ReverseGoodsReceiptCommand is Purchase's request to take a cancelled receipt's units back out of their batches.
type ReverseGoodsReceiptCommand struct {
	TenantID tenancy.ID
	// RequestID is the cancel attempt id: a cancellation tried again is a new request.
	RequestID uuid.UUID
	ReceiptID uuid.UUID
	// Number is the receipt number (GRN-0001): the ledger rows keep it.
	Number  string
	Actor   memberid.ID
	Batches []BatchQuantity
}

// ReverseGoodsReceiptHandler takes every batch of a receipt down, all or nothing, and answers Purchase by event:
// [integrationevents.PurchasedStockReversedV1], or [integrationevents.PurchaseReversalRefusedV1] with
// batch_not_found or stock_moved (nothing moved).
//
// arch-test:idempotency-via-dedup-ledger — the request id is the cancel attempt id, kept in
// inventory.stock_requests in the same transaction as the movements and its reply.
type ReverseGoodsReceiptHandler struct {
	host          requestHost
	batches       batch.Repository
	movements     stockmovement.Repository
	newMovementID func() stockmovement.ID
}

// NewReverseGoodsReceiptHandler wires the handler. Every argument is required.
func NewReverseGoodsReceiptHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository, outbox OutboxEnqueuer, now func() time.Time, newMovementID func() stockmovement.ID) ReverseGoodsReceiptHandler {
	if batches == nil || movements == nil || newMovementID == nil {
		panic("command: NewReverseGoodsReceiptHandler requires every dependency")
	}
	return ReverseGoodsReceiptHandler{host: newRequestHost(uow, requests, outbox, now), batches: batches, movements: movements, newMovementID: newMovementID}
}

// Handle decides the request. A refusal is answered, never returned.
func (h ReverseGoodsReceiptHandler) Handle(ctx context.Context, cmd ReverseGoodsReceiptCommand) error {
	req := requestOf{tenantID: cmd.TenantID, id: cmd.RequestID, kind: stockrequest.KindPurchaseReversal, sourceID: cmd.ReceiptID.String(), actor: cmd.Actor}
	return h.host.run(ctx, req, func(ctx context.Context) (decision, error) {
		tid, at := h.host.stamp(cmd.TenantID)
		batches, err := perBatch(cmd.Batches)
		if err != nil {
			return decision{}, err
		}
		// Lock the batches in id order and judge them all before the first one moves.
		for _, b := range batches {
			refused, err := h.judge(ctx, cmd.TenantID, b)
			if err != nil {
				return decision{}, err
			}
			if refused.Reason != "" {
				refused.RequestID, refused.ReceiptID, refused.BatchID = cmd.RequestID, cmd.ReceiptID, uuidOf(b.BatchID.String())
				refused.TenantIDClaim, refused.OccurredAtUTC = tid, at
				return decision{reason: stockrequest.Reason(refused.Reason), answer: refused}, nil
			}
		}
		for _, b := range batches {
			if err := h.reverse(ctx, cmd, b); err != nil {
				return decision{}, err
			}
		}
		return decision{answer: integrationevents.PurchasedStockReversedV1{RequestID: cmd.RequestID, ReceiptID: cmd.ReceiptID, TenantIDClaim: tid, OccurredAtUTC: at}}, nil
	})
}

// judge locks one batch (a no-write update holds the row lock to the transaction's end) and says why it cannot
// give the units back; the zero value when it can.
func (h ReverseGoodsReceiptHandler) judge(ctx context.Context, tenantID tenancy.ID, q BatchQuantity) (integrationevents.PurchaseReversalRefusedV1, error) {
	var refused integrationevents.PurchaseReversalRefusedV1
	err := h.batches.UpdateByID(ctx, tenantID, q.BatchID, func(b *batch.Batch) (bool, error) {
		if short := q.Quantity - b.AvailableQuantity(); short > 0 {
			refused.Reason, refused.BatchNumber, refused.ShortQty = string(stockrequest.ReasonStockMoved), b.BatchNumber(), short
		}
		return false, nil
	})
	switch {
	case errors.Is(err, batch.ErrNotFound):
		refused.Reason = string(stockrequest.ReasonBatchNotFound)
	case err != nil:
		return refused, fmt.Errorf("reverse goods receipt: lock batch %s: %w", q.BatchID, err)
	}
	return refused, nil
}

func (h ReverseGoodsReceiptHandler) reverse(ctx context.Context, cmd ReverseGoodsReceiptCommand, q BatchQuantity) error {
	now := h.host.now()
	var loaded *batch.Batch
	err := h.batches.UpdateByID(ctx, cmd.TenantID, q.BatchID, func(b *batch.Batch) (bool, error) {
		loaded = b
		// The sale window plays no part: a reversal is allowed past the printed expiry.
		return true, b.ApplyMovement(batch.MovementPurchaseReversal, q.Quantity, now, now)
	})
	if err != nil {
		return fmt.Errorf("reverse goods receipt: %w", err)
	}
	ref := cmd.Number
	m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
		BatchID: loaded.ID(), ProductID: loaded.ProductID(), TenantID: cmd.TenantID, Type: batch.MovementPurchaseReversal,
		Quantity: signedQuantityForType(batch.MovementPurchaseReversal, q.Quantity), QuantityOnHandAfter: loaded.QuantityOnHand(),
		Reason: truncateReason("goods receipt cancelled: " + cmd.Number), ActorMembershipID: cmd.Actor, SourceReference: &ref,
	}, now)
	if err != nil {
		return fmt.Errorf("reverse goods receipt: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("reverse goods receipt: persist movement: %w", err)
	}
	return nil
}
