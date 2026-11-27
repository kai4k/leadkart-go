package ports

// Closed catalogue of error codes the Orders HTTP layer emits. Wire-stable.
const (
	errCodeInvalidBody        = "invalid_body"
	errCodeInvalidQuotationID = "invalid_quotation_id"
	errCodeInvalidOrderID     = "invalid_order_id"
	errCodeQuotationNotFound  = "quotation_not_found"
	errCodeLeadNotFound       = "lead_not_found"
	errCodeOrderNotFound      = "order_not_found"
	errCodeInvoiceNotFound    = "invoice_not_found"
	errCodeInvalidTransition  = "invalid_state_transition"
	errCodeInvoiceConflict    = "invoice_already_exists"
	errCodePaymentConflict    = "payment_duplicate_reference"
	errCodeReasonRequired     = "reason_required"
	errCodeValidation         = "validation_failed"
	errCodeCreditNoteInvalid  = "credit_note_invalid"
	// errCodeTokenAlreadyPaid: the order's token payment was already recorded (409).
	errCodeTokenAlreadyPaid = "token_payment_already_recorded"
	// errCodeTokenRoute: POST /payments cannot take kind=token; use /token-payment (422).
	errCodeTokenRoute = "token_payment_route_required"
	// errCodeStockExpired: the order holds stock past its printed expiry, so it cannot be packed (409).
	errCodeStockExpired = "order_stock_expired"
	// errCodeCreditNoteExceedsInvoice: the notes would add up to more than the invoice (422).
	errCodeCreditNoteExceedsInvoice = "credit_note_exceeds_invoice" //nolint:gosec // G101: error code, not a credential
	errCodeCreditNoteLimitReached   = "credit_note_limit_reached"   // creditnote.MaxCreditNotesPerInvoice (RG2-M11)
	// List query errors (400): a bad filter or cursor names itself.
	errCodeInvalidCursor       = "invalid_cursor"
	errCodeInvalidPageSize     = "invalid_page_size"
	errCodeInvalidStatusFilter = "invalid_status_filter"
	errCodeInvalidCustomerLead = "invalid_customer_lead_id"
	errCodeInvalidPlacedFrom   = "invalid_placed_from"
	errCodeInvalidPlacedTo     = "invalid_placed_to"
	errCodeInvalidPlacedRange  = "invalid_placed_range"
	// the customer-name search (LB-10, a starts-with range over the name key): too short to narrow a
	// list, too long to be a name, or so common inside the caller's scope that its matches cannot be
	// bound into one list.
	errCodeCustomerQueryTooShort = "customer_query_too_short"
	errCodeCustomerQueryTooLong  = "customer_query_too_long"
	errCodeCustomerQueryTooBroad = "customer_query_too_broad"
	errCodeUnauthenticated       = "unauthenticated"
	errCodeInternalError         = "internal_error"
)
