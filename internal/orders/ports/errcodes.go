package ports

import "github.com/leadkart/leadkart-go/internal/common/settlement"

// Closed catalogue of error codes the Orders HTTP layer emits. Wire-stable.
const (
	errCodeInvalidBody        = "invalid_body"
	errCodeInvalidQuotationID = "invalid_quotation_id"
	errCodeInvalidOrderID     = "invalid_order_id"
	errCodeQuotationNotFound  = "quotation_not_found"
	errCodeLeadNotFound       = "lead_not_found"
	errCodeStatementTooLong   = "statement_too_long"
	errCodeOrderNotFound      = "order_not_found"
	errCodeInvoiceNotFound    = "invoice_not_found"
	errCodeInvalidTransition  = "invalid_state_transition"
	// errCodeOrderDispatchInProgress: the order is being dispatched (a dispatch attempt holds it), so it cannot be cancelled (409).
	errCodeOrderDispatchInProgress = "order_dispatch_in_progress"
	// errCodeOrderStockReleasePending: the order went back to quotation and Inventory has not released its stock yet, so
	// it cannot be confirmed (409).
	errCodeOrderStockReleasePending = "order_stock_release_pending"

	// errCodeOrderStockNotHeld: Inventory does not hold the order's stock, so it cannot be packed or invoiced.
	errCodeOrderStockNotHeld = "order_stock_not_held"
	// errCodeOrderStockNotShort: the order has no stock to ask for again.
	errCodeOrderStockNotShort = "order_stock_not_short"
	// errCodeShortageChoiceNotAllowed: the company's policy does not allow this choice for a short order (409).
	errCodeShortageChoiceNotAllowed = "order_shortage_choice_not_allowed"
	// errCodeOrderNothingAvailable: a short order has no unit to ship, so it cannot be cut (409).
	errCodeOrderNothingAvailable = "order_nothing_available"
	// errCodeOrderTokenWithdrawn: the money that paid a token_paid order's token is gone (its receipt cancelled, its cheque
	// line returned) and the order's own step is still on its way, so it cannot be confirmed (409).
	errCodeOrderTokenWithdrawn = "order_token_withdrawn"
	// errCodeOrderHasChequesInHand: cheques allocated to the order are still in hand or deposited, so it cannot be cancelled
	// until they are handed back or re-allocated (409, F3b); the body lists them.
	errCodeOrderHasChequesInHand = "order_has_cheques_in_hand"
	// errCodeOrderSettling: an invoice of an order that is cancelled and not settled yet is frozen: no credit source or
	// target, and no application in or out of it is reversed until the settlement runs (409, re-review N2).
	errCodeOrderSettling = "order_settling"
	// errCodeExceedsCredit: a refund on an order past its invoice's credit not yet applied, or past its money paid (409).
	errCodeExceedsCredit = settlement.CodeExceedsCredit
	// errCodeOrderNotPacked: the order is not packed (sent back to quotation, or cancelled), so it cannot be invoiced (409).
	errCodeOrderNotPacked  = "order_not_packed"
	errCodeInvoiceConflict = "invoice_already_exists"
	errCodePaymentConflict = settlement.CodePaymentDuplicateReference
	errCodeReasonRequired  = "reason_required"
	errCodePaymentNotFound = "payment_not_found"
	// errCodeNotPending: the step asked to try again, or the notice asked to dismiss, is not waiting (409).
	errCodeNotPending          = "not_pending"
	errCodeValidation          = "validation_failed"
	errCodeCustomerNotActive   = "customer_not_active"
	errCodeLicenceMissing      = "licence_missing"
	errCodeLicenceExpired      = "licence_expired"
	errCodeCreditNoteInvalid   = "credit_note_invalid"
	errCodeCreditNoteNotFound  = "credit_note_not_found"
	errCodeInvalidCreditNoteID = "invalid_credit_note_id"
	// errCodeStockExpired: the order holds stock inside the no-sale window or past its printed expiry (409).
	errCodeStockExpired = "order_stock_expired"
	// errCodeTaxBasisChanged: a GST state changed since the quotation was approved (409).
	errCodeTaxBasisChanged = "tax_basis_changed"
	// errCodeNumberSeriesFull: the invoice or credit-note series has no number left this financial year
	// within 16 characters (409; review I1).
	errCodeNumberSeriesFull = "number_series_full"
	// errCodeCreditNoteExceedsInvoice: the notes would add up to more than the invoice (422).
	errCodeCreditNoteExceedsInvoice = "credit_note_exceeds_invoice" //nolint:gosec // G101: error code, not a credential
	errCodeCreditNoteLimitReached   = "credit_note_limit_reached"   // creditnote.MaxCreditNotesPerInvoice (RG2-M11)
	// Credit note reversal: only a SuperAdmin takes back an opening bill's note (403); a debit note is not reversed,
	// a note is reversed once, and not while its goods are on their way in or out (409).
	errCodeSuperAdminRequired        = "super_admin_required"
	errCodeCreditNoteNotReversible   = "credit_note_not_reversible"   //nolint:gosec // G101: error code, not a credential
	errCodeCreditNoteAlreadyReversed = "credit_note_already_reversed" //nolint:gosec // G101: error code, not a credential
	errCodeCreditNoteGoodsPending    = "credit_note_goods_pending"    //nolint:gosec // G101: error code, not a credential
	// Returns (422, per field): more units than the invoice shipped from the batch, or a batch it did not ship from.
	errCodeReturnExceedsShipped = "return_exceeds_shipped"
	errCodeBatchNotOnLine       = "batch_not_on_line"
	// errCodeGoodsNotDispatched: units cannot come back before the order left (409).
	errCodeGoodsNotDispatched = "goods_not_dispatched"
	// A return against an opening bill: not a bill (409), or a bill still without its number (409).
	errCodeOpeningNotBill       = "opening_not_bill"
	errCodeOpeningNumberMissing = "opening_number_missing"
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
	// The company's discount rules, binding everyone (422).
	errCodeDiscountDisabled       = "discount_disabled"
	errCodeDiscountOverCompanyCap = "discount_over_company_cap"
	errCodeRateOverrideNotAllowed = "rate_override_not_allowed"
	// The conversion gate: the tip discount is above the converting member's limit with no approval (409).
	errCodeDiscountApprovalRequired = "discount_approval_required"
	// Approval requests.
	errCodeWithinLimit       = "within_limit"     // 409: nothing to ask, the requester's own limit covers it
	errCodeApprovalPending   = "approval_pending" // 409: one pending request per quotation / invoice
	errCodeAlreadyApproved   = "already_approved" // 409: the revision's discount is already approved
	errCodeApprovalNotFound  = "approval_not_found"
	errCodeInvalidApprovalID = "invalid_approval_id"
	errCodeInvalidSelection  = "invalid_selection"  // 400
	errCodeTooManyApprovals  = "too_many_approvals" // 400: more than a bulk approve takes
	errCodeNotDecider        = "not_decider"        // a bulk approve's skipped request
	errCodeInvalidBox        = "invalid_box"
	errCodeInvalidKind       = "invalid_kind"
	errCodeSelfDecision      = "self_decision"       // 403
	errCodeNotSenior         = "not_senior"          // 403: the decider does not outrank the requester
	errCodeOverDeciderLimit  = "over_your_limit"     // 403: above the decider's own limit
	errCodeNotPermitted      = "permission_required" // 403: the kind's approving permission
	errCodeNotRequester      = "not_requester"       // 403: only the requester withdraws
	errCodeApprovalInvalid   = "approval_invalid"
	// Write-offs.
	errCodeExceedsOutstanding = "exceeds_outstanding" // 422
	errCodeNoInvoice          = "no_invoice"          // 409: nothing is owed before the invoice
	// errCodeReceivableOpening: the invoice is issued and its receivable opens a moment later (orders.invoice_issued.v1);
	// money judged in that window is refused, to be tried again in a few seconds (409).
	errCodeReceivableOpening = "receivable_opening"
	errCodeWriteOffOutlived  = "write_off_outlived" // 409: the balance was settled while the request waited; it is closed
	errCodeWriteOffInvalid   = "write_off_invalid"
	errCodeWriteOffNotFound  = "write_off_not_found" // 404
	errCodeWriteOffReversed  = "already_reversed"    // 409: a write-off is reversed once
	// errCodeWriteOffNotReversible: the row is itself a reversal (409).
	errCodeWriteOffNotReversible = "reversal_not_reversible"
	// errCodeWriteOffLimitReached: the invoice already carries writeoff.MaxPerInvoice write-offs (422).
	errCodeWriteOffLimitReached = "write_off_limit_reached"
)

// Apply credit plan 2 Task 13: receipts, credit applications and advance refunds.
const (
	errCodeReceiptNotFound       = "receipt_not_found"
	errCodeAdvanceRefundNotFound = "advance_refund_not_found"
	// errCodeCreditApplicationNotFound: no such application or reversal in the caller's scope (404).
	errCodeCreditApplicationNotFound = "credit_application_not_found" //nolint:gosec // G101: error code, not a credential
	// errCodeCreditSourceNotFound / errCodeCreditTargetNotFound: an apply's opening or invoice source, or a line's
	// target, is not there (404; the target keyed applications[i].target_id).
	errCodeCreditSourceNotFound = "credit_source_not_found"
	errCodeCreditTargetNotFound = "credit_target_not_found"
	// errCodeInvalidFilter: the order list asked for a stock filter it does not know, or the credit-application list asked with none or several of party_id, source_id and target_id
	// (400; it takes exactly one).
	errCodeInvalidFilter = "invalid_filter"
	// errCodeOrderNotAwaitingToken: a receipt for an order that is not waiting for its token (409).
	errCodeOrderNotAwaitingToken = "order_not_awaiting_token"
	// errCodeReceiptTokenPending: the receipt waits for its order's answer, so it cannot be cancelled yet (409).
	errCodeReceiptTokenPending = "receipt_token_pending"
	// errCodeReceiptRefunded: the receipt has money refunded, so it cannot be cancelled (409).
	errCodeReceiptRefunded = "receipt_refunded"
	// errCodeOrderTransferNotReturned: an order_transfer receipt is cancelled only to undo a cheque of its order the bank
	// returned after the settlement, and none has (409).
	errCodeOrderTransferNotReturned = "order_transfer_not_returned"
	// errCodeOrderChoiceNotAllowed: the receipt's order does not offer that choice (as it stands now) (409).
	errCodeOrderChoiceNotAllowed = "order_choice_not_allowed"
	// errCodeDateInFuture: a receipt, application or refund dated after the company's business day (422, on its field).
	errCodeDateInFuture = "date_in_future"
)
