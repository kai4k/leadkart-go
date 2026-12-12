package subscribers

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// The three requests the sagas send Inventory (design X4E §2 to §4): Orders asks it to ship an order's hold,
// Purchase to take a goods receipt in and to return a debit note's units to the maker. Each subscriber maps
// its event to the command of the handler that decides it; the handler records the decision and answers by
// event. A refusal is an answer, so these return only faults (retry, then the dead letter).

// Handler names are CI-stable. DO NOT rename.
const (
	HandlerOrderDispatchStarted = "inventory.subscribers.OrderDispatchStarted"
	HandlerGoodsReceiptRecorded = "inventory.subscribers.GoodsReceiptRecorded"
	HandlerDebitNoteRecorded    = "inventory.subscribers.DebitNoteRecorded"
)

// wellFormed refuses what no retry can mend: a request without its id, its company or the member it ran for
// would share one ledger row with every other such request. It is dead-lettered at once.
func wellFormed(what string, requestID, tenantID, actor uuid.UUID) error {
	switch {
	case requestID == uuid.Nil:
		return messaging.NonRetryable(fmt.Errorf("%s: request id required", what))
	case tenantID == uuid.Nil:
		return messaging.NonRetryable(fmt.Errorf("%s: tenant id required", what))
	case actor == uuid.Nil:
		return messaging.NonRetryable(fmt.Errorf("%s: actor required", what))
	}
	return nil
}

// shipper is the handler of the order shipment request.
type shipper interface {
	Handle(ctx context.Context, cmd command.ShipOrderForDispatchCommand) error
}

// receiptReceiver is the handler of the goods receipt request.
type receiptReceiver interface {
	Handle(ctx context.Context, cmd command.ReceiveGoodsReceiptCommand) error
}

// noteReturner is the handler of the debit note request.
type noteReturner interface {
	Handle(ctx context.Context, cmd command.ReturnDebitNoteGoodsCommand) error
}

// OrderDispatchStartedSubscriber ships the hold of an order Orders locked for a dispatch attempt
// (orders.order_dispatch_started.v1). The actor is the member who pressed Dispatch.
//
// arch-test:idempotency-via-dedup-ledger — the attempt id is the request id, decided once in
// inventory.stock_requests together with the shipment and the reply; a redelivery is answered again.
type OrderDispatchStartedSubscriber struct{ ship shipper }

// NewOrderDispatchStartedSubscriber wires the subscriber.
func NewOrderDispatchStartedSubscriber(ship shipper) *OrderDispatchStartedSubscriber {
	if ship == nil {
		panic("subscribers: NewOrderDispatchStartedSubscriber handler required")
	}
	return &OrderDispatchStartedSubscriber{ship: ship}
}

// Handle is the typed cqrs handler for orders.order_dispatch_started.v1.
func (s *OrderDispatchStartedSubscriber) Handle(ctx context.Context, evt *ordersevents.OrderDispatchStartedV1) error {
	if err := wellFormed("inventory ship-order-for-dispatch", evt.AttemptID, evt.TenantIDClaim, evt.RequestedByMembership); err != nil {
		return err
	}
	expected := make([]command.ProductQuantity, 0, len(evt.Items))
	for _, it := range evt.Items {
		expected = append(expected, command.ProductQuantity{ProductID: it.ProductID.String(), Quantity: it.Quantity})
	}
	if err := s.ship.Handle(ctx, command.ShipOrderForDispatchCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), RequestID: evt.AttemptID, OrderID: evt.OrderID, ConsignmentNoteID: evt.ConsignmentNoteID,
		Actor: membership.ID(evt.RequestedByMembership.String()), Expected: expected,
	}); err != nil {
		return fmt.Errorf("inventory ship-order-for-dispatch: %w", err)
	}
	return nil
}

// GoodsReceiptRecordedSubscriber takes the product lines of a recorded goods receipt into stock
// (purchase.goods_receipt_recorded.v1). The actor is the member who recorded the receipt.
//
// arch-test:idempotency-via-dedup-ledger — the receipt id is the request id, decided once in
// inventory.stock_requests together with the stock and the reply; a redelivery is answered again.
type GoodsReceiptRecordedSubscriber struct{ receive receiptReceiver }

// NewGoodsReceiptRecordedSubscriber wires the subscriber.
func NewGoodsReceiptRecordedSubscriber(receive receiptReceiver) *GoodsReceiptRecordedSubscriber {
	if receive == nil {
		panic("subscribers: NewGoodsReceiptRecordedSubscriber handler required")
	}
	return &GoodsReceiptRecordedSubscriber{receive: receive}
}

// Handle is the typed cqrs handler for purchase.goods_receipt_recorded.v1.
func (s *GoodsReceiptRecordedSubscriber) Handle(ctx context.Context, evt *purchaseevents.GoodsReceiptRecordedV1) error {
	if err := wellFormed("inventory receive-goods-receipt", evt.ReceiptID, evt.TenantIDClaim, evt.RecordedByMembership); err != nil {
		return err
	}
	lines := make([]command.ReceiptStockLine, 0, len(evt.Lines))
	for _, l := range evt.Lines {
		lines = append(lines, command.ReceiptStockLine{
			LineNo: l.LineNo, ProductID: product.ID(l.ProductID.String()), BatchNumber: l.BatchNumber,
			ManufactureDate: l.ManufactureDate, ExpiryDate: l.ExpiryDate, ManufacturerName: l.ManufacturerName,
			ManufacturingLicenceNumber: l.ManufacturingLicenceNumber, MRPPaise: l.MRPPaise, LandedRatePaise: l.LandedRatePaise, Quantity: l.Quantity,
		})
	}
	if err := s.receive.Handle(ctx, command.ReceiveGoodsReceiptCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), RequestID: evt.ReceiptID, Reference: evt.Number,
		Actor: membership.ID(evt.RecordedByMembership.String()), Lines: lines,
	}); err != nil {
		return fmt.Errorf("inventory receive-goods-receipt: %w", err)
	}
	return nil
}

// DebitNoteRecordedSubscriber sends the quarantined units of a recorded goods-return debit note back to the
// maker (purchase.debit_note_recorded.v1). The actor is the member who issued the note.
//
// arch-test:idempotency-via-dedup-ledger — the note id is the request id, decided once in
// inventory.stock_requests together with the return and the reply; a redelivery is answered again.
type DebitNoteRecordedSubscriber struct{ send noteReturner }

// NewDebitNoteRecordedSubscriber wires the subscriber.
func NewDebitNoteRecordedSubscriber(send noteReturner) *DebitNoteRecordedSubscriber {
	if send == nil {
		panic("subscribers: NewDebitNoteRecordedSubscriber handler required")
	}
	return &DebitNoteRecordedSubscriber{send: send}
}

// Handle is the typed cqrs handler for purchase.debit_note_recorded.v1.
func (s *DebitNoteRecordedSubscriber) Handle(ctx context.Context, evt *purchaseevents.DebitNoteRecordedV1) error {
	if err := wellFormed("inventory return-debit-note-goods", evt.NoteID, evt.TenantIDClaim, evt.RecordedByMembership); err != nil {
		return err
	}
	returns := make([]command.BatchQuantity, 0, len(evt.Returns))
	for _, r := range evt.Returns {
		returns = append(returns, command.BatchQuantity{BatchID: batch.ID(r.BatchID.String()), Quantity: r.Quantity})
	}
	if err := s.send.Handle(ctx, command.ReturnDebitNoteGoodsCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), RequestID: evt.NoteID, Reference: evt.Number,
		Actor: membership.ID(evt.RecordedByMembership.String()), Returns: returns,
	}); err != nil {
		return fmt.Errorf("inventory return-debit-note-goods: %w", err)
	}
	return nil
}
