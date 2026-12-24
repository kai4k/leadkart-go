package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// CI-stable handler names of Purchase's half of the receipt cancellation saga. DO NOT rename.
const (
	HandlerReceiptCancelStarted    = "purchase.subscribers.ReceiptCancelStarted"
	HandlerPurchasedStockReversed  = "purchase.subscribers.PurchasedStockReversed"
	HandlerPurchaseReversalRefused = "purchase.subscribers.PurchaseReversalRefused"
)

// arch-test:idempotency-via-state-machine — every handler here moves a receipt only while it waits for that
// step of that attempt, so a redelivered or late message changes nothing.

// ReceiptCancelSubscriber runs the packing-material step and applies Inventory's answers.
type ReceiptCancelSubscriber struct {
	withdraw command.WithdrawReceiptMaterialsHandler
	confirm  command.ConfirmReceiptCancelHandler
	refuse   command.RefuseReceiptCancelHandler
}

// NewReceiptCancelSubscriber wires the subscriber.
func NewReceiptCancelSubscriber(d command.ReceiptCancelDeps) *ReceiptCancelSubscriber {
	return &ReceiptCancelSubscriber{withdraw: command.NewWithdrawReceiptMaterialsHandler(d),
		confirm: command.NewConfirmReceiptCancelHandler(d), refuse: command.NewRefuseReceiptCancelHandler(d)}
}

// HandleStarted is the typed cqrs handler for `purchase.goods_receipt_cancel_started.v1`.
func (s *ReceiptCancelSubscriber) HandleStarted(ctx context.Context, evt *integrationevents.GoodsReceiptCancelStartedV1) error {
	if err := s.withdraw.Handle(ctx, cancelStep(evt.TenantIDClaim, evt.ReceiptID, evt.AttemptID)); err != nil {
		return fmt.Errorf("purchase receipt-cancel-started: %w", err)
	}
	return nil
}

// HandleReversed is the typed cqrs handler for `inventory.purchased_stock_reversed.v1`.
func (s *ReceiptCancelSubscriber) HandleReversed(ctx context.Context, evt *inventoryevents.PurchasedStockReversedV1) error {
	if err := s.confirm.Handle(ctx, cancelStep(evt.TenantIDClaim, evt.ReceiptID, evt.RequestID)); err != nil {
		return fmt.Errorf("purchase purchased-stock-reversed: %w", err)
	}
	return nil
}

// HandleRefused is the typed cqrs handler for `inventory.purchase_reversal_refused.v1`.
func (s *ReceiptCancelSubscriber) HandleRefused(ctx context.Context, evt *inventoryevents.PurchaseReversalRefusedV1) error {
	batchID := ""
	if evt.BatchID != uuid.Nil {
		batchID = evt.BatchID.String()
	}
	if err := s.refuse.Handle(ctx, command.RefuseReceiptCancelCommand{ReceiptCancelStepCommand: cancelStep(evt.TenantIDClaim, evt.ReceiptID, evt.RequestID),
		Reason: evt.Reason, BatchID: batchID, BatchNumber: evt.BatchNumber, ShortQty: evt.ShortQty}); err != nil {
		return fmt.Errorf("purchase purchase-reversal-refused: %w", err)
	}
	return nil
}

func cancelStep(tenant, receipt, attempt uuid.UUID) command.ReceiptCancelStepCommand {
	return command.ReceiptCancelStepCommand{TenantID: tenancy.ID(tenant.String()), ReceiptID: goodsreceipt.ID(receipt.String()), AttemptID: attempt.String()}
}

// ReceiptCancelHandlers returns the cqrs handlers of the cancellation. A nil subscriber is skipped.
func ReceiptCancelHandlers(sub *ReceiptCancelSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReceiptCancelStarted, sub.HandleStarted)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPurchasedStockReversed, sub.HandleReversed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPurchaseReversalRefused, sub.HandleRefused)),
	}
}
