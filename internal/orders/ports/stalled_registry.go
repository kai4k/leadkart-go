package ports

import "github.com/leadkart/leadkart-go/internal/orders/app/query"

// StalledState is one way a step of the order sagas reads stalled (ADR 0086 section 5), with the route that is its person's
// way out. Every DTO field that carries a stall must be a producer of at least one state ([StalledStates]); a state's
// retry is a registered route, and the end-to-end test walks each state until it reads stalled, tries again and reads
// waiting afresh. A new stall without a state fails stalled_registry_test.go.
type StalledState struct {
	// Name is the state in a person's words.
	Name string
	// Cause is the key of the state: why the step reads stalled (query.StallCause), one per way a wait has its own way out. The test of its Try again is marked "// try-again: <cause>".
	Cause query.StallCause
	// Producers are the DTO fields ("Type.Field" of dto.go) that read stalled in this state.
	Producers []string
	// Retry is the route pattern of the Try again, as registered on the mux.
	Retry string
}

// StalledStates is every state the order and receipt reads call stalled. It is keyed by cause ([query.StallCause]): a producer is a DTO field of this package's dto.go, and a stall is asked through
// query.stalled (stalled_causes_test.go refuses a direct SagaStalled call in orders), so a new cause with no state fails. What it cannot see (M8): the
// purchase module (ports/dto_conversions.go) and dispatch call messaging.SagaStalled directly and have no registry, a DTO with another JSON name or in another
// package is not scanned, and a new kind of wait that reuses an existing cause constant passes: the cause is the reviewer's call, the test only
// proves that every declared cause has its route and its end-to-end scenario.
var StalledStates = []StalledState{
	{
		Cause:     query.StallTokenPending,
		Name:      "a token the order has not answered",
		Producers: []string{"OrderTokenDto.Stalled", "ReceiptRowDto.Stalled", "OrderDto.StalledReceipts"},
		Retry:     "POST /api/v1/orders/receipts/{receiptId}/retry",
	},
	{
		Cause:     query.StallTokenHeld,
		Name:      "a held token at its order's invoice",
		Producers: []string{"OrderTokenDto.Stalled", "ReceiptRowDto.Stalled", "OrderDto.StalledReceipts"},
		Retry:     "POST /api/v1/orders/receipts/{receiptId}/retry",
	},
	{
		Cause:     query.StallReceiptCancel,
		Name:      "a receipt cancel the order has not answered",
		Producers: []string{"ReceiptRowDto.Stalled"},
		Retry:     "POST /api/v1/orders/receipts/{receiptId}/cancellations/retry",
	},
	{
		Cause:     query.StallCancelSettlement,
		Name:      "a cancel whose settlement has not run",
		Producers: []string{"CancellationDto.Stalled"},
		Retry:     "POST /api/v1/orders/orders/{orderId}/cancellations/retry",
	},
	{
		Cause:     query.StallStockRelease,
		Name:      "a stock release Inventory has not answered",
		Producers: []string{"StockReleaseDto.Stalled"},
		Retry:     "POST /api/v1/orders/orders/{orderId}/stock-releases/retry",
	},
	{
		Cause:     query.StallStockReservation,
		Name:      "a reservation Inventory has not answered",
		Producers: []string{"OrderStockDto.Stalled"},
		Retry:     "POST /api/v1/orders/orders/{orderId}/stock-reservations",
	},
	{
		Cause:     query.StallRestock,
		Name:      "returned goods Inventory has not received",
		Producers: []string{"CreditNoteRestockDto.Stalled"},
		Retry:     "POST /api/v1/orders/credit-notes/{creditNoteId}/restocks/retry",
	},
	{
		Cause:     query.StallReversal,
		Name:      "returned goods Inventory has not taken out again",
		Producers: []string{"CreditNoteRestockDto.ReversalStalled"},
		Retry:     "POST /api/v1/orders/credit-notes/{creditNoteId}/reversals/retry",
	},
}
