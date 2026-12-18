package ports

// StalledState is one way a step of the order sagas reads stalled (ADR 0086 section 5), with the route that is its person's
// way out. Every DTO field that carries a stall must be a producer of at least one state ([StalledStates]); a state's
// retry is a registered route, and the end-to-end test walks each state until it reads stalled, tries again and reads
// waiting afresh. A new stall without a state fails stalled_registry_test.go.
type StalledState struct {
	// Name is the state in a person's words; the end-to-end scenarios are keyed by it.
	Name string
	// Producers are the DTO fields ("Type.Field" of dto.go) that read stalled in this state.
	Producers []string
	// Retry is the route pattern of the Try again, as registered on the mux.
	Retry string
}

// StalledStates is every state the order and receipt reads call stalled.
var StalledStates = []StalledState{
	{
		Name:      "a token the order has not answered",
		Producers: []string{"OrderTokenDto.Stalled", "ReceiptRowDto.Stalled", "OrderDto.StalledReceipts"},
		Retry:     "POST /api/v1/orders/receipts/{receiptId}/retry",
	},
	{
		Name:      "a held token at its order's invoice",
		Producers: []string{"OrderTokenDto.Stalled", "ReceiptRowDto.Stalled", "OrderDto.StalledReceipts"},
		Retry:     "POST /api/v1/orders/receipts/{receiptId}/retry",
	},
	{
		Name:      "a receipt cancel the order has not answered",
		Producers: []string{"ReceiptRowDto.Stalled"},
		Retry:     "POST /api/v1/orders/receipts/{receiptId}/cancellations/retry",
	},
	{
		Name:      "a cancel whose settlement has not run",
		Producers: []string{"CancellationDto.Stalled"},
		Retry:     "POST /api/v1/orders/orders/{orderId}/cancellations/retry",
	},
	{
		Name:      "a stock release Inventory has not answered",
		Producers: []string{"StockReleaseDto.Stalled"},
		Retry:     "POST /api/v1/orders/orders/{orderId}/stock-releases/retry",
	},
}
