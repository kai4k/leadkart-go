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

	// Price integrity: every price on a line comes from the product master (422).
	errCodeProductNotFound = "product_not_found"
	errCodeProductInactive = "product_inactive"
	errCodeProductUnpriced = "product_unpriced"
	// errCodeProductHSNMissing: a quotation line's product has no HSN code (GSTR-1 needs one on every
	// taxable sale); the errors extension names the line's product_id.
	errCodeProductHSNMissing = "product_hsn_missing"
	// errCodeCustomerStateMissing: the customer lead has no state recorded, so the place of supply is
	// unknown and nothing is taxed on a guess (GOR-I1); the errors extension names customer_lead_id.
	errCodeCustomerStateMissing = "customer_state_missing"
	// errCodeCompanyGSTINMissing: the company has no GSTIN, so it may not charge GST (GOR-I2); Purchase
	// answers the same company with the same code.
	errCodeCompanyGSTINMissing = "company_gstin_missing"
	// The company's discount rules, binding everyone (422).
	errCodeDiscountDisabled       = "discount_disabled"
	errCodeDiscountOverCompanyCap = "discount_over_company_cap"
	errCodeRateOverrideNotAllowed = "rate_override_not_allowed"
	// The conversion gate: the tip discount is above the converting member's limit with no approval (409).
	errCodeDiscountApprovalRequired = "discount_approval_required"
	// Approval requests.
	errCodeWithinLimit        = "within_limit"     // 409: nothing to ask, the requester's own limit covers it
	errCodeApprovalPending    = "approval_pending" // 409: one pending request per quotation / invoice
	errCodeAlreadyApproved    = "already_approved" // 409: the revision's discount is already approved
	errCodeApprovalNotFound   = "approval_not_found"
	errCodeInvalidApprovalID  = "invalid_approval_id"
	errCodeInvalidBox         = "invalid_box"
	errCodeInvalidKind        = "invalid_kind"
	errCodeSelfDecision       = "self_decision"       // 403
	errCodeNotSenior          = "not_senior"          // 403: the decider does not outrank the requester
	errCodeOverDeciderLimit   = "over_your_limit"     // 403: above the decider's own limit
	errCodeNotPermitted       = "permission_required" // 403: the kind's approving permission
	errCodeImpersonationNoAct = "impersonation_cannot_decide"
	errCodeNotRequester       = "not_requester" // 403: only the requester withdraws
	errCodeApprovalInvalid    = "approval_invalid"
	// Write-offs.
	errCodeExceedsOutstanding = "exceeds_outstanding" // 422
	errCodeNoInvoice          = "no_invoice"          // 409: nothing is owed before the invoice
	errCodeWriteOffOutlived   = "write_off_outlived"  // 409: the balance was settled while the request waited; it is closed
	errCodeWriteOffInvalid    = "write_off_invalid"
	// errCodeWriteOffLimitReached: the invoice already carries writeoff.MaxPerInvoice write-offs (422).
	errCodeWriteOffLimitReached = "write_off_limit_reached"
)
