package batch

// The columns of a stock ledger a movement lands in. A movement that does not change the stock on hand
// lands in none.
var (
	// LedgerReceived are the movements of the "in" column.
	LedgerReceived = []MovementType{MovementInbound, MovementCustomerReturn, MovementCustomerReturnQuarantine, MovementMakerReturnReversal}
	// LedgerIssued are the movements of the "out" column; the ledger holds them as negative quantities.
	LedgerIssued = []MovementType{MovementOutbound, MovementWriteOff, MovementReturnToMaker, MovementPurchaseReversal, MovementCustomerReturnReversal, MovementCustomerReturnQuarantineReversal}
	// LedgerAdjusted are the signed corrections.
	LedgerAdjusted = []MovementType{MovementAdjustment, MovementRebatchIn, MovementRebatchOut, MovementReversal}
)
