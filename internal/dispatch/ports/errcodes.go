package ports

// Closed catalogue of error codes the Dispatch HTTP layer emits. Wire-stable.
const (
	errCodeInvalidBody             = "invalid_body"
	errCodeInvalidConsignmentID    = "invalid_consignment_note_id"
	errCodeInvalidOrderID          = "invalid_order_id"
	errCodeInvalidCursor           = "invalid_cursor"
	errCodeInvalidPageSize         = "invalid_page_size"
	errCodeInvalidStatusFilter     = "invalid_status_filter"
	errCodeInvalidFilter           = "invalid_filter"
	errCodeOrderNotFound           = "order_not_found"
	errCodeDocketRequired          = "docket_number_required"
	errCodeReasonRequired          = "reason_required"
	errCodeConsignmentNoteNotFound = "consignment_note_not_found"
	errCodeConsignmentNoteConflict = "consignment_note_conflict"
	errCodeInvalidStatusTransition = "invalid_status_transition"
	errCodeOrderNotInvoiced        = "order_not_invoiced"
	errCodeOrderNotDispatchable    = "order_not_dispatchable"
	errCodeOrderStockExpired       = "order_stock_expired"
	errCodeOrderStockNotHeld       = "order_stock_not_held"
	errCodeOrderStockMismatch      = "order_stock_mismatch"
	errCodeForbidden               = "forbidden"
	errCodeUnauthenticated         = "unauthenticated"
	errCodeInternalError           = "internal_error"
)
