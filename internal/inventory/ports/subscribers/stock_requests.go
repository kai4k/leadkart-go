package subscribers

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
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
	HandlerDebitNoteCancelled   = "inventory.subscribers.DebitNoteCancelled"
	// HandlerGoodsReceiptCancelRequested takes a cancelled receipt's units back out.
	HandlerGoodsReceiptCancelRequested = "inventory.subscribers.GoodsReceiptCancelRequested"
	// HandlerSalesReturnRequested takes a credit note's returned goods back into stock.
	HandlerSalesReturnRequested = "inventory.subscribers.SalesReturnRequested"
	// HandlerSalesReturnReversalRequested takes those goods out again when the credit note is reversed.
	HandlerSalesReturnReversalRequested = "inventory.subscribers.SalesReturnReversalRequested"
	// HandlerStockRequestAbandoned settles a Purchase request nobody wants to wait for any more.
	HandlerStockRequestAbandoned = "inventory.subscribers.StockRequestAbandoned"
	// HandlerSalesReturnReversalAbandoned settles a credit note's stock reversal nobody wants to wait for any more.
	HandlerSalesReturnReversalAbandoned = "inventory.subscribers.SalesReturnReversalAbandoned"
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
// Idempotent by dedup-ledger: the attempt id is the request id, decided once in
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
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: evt.AttemptID, OrderID: evt.OrderID, ConsignmentNoteID: evt.ConsignmentNoteID,
		Actor: memberid.ID(evt.RequestedByMembership.String()), Expected: expected,
	}); err != nil {
		return fmt.Errorf("inventory ship-order-for-dispatch: %w", err)
	}
	return nil
}

// GoodsReceiptRecordedSubscriber takes the product lines of a recorded goods receipt into stock
// (purchase.goods_receipt_recorded.v1). The actor is the member who recorded the receipt.
//
// Idempotent by dedup-ledger: the receipt id is the request id, decided once in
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
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: evt.ReceiptID, Reference: evt.Number,
		Actor: memberid.ID(evt.RecordedByMembership.String()), Lines: lines,
	}); err != nil {
		return fmt.Errorf("inventory receive-goods-receipt: %w", err)
	}
	return nil
}

// DebitNoteRecordedSubscriber sends the quarantined units of a recorded goods-return debit note back to the
// maker (purchase.debit_note_recorded.v1). The actor is the member who issued the note.
//
// Idempotent by dedup-ledger: the note id is the request id, decided once in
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
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: evt.NoteID, Reference: evt.Number,
		Actor: memberid.ID(evt.RecordedByMembership.String()), Returns: returns,
	}); err != nil {
		return fmt.Errorf("inventory return-debit-note-goods: %w", err)
	}
	return nil
}

// returnRestorer is the handler of a cancelled debit note.
type returnRestorer interface {
	Handle(ctx context.Context, cmd command.RestoreMakerReturnCommand) error
}

// DebitNoteCancelledSubscriber takes back the units a cancelled debit note had returned to the maker
// (purchase.debit_note_cancelled.v1). A note with no goods moves nothing. The actor is who cancelled it.
//
// Idempotent by dedup-ledger: decided once per note in inventory.stock_requests with the movements.
type DebitNoteCancelledSubscriber struct{ restore returnRestorer }

// NewDebitNoteCancelledSubscriber wires the subscriber.
func NewDebitNoteCancelledSubscriber(restore returnRestorer) *DebitNoteCancelledSubscriber {
	if restore == nil {
		panic("subscribers: NewDebitNoteCancelledSubscriber handler required")
	}
	return &DebitNoteCancelledSubscriber{restore: restore}
}

// Handle is the typed cqrs handler for purchase.debit_note_cancelled.v1.
func (s *DebitNoteCancelledSubscriber) Handle(ctx context.Context, evt *purchaseevents.DebitNoteCancelledV1) error {
	if len(evt.Returns) == 0 {
		return nil
	}
	if err := wellFormed("inventory restore-maker-return", evt.NoteID, evt.TenantIDClaim, evt.CancelledByMembership); err != nil {
		return err
	}
	returns := make([]command.BatchQuantity, 0, len(evt.Returns))
	for _, r := range evt.Returns {
		returns = append(returns, command.BatchQuantity{BatchID: batch.ID(r.BatchID.String()), Quantity: r.Quantity})
	}
	if err := s.restore.Handle(ctx, command.RestoreMakerReturnCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), NoteID: evt.NoteID, Reference: evt.Number,
		Actor: memberid.ID(evt.CancelledByMembership.String()), Returns: returns,
	}); err != nil {
		return fmt.Errorf("inventory restore-maker-return: %w", err)
	}
	return nil
}

// receiptReverser is the handler of the goods receipt cancellation request.
type receiptReverser interface {
	Handle(ctx context.Context, cmd command.ReverseGoodsReceiptCommand) error
}

// GoodsReceiptCancelRequestedSubscriber takes the units of a goods receipt being cancelled back out of their
// batches (purchase.goods_receipt_cancel_requested.v1). The actor is the member who asked to cancel.
//
// Idempotent by dedup-ledger: the cancel attempt is the request id, decided once in
// inventory.stock_requests together with the movements and the reply; a redelivery is answered again.
type GoodsReceiptCancelRequestedSubscriber struct{ reverse receiptReverser }

// NewGoodsReceiptCancelRequestedSubscriber wires the subscriber.
func NewGoodsReceiptCancelRequestedSubscriber(reverse receiptReverser) *GoodsReceiptCancelRequestedSubscriber {
	if reverse == nil {
		panic("subscribers: NewGoodsReceiptCancelRequestedSubscriber handler required")
	}
	return &GoodsReceiptCancelRequestedSubscriber{reverse: reverse}
}

// Handle is the typed cqrs handler for purchase.goods_receipt_cancel_requested.v1.
func (s *GoodsReceiptCancelRequestedSubscriber) Handle(ctx context.Context, evt *purchaseevents.GoodsReceiptCancelRequestedV1) error {
	if err := wellFormed("inventory reverse-goods-receipt", evt.RequestID, evt.TenantIDClaim, evt.RequestedByMembership); err != nil {
		return err
	}
	batches := make([]command.BatchQuantity, 0, len(evt.Batches))
	for _, b := range evt.Batches {
		batches = append(batches, command.BatchQuantity{BatchID: batch.ID(b.BatchID.String()), Quantity: b.Quantity, CostPaise: b.CostPaise})
	}
	if err := s.reverse.Handle(ctx, command.ReverseGoodsReceiptCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: evt.RequestID, ReceiptID: evt.ReceiptID, Number: evt.Number,
		Actor: memberid.ID(evt.RequestedByMembership.String()), Batches: batches,
	}); err != nil {
		return fmt.Errorf("inventory reverse-goods-receipt: %w", err)
	}
	return nil
}

// customerReturner is the handler of the sales return request.
type customerReturner interface {
	Handle(ctx context.Context, cmd command.ReceiveCustomerReturnCommand) error
}

// SalesReturnRequestedSubscriber takes the goods a credit note returns back into their batches
// (orders.sales_return_requested.v1). The actor is the member who wrote the note.
//
// Idempotent by dedup-ledger: the credit note id is the request id, kept in
// inventory.stock_requests together with the movements; a redelivery moves nothing.
type SalesReturnRequestedSubscriber struct{ receive customerReturner }

// NewSalesReturnRequestedSubscriber wires the subscriber.
func NewSalesReturnRequestedSubscriber(receive customerReturner) *SalesReturnRequestedSubscriber {
	if receive == nil {
		panic("subscribers: NewSalesReturnRequestedSubscriber handler required")
	}
	return &SalesReturnRequestedSubscriber{receive: receive}
}

// Handle is the typed cqrs handler for orders.sales_return_requested.v1.
func (s *SalesReturnRequestedSubscriber) Handle(ctx context.Context, evt *ordersevents.SalesReturnRequestedV1) error {
	noteID, err := uuid.Parse(evt.CreditNoteID)
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("inventory customer-return: credit note id: %w", err))
	}
	actor, err := uuid.Parse(evt.RequestedByMembershipID)
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("inventory customer-return: actor: %w", err))
	}
	if err := wellFormed("inventory customer-return", noteID, evt.TenantIDClaim, actor); err != nil {
		return err
	}
	lines := make([]command.CustomerReturnLine, 0, len(evt.Lines))
	for _, l := range evt.Lines {
		lines = append(lines, command.CustomerReturnLine{BatchID: batch.ID(l.BatchID), Quantity: l.Qty, Condition: l.Condition})
	}
	if err := s.receive.Handle(ctx, command.ReceiveCustomerReturnCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), CreditNoteID: noteID, Number: evt.Number,
		Actor: memberid.ID(evt.RequestedByMembershipID), Lines: lines,
	}); err != nil {
		return fmt.Errorf("inventory customer-return: %w", err)
	}
	return nil
}

// customerReturnReverser is the handler of the sales return reversal request.
type customerReturnReverser interface {
	Handle(ctx context.Context, cmd command.ReverseCustomerReturnCommand) error
}

// SalesReturnReversalRequestedSubscriber takes a reversed credit note's goods out of their batches
// (orders.sales_return_reversal_requested.v1). The actor is the member who asked for the reversal.
//
// Idempotent by dedup-ledger: the attempt id is the request id, decided once in
// inventory.stock_requests together with the movements and the reply; a redelivery is answered again.
type SalesReturnReversalRequestedSubscriber struct{ reverse customerReturnReverser }

// NewSalesReturnReversalRequestedSubscriber wires the subscriber.
func NewSalesReturnReversalRequestedSubscriber(reverse customerReturnReverser) *SalesReturnReversalRequestedSubscriber {
	if reverse == nil {
		panic("subscribers: NewSalesReturnReversalRequestedSubscriber handler required")
	}
	return &SalesReturnReversalRequestedSubscriber{reverse: reverse}
}

// Handle is the typed cqrs handler for orders.sales_return_reversal_requested.v1.
func (s *SalesReturnReversalRequestedSubscriber) Handle(ctx context.Context, evt *ordersevents.SalesReturnReversalRequestedV1) error {
	var ids [3]uuid.UUID
	for i, v := range []string{evt.RequestID, evt.CreditNoteID, evt.RequestedByMembershipID} {
		id, err := uuid.Parse(v)
		if err != nil {
			return messaging.NonRetryable(fmt.Errorf("inventory reverse-customer-return: id: %w", err))
		}
		ids[i] = id
	}
	if err := wellFormed("inventory reverse-customer-return", ids[0], evt.TenantIDClaim, ids[2]); err != nil {
		return err
	}
	lines := make([]command.CustomerReturnLine, 0, len(evt.Lines))
	for _, l := range evt.Lines {
		lines = append(lines, command.CustomerReturnLine{BatchID: batch.ID(l.BatchID), Quantity: l.Qty, Condition: l.Condition})
	}
	if err := s.reverse.Handle(ctx, command.ReverseCustomerReturnCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: ids[0], CreditNoteID: ids[1], Number: evt.Number,
		Actor: memberid.ID(evt.RequestedByMembershipID), Lines: lines,
	}); err != nil {
		return fmt.Errorf("inventory reverse-customer-return: %w", err)
	}
	return nil
}

// SalesReturnReversalAbandonedSubscriber settles a credit note's stock reversal Orders stopped waiting for
// (orders.sales_return_reversal_abandoned.v1): undecided it is refused, decided it is answered again.
//
// Idempotent by dedup-ledger: the attempt id is the request id, decided once in inventory.stock_requests.
type SalesReturnReversalAbandonedSubscriber struct{ abandon requestAbandoner }

// NewSalesReturnReversalAbandonedSubscriber wires the subscriber.
func NewSalesReturnReversalAbandonedSubscriber(abandon requestAbandoner) *SalesReturnReversalAbandonedSubscriber {
	if abandon == nil {
		panic("subscribers: NewSalesReturnReversalAbandonedSubscriber handler required")
	}
	return &SalesReturnReversalAbandonedSubscriber{abandon: abandon}
}

// Handle is the typed cqrs handler for orders.sales_return_reversal_abandoned.v1.
func (s *SalesReturnReversalAbandonedSubscriber) Handle(ctx context.Context, evt *ordersevents.SalesReturnReversalAbandonedV1) error {
	var ids [3]uuid.UUID
	for i, v := range []string{evt.RequestID, evt.CreditNoteID, evt.AbandonedByMembershipID} {
		id, err := uuid.Parse(v)
		if err != nil {
			return messaging.NonRetryable(fmt.Errorf("inventory abandon-customer-return-reversal: id: %w", err))
		}
		ids[i] = id
	}
	if err := wellFormed("inventory abandon-customer-return-reversal", ids[0], evt.TenantIDClaim, ids[2]); err != nil {
		return err
	}
	return s.abandon.Handle(ctx, command.AbandonStockRequestCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: ids[0], Kind: stockrequest.KindCustomerReturnReversal,
		SourceID: evt.CreditNoteID, Actor: memberid.ID(evt.AbandonedByMembershipID),
	})
}

// requestAbandoner is the handler of an abandoned request.
type requestAbandoner interface {
	Handle(ctx context.Context, cmd command.AbandonStockRequestCommand) error
}

// StockRequestAbandonedSubscriber settles a request Purchase stopped waiting for
// (purchase.stock_request_abandoned.v1): undecided it is refused, decided it is answered again.
//
// Idempotent by dedup-ledger: the request id is decided once in inventory.stock_requests.
type StockRequestAbandonedSubscriber struct{ abandon requestAbandoner }

// NewStockRequestAbandonedSubscriber wires the subscriber.
func NewStockRequestAbandonedSubscriber(abandon requestAbandoner) *StockRequestAbandonedSubscriber {
	if abandon == nil {
		panic("subscribers: NewStockRequestAbandonedSubscriber handler required")
	}
	return &StockRequestAbandonedSubscriber{abandon: abandon}
}

// Handle decides or replays the abandoned request; the command refuses a kind it does not know.
func (s *StockRequestAbandonedSubscriber) Handle(ctx context.Context, evt *purchaseevents.StockRequestAbandonedV1) error {
	if err := wellFormed("abandon stock request", evt.RequestID, evt.TenantIDClaim, evt.AbandonedByMembership); err != nil {
		return err
	}
	return s.abandon.Handle(ctx, command.AbandonStockRequestCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), RequestID: evt.RequestID, Kind: stockrequest.Kind(evt.Kind),
		SourceID: evt.SourceID.String(), Actor: memberid.ID(evt.AbandonedByMembership.String()),
	})
}
