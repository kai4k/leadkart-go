package ports

// Closed catalogue of error codes the Dispatch HTTP layer emits. Wire-stable.
const (
	errCodeInvalidBody             = "invalid_body"
	errCodeInvalidConsignmentID    = "invalid_consignment_note_id"
	errCodeInvalidOrderID          = "invalid_order_id"
	errCodeInvalidSelection        = "invalid_selection"
	errCodeTooManyConsignmentNotes = "too_many_consignment_notes"
	errCodeInvalidCursor           = "invalid_cursor"
	errCodeInvalidStatusFilter     = "invalid_status_filter"
	errCodeInvalidFilter           = "invalid_filter"
	errCodeCustomerQueryTooShort   = "customer_query_too_short"
	errCodeCustomerQueryTooLong    = "customer_query_too_long"
	errCodeCustomerQueryTooBroad   = "customer_query_too_broad"
	errCodeSearchTooBroad          = "search_too_broad"
	errCodeOrderNotFound           = "order_not_found"
	errCodeDocketRequired          = "docket_number_required"
	errCodeReasonRequired          = "reason_required"
	errCodeConsignmentNoteNotFound = "consignment_note_not_found"
	errCodeConsignmentNoteConflict = "consignment_note_conflict"
	errCodeInvalidStatusTransition = "invalid_status_transition"
	errCodeDispatchInProgress      = "dispatch_in_progress"
	errCodeForbidden               = "forbidden"
	errCodeUnauthenticated         = "unauthenticated"
	errCodeInternalError           = "internal_error"
	errCodeInvalidConsignmentNote  = "invalid_consignment_note"
)
