package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// CI-stable handler names of Purchase's half of the receipt and return sagas (design X4E §3, §4). DO NOT rename.
const (
	HandlerPurchasedStockReceived = "purchase.subscribers.PurchasedStockReceived"
	HandlerPurchasedStockRefused  = "purchase.subscribers.PurchasedStockRefused"
	HandlerStockReturnedToMaker   = "purchase.subscribers.StockReturnedToMaker"
	HandlerStockReturnRefused     = "purchase.subscribers.StockReturnRefused"
)

// arch-test:idempotency-via-state-machine — every handler here settles a document that is Pending and leaves any
// other as it is: a redelivered answer, or a late one for a document that already ended (an answer that raced a
// "Try again"), changes nothing. A refusal is a domain outcome and ends the document as failed, so it never
// dead-letters; only a reason outside the closed list does, and no retry can change that.

// StockOutcomesSubscriber applies Inventory's answers to the goods receipts and debit notes that asked for them.
type StockOutcomesSubscriber struct {
	confirmReceipt command.ConfirmReceiptHandler
	failReceipt    command.FailReceiptHandler
	issueNote      command.IssueDebitNoteOnReturnHandler
	failNote       command.FailDebitNoteHandler
}

// NewStockOutcomesSubscriber wires the subscriber.
func NewStockOutcomesSubscriber(confirmReceipt command.ConfirmReceiptHandler, failReceipt command.FailReceiptHandler,
	issueNote command.IssueDebitNoteOnReturnHandler, failNote command.FailDebitNoteHandler,
) *StockOutcomesSubscriber {
	return &StockOutcomesSubscriber{confirmReceipt: confirmReceipt, failReceipt: failReceipt, issueNote: issueNote, failNote: failNote}
}

// HandleReceived is the typed cqrs handler for `inventory.purchased_stock_received.v1`.
func (s *StockOutcomesSubscriber) HandleReceived(ctx context.Context, evt *inventoryevents.PurchasedStockReceivedV1) error {
	batches := make([]goodsreceipt.BatchOfLine, 0, len(evt.Lines))
	for _, l := range evt.Lines {
		batches = append(batches, goodsreceipt.BatchOfLine{LineNo: l.LineNo, BatchID: l.BatchID.String()})
	}
	if err := s.confirmReceipt.Handle(ctx, command.ConfirmReceiptCommand{
		TenantID:  tenant.ID(evt.TenantIDClaim.String()),
		ReceiptID: goodsreceipt.ID(evt.ReceiptID.String()),
		Batches:   batches,
	}); err != nil {
		return fmt.Errorf("purchase purchased-stock-received: %w", err)
	}
	return nil
}

// HandleRefused is the typed cqrs handler for `inventory.purchased_stock_refused.v1`.
func (s *StockOutcomesSubscriber) HandleRefused(ctx context.Context, evt *inventoryevents.PurchasedStockRefusedV1) error {
	code, err := goodsreceipt.ParseFailureCode(evt.Reason) // a code outside the closed list is an error, never a made-up answer, and no retry can change it: straight to the dead letter
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("purchase purchased-stock-refused: %w", err))
	}
	if err := s.failReceipt.Handle(ctx, command.FailReceiptCommand{
		TenantID:  tenant.ID(evt.TenantIDClaim.String()),
		ReceiptID: goodsreceipt.ID(evt.ReceiptID.String()),
		Failure:   goodsreceipt.Failure{Code: code, LineNo: evt.LineNo, Field: evt.Field, FieldCode: evt.FieldCode},
	}); err != nil {
		return fmt.Errorf("purchase purchased-stock-refused: %w", err)
	}
	return nil
}

// HandleReturned is the typed cqrs handler for `inventory.stock_returned_to_maker.v1`.
func (s *StockOutcomesSubscriber) HandleReturned(ctx context.Context, evt *inventoryevents.StockReturnedToMakerV1) error {
	if err := s.issueNote.Handle(ctx, command.IssueDebitNoteOnReturnCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()),
		NoteID:   debitnote.ID(evt.NoteID.String()),
	}); err != nil {
		return fmt.Errorf("purchase stock-returned-to-maker: %w", err)
	}
	return nil
}

// HandleReturnRefused is the typed cqrs handler for `inventory.stock_return_refused.v1`.
func (s *StockOutcomesSubscriber) HandleReturnRefused(ctx context.Context, evt *inventoryevents.StockReturnRefusedV1) error {
	code, err := debitnote.ParseFailureCode(evt.Reason)
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("purchase stock-return-refused: %w", err))
	}
	batch := ""
	if evt.BatchID != uuid.Nil {
		batch = evt.BatchID.String()
	}
	if err := s.failNote.Handle(ctx, command.FailDebitNoteCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()),
		NoteID:   debitnote.ID(evt.NoteID.String()),
		Failure:  debitnote.Failure{Code: code, BatchID: batch},
	}); err != nil {
		return fmt.Errorf("purchase stock-return-refused: %w", err)
	}
	return nil
}

// StockOutcomeHandlers returns the four saga handlers; a nil subscriber yields none. Each is replay-safe: the
// document has settled or it has not, so a late delivery of a timed-out answer is always right.
func StockOutcomeHandlers(s *StockOutcomesSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPurchasedStockReceived, s.HandleReceived)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPurchasedStockRefused, s.HandleRefused)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStockReturnedToMaker, s.HandleReturned)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStockReturnRefused, s.HandleReturnRefused)),
	}
}
