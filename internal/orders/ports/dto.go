// Package ports holds the Orders module's inbound HTTP + subscriber adapters
// per ADR 0002 + the TDL hexagonal terminology canon.
//
// HTTP handlers translate request/response shapes into [app.Application]
// command + query calls. Per ADR 0046 the wire shapes here are MIRRORED in
// api/openapi.yaml — adding a route or field requires a paired spec update
// (CI-gated by the route-spec-drift test).
package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ----- Shared line item -----------------------------------------------------

// LineItemDto is one product line on a quotation / order / invoice, as Go priced it from the
// product master: list_rate_paise is the rate the discount is measured against; rate_overridden marks
// a quotation line whose sale rate a permitted member typed.
type LineItemDto struct {
	ProductID     string `json:"product_id"`
	SKU           string `json:"sku"`
	Description   string `json:"description,omitzero"`
	Quantity      int32  `json:"quantity"`
	UnitMrpPaise  int64  `json:"unit_mrp_paise,omitzero"`
	ListRatePaise int64  `json:"list_rate_paise,omitzero"`
	DiscountBps   int32  `json:"discount_bps"`
	UnitSalePaise int64  `json:"unit_sale_paise"`
	GstRateBps    int32  `json:"gst_rate_bps"`
	// HSN is the product's HSN code from the product master (PUR-I26); absent on a line priced before
	// it was kept.
	HSN            string `json:"hsn,omitzero"`
	RateOverridden bool   `json:"rate_overridden,omitzero"`
	// PriceSource is where list_rate_paise came from: a price list id, "product" or "mrp" ("" on lines
	// priced before price lists). PTSRateMissing flags a PTS customer whose lists name no rate here.
	PriceSource    string `json:"price_source,omitzero"`
	PTSRateMissing bool   `json:"pts_rate_missing,omitzero"`
	// SchemeID is the free-quantity scheme the line was priced under; FreeQuantity the units it gives,
	// worth nothing. Under discount-equivalent valuation DisplayQuantity (billed plus free) and
	// SchemeDiscountPaise (the free units at the line's rate) say how to show them.
	SchemeID            string `json:"scheme_id,omitzero"`
	FreeQuantity        int32  `json:"free_quantity,omitzero"`
	DisplayQuantity     int32  `json:"display_quantity,omitzero"`
	SchemeDiscountPaise int64  `json:"scheme_discount_paise,omitzero"`
	// Batches are the batches the line ships: invoice lines only.
	Batches []LineBatchDto `json:"batches,omitzero"`
}

// LineBatchDto is one batch on an invoice line; expiry_month is "YYYY-MM", manufactured_on "YYYY-MM-DD".
type LineBatchDto struct {
	BatchID          string `json:"batch_id"`
	BatchNumber      string `json:"batch_number"`
	ExpiryMonth      string `json:"expiry_month"`
	ManufacturerName string `json:"manufacturer_name"`
	ManufacturedOn   string `json:"manufactured_on,omitzero"`
	MRPPaise         int64  `json:"mrp_paise"`
	Quantity         int64  `json:"quantity"`
}

// SalesTaxDto is a sales document's GST by head (PUR-I26), embedded in the quotation, order and
// invoice: place_of_supply and company_state_code are GST state codes ("" when unknown); IGST when
// they differ, else CGST + SGST, each worked out per line and rounded half up; round_off_paise takes
// the total to the rupee where the company asks for it. tax_paise = cgst + sgst + igst and
// grand_total_paise = subtotal + tax + round-off.
type SalesTaxDto struct {
	PlaceOfSupply    string `json:"place_of_supply"`
	CompanyStateCode string `json:"company_state_code"`
	CGSTPaise        int64  `json:"cgst_paise"`
	SGSTPaise        int64  `json:"sgst_paise"`
	IGSTPaise        int64  `json:"igst_paise"`
	RoundOffPaise    int64  `json:"round_off_paise"`
}

// QuotationLineRequest is one line a caller asks for: the product, how many, and the discount off its
// list rate. Every MRP, GST rate, SKU and description comes from the product master; a body that
// carries one is refused (400 invalid_body), never trusted. unit_rate_paise, a typed sale rate in
// place of the discount, is taken only where the company allows a typed rate (pricing.rate_override)
// and the caller holds orders.quotations.override_rate (else 422 rate_override_not_allowed); it is at
// most the list rate, and the discount it makes counts against the caller's limit like any other.
type QuotationLineRequest struct {
	ProductID     string `json:"product_id"`
	Quantity      int32  `json:"quantity"`
	DiscountBps   int32  `json:"discount_bps,omitzero"`
	UnitRatePaise int64  `json:"unit_rate_paise,omitzero"`
	// SchemeID picks a free-quantity scheme for the line; Go works out the free units.
	SchemeID string `json:"scheme_id,omitzero"`
}

// ----- Quotation ------------------------------------------------------------

// CreateQuotationRequest is the body for POST /quotations.
type CreateQuotationRequest struct {
	CustomerLeadID string                 `json:"customer_lead_id"`
	Items          []QuotationLineRequest `json:"items"`
	Note           string                 `json:"note,omitzero"`
	// CreditTermsDays asks for credit terms for the order; longer than the customer's standard
	// needs orders.credit.manage when the order is confirmed.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
}

// CreateQuotationResponse returns the new quotation ID.
type CreateQuotationResponse struct {
	QuotationID string `json:"quotation_id"`
}

// ReviseQuotationRequest is the body for POST /quotations/{id}/revise.
type ReviseQuotationRequest struct {
	Items []QuotationLineRequest `json:"items"`
	Note  string                 `json:"note,omitzero"`
	// CreditTermsDays is the credit terms the revision asks for: a revision is whole, so absent goes back
	// to the customer's standard terms.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
}

// QuotationDiscountDto is the current revision's discount (its largest line discount) against the
// CALLER's own limit, and the approval request on that revision, if any.
type QuotationDiscountDto struct {
	Bps      int32                         `json:"bps"`
	LimitBps int32                         `json:"limit_bps"`
	Approval *QuotationDiscountApprovalDto `json:"approval,omitzero"`
}

// QuotationDiscountApprovalDto is the newest request on the revision.
type QuotationDiscountApprovalDto struct {
	RequestID      string `json:"request_id"`
	State          string `json:"state"`
	DecisionReason string `json:"decision_reason,omitzero"`
}

// QuotationPricingRulesDto is GET /orders/quotations/pricing-rules: the caller's own pricing rules,
// so the quote editor shows each line's discount against the caller's limit on a new quote and offers
// a typed rate only where it is taken.
type QuotationPricingRulesDto struct {
	// LimitBps is the largest line discount the caller may convert without an approval.
	LimitBps int32 `json:"limit_bps"`
	// DiscountEnabled is the company's discount switch.
	DiscountEnabled bool `json:"discount_enabled"`
	// CapBps is the company's cap, which no approval lifts.
	CapBps int32 `json:"cap_bps"`
	// RateOverrideAllowed: the company takes a typed rate and the caller may type one.
	RateOverrideAllowed bool `json:"rate_override_allowed"`
}

// RequestDiscountApprovalRequest is the body for POST /quotations/{id}/discount-approvals.
type RequestDiscountApprovalRequest struct {
	Reason string `json:"reason"`
}

// CreatedIDResponse is the answer of a create whose envelope is just the new id (ADR 0074).
type CreatedIDResponse struct {
	ID string `json:"id"`
}

// RejectQuotationRequest is the body for POST /quotations/{id}/reject.
type RejectQuotationRequest struct {
	Reason string `json:"reason"`
}

// ApproveQuotationResponse returns the Order seeded by approval.
type ApproveQuotationResponse struct {
	OrderID string `json:"order_id"`
}

// QuotationDto is the wire shape returned by GET /quotations/{id}.
type QuotationDto struct {
	ID                string        `json:"id"`
	TenantID          string        `json:"tenant_id"`
	NumberDisplay     string        `json:"number_display"`
	CustomerLeadID    string        `json:"customer_lead_id"`
	CustomerName      string        `json:"customer_name"`
	CustomerPhoneE164 string        `json:"customer_phone_e164,omitzero"`
	State             string        `json:"state"`
	RevisionNumber    int64         `json:"revision_number"`
	Items             []LineItemDto `json:"items"`
	SubtotalPaise     int64         `json:"subtotal_paise"`
	TaxPaise          int64         `json:"tax_paise"`
	GrandTotalPaise   int64         `json:"grand_total_paise"`
	SalesTaxDto
	RejectionReason string    `json:"rejection_reason,omitzero"`
	CreatedAt       time.Time `json:"created_at"`
	// Discount is on the single read and every write answer; the list leaves it out.
	Discount *QuotationDiscountDto `json:"discount,omitzero"`
	// CreditTermsDays is the credit terms the quotation asks for; absent means the customer's standard terms.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
	// LicenceWarning is none, expired, expiring_soon, unknown_expiry or missing, on the single read and
	// every write answer of a quotation with Schedule H, H1 or X goods; absent otherwise.
	LicenceWarning string `json:"licence_warning,omitzero"`
}

// ----- Order ----------------------------------------------------------------

// OrderDto is the wire shape returned by GET /orders/{id}.
type OrderDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version             int64         `json:"version"`
	ID                  string        `json:"id"`
	TenantID            string        `json:"tenant_id"`
	NumberDisplay       string        `json:"number_display"`
	ApprovedQuotationID string        `json:"approved_quotation_id"`
	CustomerLeadID      string        `json:"customer_lead_id"`
	CustomerName        string        `json:"customer_name"`
	CustomerPhoneE164   string        `json:"customer_phone_e164,omitzero"`
	State               string        `json:"state"`
	Items               []LineItemDto `json:"items"`
	SubtotalPaise       int64         `json:"subtotal_paise"`
	TaxPaise            int64         `json:"tax_paise"`
	GrandTotalPaise     int64         `json:"grand_total_paise"`
	SalesTaxDto
	// StockState is none, awaiting, held or short, on every read; Stock explains it on the single read and the order write
	// answers, absent from the list.
	StockState         string         `json:"stock_state"`
	Stock              *OrderStockDto `json:"stock,omitzero"`
	InvoiceID          string         `json:"invoice_id,omitzero"`
	ConsignmentNoteID  string         `json:"consignment_note_id,omitzero"`
	ConfirmedAt        *time.Time     `json:"confirmed_at,omitzero"`
	PackedAt           *time.Time     `json:"packed_at,omitzero"`
	InvoicedAt         *time.Time     `json:"invoiced_at,omitzero"`
	DispatchedAt       *time.Time     `json:"dispatched_at,omitzero"`
	DeliveredAt        *time.Time     `json:"delivered_at,omitzero"`
	CompletedAt        *time.Time     `json:"completed_at,omitzero"`
	CancelledAt        *time.Time     `json:"cancelled_at,omitzero"`
	CancellationReason string         `json:"cancellation_reason,omitzero"`
	CreatedAt          time.Time      `json:"created_at"`
	// Receivable is what the order's invoice owes, from Go's receivables projection: present on the
	// single read (and the order write answers) once the order is invoiced, to a caller holding
	// orders.invoices.read; absent from the list.
	Receivable *OrderReceivableDto `json:"receivable,omitzero"`
	// Token is the money that pays the order's token: present on the single read (and the order write answers) to a
	// caller holding orders.payments.read, once a token receipt was recorded for the order or a cheque line paid it;
	// absent from the list.
	Token *OrderTokenDto `json:"token,omitzero"`
	// StalledReceipts lists every receipt still earmarked to the order (pending, or held while its application to the
	// invoice waits) that has waited past the saga's stall time, the token's included; same audience as Token, absent
	// when none.
	StalledReceipts []StalledReceiptDto `json:"stalled_receipts,omitzero"`
	// ReceiptEffects lists the failed order steps of the order's receipt cancels (apply credit plan 2 T9): the person
	// chose what the order does and it could not be done (the order moved on, or the money on it changed). Go never
	// retries one: the person acts on the order. Same audience as Token; absent when none.
	ReceiptEffects []ReceiptEffectDto `json:"receipt_effects,omitzero"`
	// StockRelease is present while the order, sent back to quotation, waits for Inventory to release its stock: it
	// cannot be confirmed until then (409 order_stock_release_pending). On the single read, the order write answers and
	// the list row (read from the order's own row).
	StockRelease *StockReleaseDto `json:"stock_release,omitzero"`
	// Cancellation is a cancelled order's money and its settlement: on the single read (and the order write answers) to a
	// caller holding orders.payments.read; absent before the cancel.
	Cancellation *CancellationDto `json:"cancellation,omitzero"`
	// HeldMoney is the money the order holds that a cancel decides, and the choices the cancel accepts for it now: to a
	// caller holding orders.payments.read; absent when nothing is held or the order cannot be cancelled.
	HeldMoney *HeldMoneyDto `json:"held_money,omitzero"`
	// CreditTermsDays is the credit terms the order was confirmed under; CreditOverride is set when it
	// was confirmed past a credit hold; CreditWarnings is on a confirm answer only, when the company
	// warns instead of blocking.
	CreditTermsDays *int               `json:"credit_terms_days,omitzero"`
	CreditOverride  *CreditOverrideDto `json:"credit_override,omitzero"`
	CreditWarnings  []string           `json:"credit_warnings,omitzero"`
	// Advance is the advance the order's company asks and what is paid towards it: on the single read and the order write
	// answers once the order has left quotation_draft; absent from the list.
	Advance *OrderAdvanceDto `json:"advance,omitzero"`
	// DispatchGate says whether the company's dispatch rule is met: on the same reads once the order is invoiced.
	DispatchGate *OrderDispatchGateDto `json:"dispatch_gate,omitzero"`
	// BackorderOf, Backorders and Shortage are on the single read and the order write answers.
	BackorderOf *OrderRefDto      `json:"backorder_of,omitzero"`
	Backorders  []OrderRefDto     `json:"backorders,omitzero"`
	Shortage    *OrderShortageDto `json:"shortage,omitzero"`
	// ReductionReason and ReducedAt are set once a short order was cut to its available units.
	ReductionReason string     `json:"reduction_reason,omitzero"`
	ReducedAt       *time.Time `json:"reduced_at,omitzero"`
}

// OrderRefDto names the other order of a split: the one a backorder came from, or a backorder of this one.
type OrderRefDto struct {
	ID            string `json:"id"`
	NumberDisplay string `json:"number_display"`
}

// OrderShortageDto is what may be done now with a short confirmed order, besides waiting; Default is the company's
// preselected choice, absent when it is not one of them.
type OrderShortageDto struct {
	Choices []string `json:"choices"`
	Default string   `json:"default,omitzero"`
}

// AmendOrderRequest is the body of POST /orders/orders/{orderId}/amendments: the order's lines, whole.
type AmendOrderRequest struct {
	Items []QuotationLineRequest `json:"items"`
}

// ShortageChoiceRequest is the body of POST /orders/orders/{orderId}/shortage-choices; Reason is for partial_reduce.
type ShortageChoiceRequest struct {
	Choice string `json:"choice"`
	Reason string `json:"reason"`
}

// OrderStockDto is what Inventory answered about an order's stock. Stalled: the reservation has waited unanswered past
// the saga's stall time; POST .../stock-reservations asks again.
type OrderStockDto struct {
	State       string              `json:"state"`
	RequestedAt *time.Time          `json:"requested_at,omitzero"`
	Shortfalls  []StockShortfallDto `json:"shortfalls"`
	Gap         *StockGapDto        `json:"gap,omitzero"`
	Stalled     bool                `json:"stalled"`
}

// StockShortfallDto is a line Inventory could not hold in full.
type StockShortfallDto struct {
	ProductID         string `json:"product_id"`
	SKU               string `json:"sku"`
	Description       string `json:"description"`
	RequestedQuantity int64  `json:"requested_quantity"`
	AvailableQuantity int64  `json:"available_quantity"`
}

// StockGapDto is the batch that would serve the order once its missing Field is filled.
type StockGapDto struct {
	BatchID     string `json:"batch_id"`
	BatchNumber string `json:"batch_number"`
	Field       string `json:"field"`
}

// OrderAdvanceDto is the advance of one order. RequiredPaise is the amount kept at confirm, or the live policy's before
// it; Met is true when PaidPaise covers it or it was waived.
type OrderAdvanceDto struct {
	Mode          string `json:"mode"`
	RequiredPaise int64  `json:"required_paise"`
	PaidPaise     int64  `json:"paid_paise"`
	Met           bool   `json:"met"`
	Waived        bool   `json:"waived"`
}

// OrderDispatchGateDto is the dispatch gate of an invoiced order: the company's rule, what it asks (NeededPaise), what
// counts towards it (CountedPaise) and the order's share of cheques not yet cleared.
type OrderDispatchGateDto struct {
	Rule               string `json:"rule"`
	Met                bool   `json:"met"`
	NeededPaise        int64  `json:"needed_paise"`
	CountedPaise       int64  `json:"counted_paise"`
	ChequesInHandPaise int64  `json:"cheques_in_hand_paise"`
}

// OrderTokenDto is the money that pays an order's token: a receipt earmarked to the order (the token saga) or a cleared
// cheque line's payment. Earmark is the receipt's (pending: the order has not answered; held; applied: set against the
// invoice; released); Applying is true while the order is invoiced and the receipt still held; Stalled is true when a
// pending receipt or an application has waited past the saga's stall time. AmountPaise is the token's money from the
// receipt or the payment rows (0 for a cheque line the bank took back); AppliedPaise is what of an applied receipt
// reached the order's invoice (less than the amount when the invoice owed less; 0 before it is applied, and for a cheque).
type OrderTokenDto struct {
	Kind         string `json:"kind"`
	ReceiptID    string `json:"receipt_id,omitzero"`
	PaymentID    string `json:"payment_id,omitzero"`
	Number       string `json:"number"`
	AmountPaise  int64  `json:"amount_paise"`
	AppliedPaise int64  `json:"applied_paise"`
	Earmark      string `json:"earmark,omitzero"`
	Applying     bool   `json:"applying"`
	Stalled      bool   `json:"stalled"`
}

// CancellationDto is a cancelled order's money: what the person chose (none, keep_as_advance, refund) and its settlement
// (pending; settled with what was kept as an advance and refunded; failed with why: the invoice is still reversed and
// the receipts released, only the money choice failed, so nothing was kept or refunded and the person acts by hand). A
// pending settlement reads Stalled once it has waited past the saga's stall time; it never times out.
type CancellationDto struct {
	Money         string `json:"money"`
	Settlement    string `json:"settlement"`
	FailureReason string `json:"failure_reason,omitzero"`
	KeptPaise     int64  `json:"kept_paise"`
	RefundedPaise int64  `json:"refunded_paise"`
	Stalled       bool   `json:"stalled"`
	// ReturnedAfterSettlementPaise is the cheque money the bank returned on the order after its settlement (a cleared
	// cheque that bounced late); TransferReceiptID the settlement's order_transfer receipt that kept that money as an
	// advance, while it stands: the advance the return left unfunded, for the person to cancel. Both absent when nothing
	// came back.
	ReturnedAfterSettlementPaise int64  `json:"returned_after_settlement_paise,omitzero"`
	TransferReceiptID            string `json:"transfer_receipt_id,omitzero"`
}

// HeldMoneyDto is the money an order holds that a cancel decides: AmountPaise is what the cancel frees, Receipts the
// receipts earmarked to the order, Choices the money choices the cancel command accepts now (keep_as_advance, refund;
// the same rule, order.OfferCancelMoney), and BlockedBy what stops the cancel's money (cheques_in_hand,
// receivable_opening) when Choices is empty for that reason.
type HeldMoneyDto struct {
	AmountPaise int64                 `json:"amount_paise"`
	Receipts    []HeldMoneyReceiptDto `json:"receipts"`
	Choices     []string              `json:"choices"`
	BlockedBy   string                `json:"blocked_by,omitzero"`
}

// HeldMoneyReceiptDto is a receipt earmarked to the order.
type HeldMoneyReceiptDto struct {
	ID          string `json:"id"`
	Number      string `json:"number"`
	AmountPaise int64  `json:"amount_paise"`
}

// StockReleaseDto is an order's wait for its stock release: asked at RequestedAt; Stalled once the answer is overdue
// (messaging.SagaStalled). It never times out.
type StockReleaseDto struct {
	RequestedAt time.Time `json:"requested_at"`
	Stalled     bool      `json:"stalled"`
}

// StalledReceiptDto is a receipt earmarked to the order that has waited past the saga's stall time: pending since
// WaitingSince (it was recorded), or held since the order was invoiced (its application waits).
type StalledReceiptDto struct {
	ReceiptID    string    `json:"receipt_id"`
	Number       string    `json:"number"`
	Earmark      string    `json:"earmark"`
	WaitingSince time.Time `json:"waiting_since"`
}

// OrderReceivableDto is an order's invoice receivable on the order: outstanding = billed − net
// received (refunds and cheque returns negative) − credited − written off + bounce charges − applied in
// + applied out. The web shows Go's figure. The receivables list row is [ReceivableDto].
type OrderReceivableDto struct {
	BilledPaise      int64 `json:"billed_paise"`
	ReceivedPaise    int64 `json:"received_paise"`
	CreditedPaise    int64 `json:"credited_paise"`
	WrittenOffPaise  int64 `json:"written_off_paise"`
	ChargesPaise     int64 `json:"charges_paise"`
	AppliedInPaise   int64 `json:"applied_in_paise"`
	AppliedOutPaise  int64 `json:"applied_out_paise"`
	OutstandingPaise int64 `json:"outstanding_paise"`
}

// CreditOverrideDto records a confirm past a credit hold: who, why and when.
type CreditOverrideDto struct {
	ByMembershipID string `json:"by_membership_id"`
	// ByName is the overrider's display name ("" for a member gone from the directory).
	ByName string    `json:"by_name"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// ConfirmOrderRequest is the optional body of POST /orders/orders/{id}/confirm.
type ConfirmOrderRequest struct {
	// CreditOverrideReason confirms past a credit hold; it needs orders.credit.override.
	CreditOverrideReason string `json:"credit_override_reason,omitzero"`
	// CreditTermsDays asks for credit terms for this order; longer than the customer's standard needs
	// orders.credit.manage.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
}

// CreditHoldProblem is the 409 credit_hold body: the problem plus why, and the position judged: the exposure net of the
// credit to apply, the limit, and the credit to apply (which also covers the overdue part).
type CreditHoldProblem struct {
	httpanswer.Problem
	Reasons            []string `json:"reasons"`
	ExposurePaise      int64    `json:"exposure_paise"`
	LimitPaise         int64    `json:"limit_paise"`
	CreditToApplyPaise int64    `json:"credit_to_apply_paise"`
}

// AdvanceNotMetProblem is the 409 advance_not_met body of a confirm: the problem plus the advance due and the advance
// paid.
type AdvanceNotMetProblem struct {
	httpanswer.Problem
	RequiredPaise int64 `json:"required_paise"`
	PaidPaise     int64 `json:"paid_paise"`
}

// BelowAdvanceProblem is the 422 body of a token receipt below the advance its order owes: validation_failed with
// errors.amount_paise below_advance, plus the advance due.
type BelowAdvanceProblem struct {
	httpanswer.Problem
	RequiredPaise int64 `json:"required_paise"`
}

// ChequeOnOpenSlipProblem is the 409 cheque_on_open_slip of a single-cheque deposit or hand-back while a
// draft deposit slip holds the cheque: the slip's number, so the caller can say "on slip DS-0007".
type ChequeOnOpenSlipProblem struct {
	httpanswer.Problem
	SlipNumber string `json:"slip_number"`
}

// ListOrdersResponse is the wire shape returned by GET /orders/orders:
// the keyset envelope shared by every list (ADR 0038).
type ListOrdersResponse struct {
	Items      []OrderDto `json:"items"`
	HasMore    bool       `json:"has_more"`
	NextCursor string     `json:"next_cursor,omitempty"`
	// Sort is the sort the list applied (ADR 0089).
	Sort string `json:"sort"`
}

// ListQuotationsResponse is the wire shape returned by GET /orders/quotations.
type ListQuotationsResponse struct {
	Items      []QuotationDto `json:"items"`
	HasMore    bool           `json:"has_more"`
	NextCursor string         `json:"next_cursor,omitempty"`
	// Sort is the order the items are in, "key:dir".
	Sort string `json:"sort"`
}

// PackOrderRequest is the body for POST /orders/{id}/pack.
type PackOrderRequest struct {
	CarrierName        string     `json:"carrier_name"`
	BoxCount           int32      `json:"box_count"`
	WeightGrams        int64      `json:"weight_grams"`
	ExpectedDeliveryAt *time.Time `json:"expected_delivery_at,omitzero"`
}

// InvoiceOrderResponse returns the minted invoice + its display number.
type InvoiceOrderResponse struct {
	InvoiceID     string `json:"invoice_id"`
	NumberDisplay string `json:"number_display"`
}

// CancelOrderRequest is the body for POST /orders/{id}/cancel: why, and what the money on the order does (spec
// "Cancelling with money on it": the person decides). Money is required while money is on the order (keep_as_advance,
// refund); Refund goes with refund only and needs orders.payments.record.
type CancelOrderRequest struct {
	Reason string             `json:"reason"`
	Money  string             `json:"money,omitzero"`
	Refund *RefundInstruction `json:"refund,omitzero"`
}

// RefundInstruction is how money is paid back: a payment method (a cheque included, not order_transfer), the bank
// reference (optional) and the day (not after the business day, not before the money came in).
type RefundInstruction struct {
	Method    string `json:"method"`
	Reference string `json:"reference,omitzero"`
	// RefundedOn is a date, YYYY-MM-DD (400 invalid_date otherwise).
	RefundedOn string `json:"refunded_on"`
}

// ChequesInHandProblem is the 409 order_has_cheques_in_hand of a cancel while cheques allocated to the order are still in
// hand or deposited: they are listed, so the person hands them back or re-allocates them first.
type ChequesInHandProblem struct {
	httpanswer.Problem
	Cheques []ChequeInHandDto `json:"cheques"`
}

// ChequeInHandDto is a cheque allocated to the order that has not cleared yet.
type ChequeInHandDto struct {
	ID          string `json:"id"`
	Number      string `json:"number"`
	AmountPaise int64  `json:"amount_paise"`
	Status      string `json:"status"`
}

// ----- Payment / Invoice ----------------------------------------------------

// RecordPaymentRequest is the body for POST /orders/{id}/payments.
type RecordPaymentRequest struct {
	Kind              string `json:"kind"`
	Method            string `json:"method"`
	AmountPaise       int64  `json:"amount_paise"`
	ExternalReference string `json:"external_reference,omitzero"`
	Notes             string `json:"notes,omitzero"`
	// PaidOn is the day the refund was paid, YYYY-MM-DD (400 invalid_date otherwise); absent is today, the company's business
	// day. Not after today (422 paid_on date_in_future) and not before the newest money it pays back came in (422 paid_on
	// before_money).
	PaidOn string `json:"paid_on,omitzero"`
}

// RecordPaymentResponse returns the new payment ID.
type RecordPaymentResponse struct {
	PaymentID string `json:"payment_id"`
}

// PaymentDto is one row in the payments list.
type PaymentDto struct {
	ID                string    `json:"id"`
	OrderID           string    `json:"order_id"`
	Kind              string    `json:"kind"`
	Method            string    `json:"method"`
	AmountPaise       int64     `json:"amount_paise"`
	ExternalReference string    `json:"external_reference,omitzero"`
	ReceivedAt        time.Time `json:"received_at"`
	// ReversesPaymentID is the payment this one takes back.
	ReversesPaymentID string `json:"reverses_payment_id,omitzero"`
}

// ListPaymentsResponse wraps the payments list.
type ListPaymentsResponse struct {
	Payments []PaymentDto `json:"payments"`
	HasMore  bool         `json:"has_more"`
}

// InvoiceDto is the wire shape returned by GET /orders/invoices/{invoiceId} and GET /orders/orders/{id}/invoice.
type InvoiceDto struct {
	ID              string        `json:"id"`
	OrderID         string        `json:"order_id"`
	NumberDisplay   string        `json:"number_display"`
	Items           []LineItemDto `json:"items"`
	SubtotalPaise   int64         `json:"subtotal_paise"`
	TaxPaise        int64         `json:"tax_paise"`
	GrandTotalPaise int64         `json:"grand_total_paise"`
	SalesTaxDto
	// TaxLines is the per-HSN summary of the invoice (GSTR-1's HSN table): one row per HSN and rate,
	// adding up across the rows to subtotal_paise and tax_paise.
	TaxLines []TaxLineDto `json:"tax_lines"`
	IssuedAt time.Time    `json:"issued_at"`
	// IssuedBySupport is whether LeadKart support issued the invoice inside the company's operator scope (the person is
	// never named to the company, as CreditApplicationDto.created_by_support); false for a member's invoice.
	IssuedBySupport bool `json:"issued_by_support"`
	// CustomerLeadID is the customer billed, and Buyer is them as CRM had them at issue; a later edit changes neither.
	CustomerLeadID string          `json:"customer_lead_id"`
	Buyer          InvoiceBuyerDto `json:"buyer"`
	// Seller, PaymentDetails and Terms are the company as it printed itself at issue.
	Seller         InvoiceSellerDto  `json:"seller"`
	PaymentDetails InvoicePaymentDto `json:"payment_details"`
	Terms          InvoiceTermsDto   `json:"terms"`
	DueOn          string            `json:"due_on"`
	TermsDays      int               `json:"terms_days"`
	// AmountInWords is grand_total_paise in words: "Rupees … Only".
	AmountInWords string                 `json:"amount_in_words"`
	CreditNotes   []InvoiceCreditNoteDto `json:"credit_notes"`
}

// InvoiceBuyerDto is the customer as an invoice bills them.
type InvoiceBuyerDto struct {
	Name          string `json:"name"`
	ContactPerson string `json:"contact_person"`
	PhoneE164     string `json:"phone_e164"`
	Email         string `json:"email"`
	AddressLine1  string `json:"address_line1"`
	AddressLine2  string `json:"address_line2"`
	City          string `json:"city"`
	District      string `json:"district"`
	Pincode       string `json:"pincode"`
	StateCode     string `json:"state_code"`
	// GSTIN is empty for an unregistered buyer.
	GSTIN              string `json:"gstin"`
	PAN                string `json:"pan"`
	DrugLicenceNumbers string `json:"drug_licence_numbers"`
}

// InvoiceSellerDto is the company as an invoice prints it.
type InvoiceSellerDto struct {
	LegalName       string              `json:"legal_name"`
	DisplayName     string              `json:"display_name"`
	Street          string              `json:"street"`
	City            string              `json:"city"`
	District        string              `json:"district"`
	Pincode         string              `json:"pincode"`
	StateCode       string              `json:"state_code"`
	GSTIN           string              `json:"gstin"`
	PAN             string              `json:"pan"`
	Phone           string              `json:"phone"`
	Email           string              `json:"email"`
	Website         string              `json:"website"`
	Licences        []InvoiceLicenceDto `json:"licences"`
	LogoFileID      string              `json:"logo_file_id"`
	SignatureFileID string              `json:"signature_file_id"`
	SignatoryName   string              `json:"signatory_name"`
	SignatoryTitle  string              `json:"signatory_title"`
}

// InvoiceLicenceDto is a drug licence valid on the invoice date; valid_to is "" for one with no end.
type InvoiceLicenceDto struct {
	Forms   []string `json:"forms"`
	Number  string   `json:"number"`
	ValidTo string   `json:"valid_to"`
}

// InvoiceBankDto is the account to pay into, in full: the invoice prints it.
type InvoiceBankDto struct {
	Name          string `json:"name"`
	Bank          string `json:"bank"`
	Branch        string `json:"branch"`
	IFSC          string `json:"ifsc"`
	AccountNumber string `json:"account_number"`
}

// InvoicePaymentDto is how the invoice asks to be paid; bank is null when the company printed none.
type InvoicePaymentDto struct {
	Bank      *InvoiceBankDto `json:"bank"`
	UPIID     string          `json:"upi_id"`
	ShowUPIQR bool            `json:"show_upi_qr"`
}

// InvoiceTermsDto is the text printed under the invoice.
type InvoiceTermsDto struct {
	InvoiceTerms string `json:"invoice_terms"`
	Declaration  string `json:"declaration"`
	Jurisdiction string `json:"jurisdiction"`
}

// InvoiceCreditNoteDto names one credit note of the invoice.
type InvoiceCreditNoteDto struct {
	ID         string    `json:"id"`
	Number     string    `json:"number"`
	Kind       string    `json:"kind"`
	TotalPaise int64     `json:"total_paise"`
	IssuedAt   time.Time `json:"issued_at"`
}

// TaxLineDto is one row of an invoice's per-HSN summary. Each head is the sum of the lines' heads
// (each line rounded half up to the paisa); tax_amount_paise = cgst + sgst + igst.
type TaxLineDto struct {
	HSNCode           string `json:"hsn_code"`
	UQC               string `json:"uqc"`
	Quantity          int64  `json:"quantity"`
	GSTRateBps        int32  `json:"gst_rate_bps"`
	TaxableValuePaise int64  `json:"taxable_value_paise"`
	CGSTPaise         int64  `json:"cgst_paise"`
	SGSTPaise         int64  `json:"sgst_paise"`
	IGSTPaise         int64  `json:"igst_paise"`
	TaxAmountPaise    int64  `json:"tax_amount_paise"`
}

// ReceivableDto is one document's receivable: what is billed, received, credited and still owed,
// with its due date and the due status derived on the company's business date. Only status
// `overdue` is red. The document is an invoice (invoice_id and order_id set) or an opening receivable
// (opening_receivable_id set; invoice_number is the old books' bill number, empty for a difference).
// outstanding_paise is the stored settlement (plan 2 Task 11), already net of applied_in_paise, the customer credit
// applied to the bill by applications, and of applied_out_paise, the bill's own credit applied to other bills.
// customer_credit_to_apply_paise is the customer's credit not applied to any bill yet (the same for each of their bills).
// customer_phone_e164 is absent for a customer imported without a phone (workbook importer).
type ReceivableDto struct {
	DocumentKind               string    `json:"document_kind"`
	DocumentID                 string    `json:"document_id"`
	InvoiceID                  *string   `json:"invoice_id"`
	OrderID                    *string   `json:"order_id"`
	OpeningReceivableID        *string   `json:"opening_receivable_id"`
	CustomerLeadID             string    `json:"customer_lead_id"`
	CustomerName               string    `json:"customer_name"`
	CustomerPhoneE164          string    `json:"customer_phone_e164,omitzero"`
	InvoiceNumber              string    `json:"invoice_number"`
	IssuedAt                   time.Time `json:"issued_at"`
	DueOn                      string    `json:"due_on"`
	Status                     string    `json:"status"`
	DaysPastDue                int       `json:"days_past_due"`
	Bucket                     string    `json:"bucket"`
	BilledPaise                int64     `json:"billed_paise"`
	ReceivedPaise              int64     `json:"received_paise"`
	CreditedPaise              int64     `json:"credited_paise"`
	WrittenOffPaise            int64     `json:"written_off_paise"`
	ChargesPaise               int64     `json:"charges_paise"`
	OutstandingPaise           int64     `json:"outstanding_paise"`
	AppliedInPaise             int64     `json:"applied_in_paise"`
	AppliedOutPaise            int64     `json:"applied_out_paise"`
	CustomerCreditToApplyPaise int64     `json:"customer_credit_to_apply_paise"`
	// Settling: the invoice's order is cancelled and has no settlement yet; it is no target or source of credit (order_settling).
	Settling       bool       `json:"settling"`
	InChequesPaise int64      `json:"in_cheques_paise"`
	LastRemindedAt *time.Time `json:"last_reminded_at"`
}

// OpeningReceivableDto is one opening receivable (GET /orders/opening-receivables/{id}): what the customer
// owed at the cut-over, from the old books, with what was received since, the customer credit applied to it
// (applied_in_paise), its own credit applied to other bills (applied_out_paise: an opening credit as a source), what is
// still owed net of both and the due status on the business date. A credit (open_paise < 0) has no bucket: it is never aged.
// customer_phone_e164 is absent for a customer imported without a phone (workbook importer). missing_fields
// names a bill imported without its number (bill_number; PATCH fills it once). An on-account receipt's status
// is on_account: a credit, never due and never paid.
type OpeningReceivableDto struct {
	ID                string    `json:"id"`
	CustomerLeadID    string    `json:"customer_lead_id"`
	CustomerName      string    `json:"customer_name"`
	CustomerPhoneE164 string    `json:"customer_phone_e164,omitzero"`
	Kind              string    `json:"kind"`
	Number            string    `json:"number"`
	BillDate          string    `json:"bill_date"`
	DueOn             string    `json:"due_on"`
	TermsDays         int       `json:"terms_days"`
	BillAmountPaise   *int64    `json:"bill_amount_paise"`
	OpenPaise         int64     `json:"open_paise"`
	AppliedInPaise    int64     `json:"applied_in_paise"`
	AppliedOutPaise   int64     `json:"applied_out_paise"`
	OutstandingPaise  int64     `json:"outstanding_paise"`
	Status            string    `json:"status"`
	DaysPastDue       int       `json:"days_past_due"`
	Bucket            string    `json:"bucket,omitzero"`
	ImportID          string    `json:"import_id"`
	CreatedAt         time.Time `json:"created_at"`
	// MissingFields is the entry's gaps; never null.
	MissingFields []completeness.Gap `json:"missing_fields"`
	// CreditNotes are the returns noted against the bill, oldest first; never null.
	CreditNotes []CreditNoteDto `json:"credit_notes"`
	// CancelledAt is set once an entry typed wrong was cancelled: it owes nothing and stays as history.
	CancelledAt  *time.Time `json:"cancelled_at"`
	CancelReason string     `json:"cancel_reason"`
}

// FillOpeningReceivableRequest is PATCH /orders/opening-receivables/{id}: the number of a bill imported
// without one, filled once.
type FillOpeningReceivableRequest struct {
	BillNumber *string `json:"bill_number"`
}

// PaymentReminderDto is one entry of an invoice's reminder log.
type PaymentReminderDto struct {
	ID         string    `json:"id"`
	Channel    string    `json:"channel"`
	Note       string    `json:"note"`
	RemindedBy string    `json:"reminded_by"`
	RemindedAt time.Time `json:"reminded_at"`
}

// ReceivableDetailDto is a receivable with its reminder log, newest first.
type ReceivableDetailDto struct {
	ReceivableDto
	Reminders []PaymentReminderDto `json:"reminders"`
}

// ListReceivablesResponse is a keyset page of open receivables, oldest due date first by default.
type ListReceivablesResponse struct {
	Items      []ReceivableDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor"`
	// Sort is the applied sort, `key:dir`.
	Sort string `json:"sort"`
}

// ChangeDueDateRequest is the body of POST /orders/invoices/{invoiceId}/due-date.
type ChangeDueDateRequest struct {
	DueOn  string `json:"due_on"`
	Reason string `json:"reason"`
}

// LogReminderRequest is the body of POST /orders/invoices/{invoiceId}/reminders.
type LogReminderRequest struct {
	Channel string `json:"channel"`
	Note    string `json:"note"`
}

// ChequeAllocationDto is the part of a cheque that pays one order. OrderNumber and InvoiceNumber name it
// on a read (InvoiceNumber is "" before the order is invoiced); a write sends order_id and amount only.
type ChequeAllocationDto struct {
	OrderID       string `json:"order_id"`
	AmountPaise   int64  `json:"amount_paise"`
	OrderNumber   string `json:"order_number,omitempty"`
	InvoiceNumber string `json:"invoice_number,omitempty"`
}

// ChequeReturnDto is one bounce of a cheque: facts only (the legal clock is `legal` on the cheque).
type ChequeReturnDto struct {
	Presentation        int     `json:"presentation"`
	Reason              string  `json:"reason"`
	S138Eligible        bool    `json:"s138_eligible"`
	MemoReceivedOn      string  `json:"memo_received_on"`
	BankChargePaise     int64   `json:"bank_charge_paise"`
	CustomerChargePaise int64   `json:"customer_charge_paise"`
	ChargedOrderID      *string `json:"charged_order_id"`
	NoticeSentOn        *string `json:"notice_sent_on"`
	NoticeServedOn      *string `json:"notice_served_on"`
	SettledOn           *string `json:"settled_on"`
	ComplaintFiledOn    *string `json:"complaint_filed_on"`
}

// ChequeCorrectionDto is one step of a cheque taken back.
type ChequeCorrectionDto struct {
	Step                  string `json:"step"`
	Presentation          int    `json:"presentation"`
	UndoneDate            string `json:"undone_date"`
	Reason                string `json:"reason"`
	CorrectedByMembership string `json:"corrected_by_membership_id"`
	CorrectedAt           string `json:"corrected_at"`
}

// UndoChequeStepRequest takes back a deposit, clearance or settlement.
type UndoChequeStepRequest struct {
	Reason string `json:"reason"`
}

// ChequeLegalDto is the Section 138 NI Act clock of the latest bounce, derived on read.
type ChequeLegalDto struct {
	Stage          string  `json:"stage"`
	NoticeDueBy    *string `json:"notice_due_by"`
	PaymentDueBy   *string `json:"payment_due_by"`
	ComplaintFrom  *string `json:"complaint_from"`
	ComplaintBy    *string `json:"complaint_by"`
	NextDeadline   *string `json:"next_deadline"`
	NextDeadlineOf string  `json:"next_deadline_of"`
	DaysLeft       *int    `json:"days_left"`
}

// ChequeDto is one cheque of the register.
type ChequeDto struct {
	ID               string                `json:"id"`
	CustomerLeadID   string                `json:"customer_lead_id"`
	CustomerName     string                `json:"customer_name"`
	Number           string                `json:"number"`
	DraweeBank       string                `json:"drawee_bank"`
	DraweeIFSC       string                `json:"drawee_ifsc"`
	DraweeMICR       string                `json:"drawee_micr"`
	DrawerName       string                `json:"drawer_name"`
	AmountPaise      int64                 `json:"amount_paise"`
	ChequeDate       string                `json:"cheque_date"`
	ReceivedOn       string                `json:"received_on"`
	State            string                `json:"state"`
	Presentations    int                   `json:"presentations"`
	PostDated        bool                  `json:"post_dated"`
	StaleOn          string                `json:"stale_on"`
	DaysToDate       int                   `json:"days_to_date"`
	DaysToStale      int                   `json:"days_to_stale"`
	DepositedOn      *string               `json:"deposited_on"`
	ClearedOn        *string               `json:"cleared_on"`
	BouncedOn        *string               `json:"bounced_on"`
	ReturnedOn       *string               `json:"returned_on"`
	ReturnedReason   string                `json:"returned_reason"`
	Notes            string                `json:"notes"`
	UnallocatedPaise int64                 `json:"unallocated_paise"`
	Allocations      []ChequeAllocationDto `json:"allocations"`
	Returns          []ChequeReturnDto     `json:"returns"`
	Corrections      []ChequeCorrectionDto `json:"corrections"`
	Legal            *ChequeLegalDto       `json:"legal"`
}

// ListChequesResponse is a keyset page of cheques, oldest cheque date first.
type ListChequesResponse struct {
	Items      []ChequeDto `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor string      `json:"next_cursor"`
	// Sort is the sort the list applied (ADR 0089).
	Sort string `json:"sort"`
}

// RecordChequeRequest is the body of POST /orders/cheques. Dates are YYYY-MM-DD.
type RecordChequeRequest struct {
	CustomerLeadID string                `json:"customer_lead_id"`
	Number         string                `json:"number"`
	DraweeBank     string                `json:"drawee_bank"`
	DraweeIFSC     string                `json:"drawee_ifsc"`
	DraweeMICR     string                `json:"drawee_micr"`
	DrawerName     string                `json:"drawer_name"`
	AmountPaise    int64                 `json:"amount_paise"`
	ChequeDate     string                `json:"cheque_date"`
	ReceivedOn     string                `json:"received_on"`
	Notes          string                `json:"notes"`
	Allocations    []ChequeAllocationDto `json:"allocations"`
}

// ChequeSeriesItem is one cheque of a series: its own number, date, amount and allocations.
type ChequeSeriesItem struct {
	Number      string                `json:"number"`
	ChequeDate  string                `json:"cheque_date"`
	AmountPaise int64                 `json:"amount_paise"`
	Allocations []ChequeAllocationDto `json:"allocations"`
}

// RecordChequeSeriesRequest is the body of POST /orders/cheque-series: several cheques of one drawer
// (monthly PDCs), logged in one transaction. The drawer, bank and received day are shared.
type RecordChequeSeriesRequest struct {
	CustomerLeadID string             `json:"customer_lead_id"`
	DraweeBank     string             `json:"drawee_bank"`
	DraweeIFSC     string             `json:"drawee_ifsc"`
	DraweeMICR     string             `json:"drawee_micr"`
	DrawerName     string             `json:"drawer_name"`
	ReceivedOn     string             `json:"received_on"`
	Notes          string             `json:"notes"`
	Cheques        []ChequeSeriesItem `json:"cheques"`
}

// RecordChequeSeriesResponse names the cheques a series logged, in the order given.
type RecordChequeSeriesResponse struct {
	IDs []string `json:"ids"`
}

// SetChequeAllocationsRequest replaces the orders a cheque pays.
type SetChequeAllocationsRequest struct {
	Allocations []ChequeAllocationDto `json:"allocations"`
}

// ChequeDayRequest is the body of the steps that happen on a day (deposit, clear, re-present,
// settle); `on` defaults to the company's business date.
type ChequeDayRequest struct {
	On string `json:"on"`
}

// BounceChequeRequest is the bank's return memo.
type BounceChequeRequest struct {
	On              string `json:"on"`
	Reason          string `json:"reason"`
	MemoReceivedOn  string `json:"memo_received_on"`
	BankChargePaise int64  `json:"bank_charge_paise"`
	// CustomerChargePaise is the charge owed by the customer; omitted = the company's
	// payment.cheque_bounce_charge_paise.
	CustomerChargePaise *int64 `json:"customer_charge_paise,omitzero"`
	// ChargedOrderID is the order that owes the charge (one of the orders the cheque pays; any order of
	// the customer for a cheque that pays none); omitted = the first invoiced allocated order, else the
	// first allocated order.
	ChargedOrderID string `json:"charged_order_id,omitzero"`
}

// ReturnChequeRequest hands a cheque back to its drawer.
type ReturnChequeRequest struct {
	On     string `json:"on"`
	Reason string `json:"reason"`
}

// ChequeComplaintRequest records the day the Section 138 complaint was filed (defaults to the business date).
type ChequeComplaintRequest struct {
	FiledOn string `json:"filed_on"`
}

// ChequeNoticeRequest records the Section 138 demand notice.
type ChequeNoticeRequest struct {
	SentOn   string `json:"sent_on"`
	ServedOn string `json:"served_on"`
}

// CreditNoteDto is one credit note of an order (LB-9).
type CreditNoteDto struct {
	ID                string              `json:"id"`
	OrderID           string              `json:"order_id,omitzero"`
	InvoiceID         string              `json:"invoice_id,omitzero"`
	NumberDisplay     string              `json:"number_display"`
	Kind              string              `json:"kind"`
	Reason            string              `json:"reason"`
	TaxableValuePaise int64               `json:"taxable_value_paise"`
	CGSTPaise         int64               `json:"cgst_paise"`
	SGSTPaise         int64               `json:"sgst_paise"`
	IGSTPaise         int64               `json:"igst_paise"`
	RoundOffPaise     int64               `json:"round_off_paise"`
	AmountPaise       int64               `json:"amount_paise"`
	Lines             []CreditNoteLineDto `json:"lines"`
	IssuedAt          time.Time           `json:"issued_at"`
	// ReversesCreditNoteID is set on a debit note; Reversed on the credit note a debit note took back.
	ReversesCreditNoteID string `json:"reverses_credit_note_id,omitzero"`
	Reversed             bool   `json:"reversed,omitzero"`
	// Restock is set on a note that takes goods back.
	Restock *CreditNoteRestockDto `json:"restock,omitzero"`
}

// CreditNoteRestockDto is the wait for Inventory to receive a note's returned goods; Stalled offers "Try again".
type CreditNoteRestockDto struct {
	RequestedAt time.Time `json:"requested_at"`
	RestockedAt time.Time `json:"restocked_at,omitzero"`
	Stalled     bool      `json:"stalled"`
	// ReversalRequestedAt is set while Inventory is asked for the goods back, and kept with ReversalRefusal if it says no.
	ReversalRequestedAt time.Time `json:"reversal_requested_at,omitzero"`
	ReversalRefusal     string    `json:"reversal_refusal,omitzero"`
	// ReversalStalled offers "Try again" and "Stop waiting".
	ReversalStalled bool `json:"reversal_stalled,omitzero"`
}

// CreditNoteDetailDto is one credit note read by id, with the document it is against.
type CreditNoteDetailDto struct {
	CreditNoteDto
	Against CreditNoteAgainstDto `json:"against"`
}

// CreditNoteAgainstDto names the document a note credits.
type CreditNoteAgainstDto struct {
	Kind   string    `json:"kind"`
	ID     string    `json:"id"`
	Number string    `json:"number"`
	Date   time.Time `json:"date"`
}

// CreditNoteLineDto is one credited invoice line: its position on the invoice, product, HSN and rate,
// the taxable value credited and its tax by head (GOR-I6).
type CreditNoteLineDto struct {
	Line              int    `json:"line"`
	ProductID         string `json:"product_id"`
	HSNCode           string `json:"hsn_code"`
	GSTRateBps        int32  `json:"gst_rate_bps"`
	TaxableValuePaise int64  `json:"taxable_value_paise"`
	CGSTPaise         int64  `json:"cgst_paise"`
	SGSTPaise         int64  `json:"sgst_paise"`
	IGSTPaise         int64  `json:"igst_paise"`
	// Returns are the units taken back on the line; empty for a price correction.
	Returns []CreditNoteReturnDto `json:"returns"`
}

// CreditNoteReturnDto is units of one batch taken back; condition is saleable, expired or damaged. Free says they
// were given free: they come back as stock only, with no value and no tax.
type CreditNoteReturnDto struct {
	BatchID   string `json:"batch_id"`
	Qty       int64  `json:"qty"`
	Condition string `json:"condition"`
	Free      bool   `json:"free,omitzero"`
}

// ListCreditNotesResponse wraps the credit notes of an order, oldest first.
type ListCreditNotesResponse struct {
	CreditNotes []CreditNoteDto `json:"credit_notes"`
	HasMore     bool            `json:"has_more"`
}

// MintCreditNoteRequest is the body for POST
// /api/v1/orders/orders/{orderId}/credit-notes — an operator-driven
// post-delivery return or price correction (BRD §A-014): the invoice lines it
// credits, by taxable value (GOR-I6). Go works out each line's tax by head.
type MintCreditNoteRequest struct {
	Reason string                      `json:"reason"`
	Lines  []MintCreditNoteLineRequest `json:"lines"`
}

// MintCreditNoteLineRequest credits taxable value on one invoice line: Line is its position in the
// invoice's items (0-based), TaxableValuePaise the value before tax (returned units at the line's
// sale rate, or a correction).
type MintCreditNoteLineRequest struct {
	Line              int   `json:"line"`
	TaxableValuePaise int64 `json:"taxable_value_paise,omitzero"`
	// Returns are the units that came back; with them a zero TaxableValuePaise credits them at the line's own rate.
	Returns []CreditNoteReturnDto `json:"returns,omitzero"`
}

// MintOpeningCreditNoteRequest is the body for POST /api/v1/orders/opening-receivables/{id}/credit-notes: goods
// billed before the books began here, taken back by batch.
type MintOpeningCreditNoteRequest struct {
	Reason string                             `json:"reason"`
	Lines  []MintOpeningCreditNoteLineRequest `json:"lines"`
}

// MintOpeningCreditNoteLineRequest is one batch taken back, the taxable value credited per unit and the GST rate the
// old bill charged.
type MintOpeningCreditNoteLineRequest struct {
	ProductID        string `json:"product_id"`
	BatchID          string `json:"batch_id"`
	Qty              int64  `json:"qty"`
	Condition        string `json:"condition"`
	UnitTaxablePaise int64  `json:"unit_taxable_paise"`
	GSTRateBps       *int32 `json:"gst_rate_bps"`
	// Free units come back with no unit value.
	Free bool `json:"free,omitzero"`
}

// ----- Write-offs and approvals -----------------------------------------------

// PostWriteOffRequest is the body for POST /orders/orders/{orderId}/write-offs.
type PostWriteOffRequest struct {
	AmountPaise int64  `json:"amount_paise"`
	Reason      string `json:"reason"`
}

// PostWriteOffResponse is status posted (id is the write-off) or pending_approval (id is the request).
type PostWriteOffResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// ReverseWriteOffRequest is the body for POST /orders/orders/{orderId}/write-offs/{writeOffId}/reversals.
type ReverseWriteOffRequest struct {
	Reason string `json:"reason"`
}

// WriteOffDto is one write-off of an order.
type WriteOffDto struct {
	ID                string    `json:"id"`
	OrderID           string    `json:"order_id"`
	InvoiceID         string    `json:"invoice_id"`
	NumberDisplay     string    `json:"number_display"`
	AmountPaise       int64     `json:"amount_paise"`
	Reason            string    `json:"reason"`
	ApprovalRequestID string    `json:"approval_request_id,omitzero"`
	IssuedAt          time.Time `json:"issued_at"`
	// ReversesID is set on a reversal; ReversedByID on a write-off that has been taken back.
	ReversesID   string `json:"reverses_id,omitzero"`
	ReversedByID string `json:"reversed_by_id,omitzero"`
}

// ListWriteOffsResponse is the keyset envelope of an order's write-offs, oldest first.
type ListWriteOffsResponse struct {
	Items      []WriteOffDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// ApprovalDto is one discount or write-off request, with the caller's say on it.
type ApprovalDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version        int64  `json:"version"`
	ID             string `json:"id"`
	Kind           string `json:"kind"`  // discount | write_off
	State          string `json:"state"` // pending | approved | rejected | withdrawn | superseded
	Ref            string `json:"ref"`   // QT-0935 | SO-1042
	QuotationID    string `json:"quotation_id,omitzero"`
	RevisionNumber int64  `json:"revision_number,omitzero"`
	OrderID        string `json:"order_id,omitzero"`
	InvoiceID      string `json:"invoice_id,omitzero"`
	CustomerLeadID string `json:"customer_lead_id"`
	CustomerName   string `json:"customer_name"`
	// Value and Limit are basis points for a discount, paise for a write-off.
	Value          int64      `json:"value"`
	Limit          int64      `json:"limit"`
	RequesterID    string     `json:"requester_membership_id"`
	RequesterName  string     `json:"requester_name"`
	Reason         string     `json:"reason"`
	DecidedByID    string     `json:"decided_by_membership_id,omitzero"`
	DecidedByName  string     `json:"decided_by_name,omitzero"`
	DecidedAt      *time.Time `json:"decided_at,omitzero"`
	DecisionReason string     `json:"decision_reason,omitzero"`
	WriteOffID     string     `json:"write_off_id,omitzero"`
	CreatedAt      time.Time  `json:"created_at"`
	CanDecide      bool       `json:"can_decide"`
	CanWithdraw    bool       `json:"can_withdraw"`
}

// ListApprovalsResponse is the keyset envelope of GET /orders/approvals.
type ListApprovalsResponse struct {
	Items      []ApprovalDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitempty"`
	Sort       string        `json:"sort"`
}

// RejectApprovalRequest is the body for POST /orders/approvals/{id}/reject.
type RejectApprovalRequest struct {
	Reason string `json:"reason"`
}

// MintCreditNoteResponse returns the new credit-note id + gapless display number.
type MintCreditNoteResponse struct {
	CreditNoteID  string `json:"credit_note_id"`
	NumberDisplay string `json:"number_display"`
}

// ReverseCreditNoteRequest takes a wrong credit note back.
type ReverseCreditNoteRequest struct {
	Reason string `json:"reason"`
}

// ReverseCreditNoteResponse is the customer debit note; Waiting means the returned goods are still to leave stock.
type ReverseCreditNoteResponse struct {
	DebitNoteID   string `json:"debit_note_id,omitempty"`
	NumberDisplay string `json:"number_display,omitempty"`
	Waiting       bool   `json:"waiting"`
}

// ----- Receipts, credit applications, advance refunds (apply credit plan 2 Task 13) -----

// ReceiptEffectDto is a failed order step of a receipt cancel, on the order read: the receipt, why (order_moved_on |
// money_changed), the order's state then and when.
type ReceiptEffectDto struct {
	ReceiptID     string    `json:"receipt_id"`
	ReceiptNumber string    `json:"receipt_number"`
	Status        string    `json:"status"`
	Reason        string    `json:"reason"`
	OrderState    string    `json:"order_state"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// ApplicationLineDto is one application line: set amount_paise against the target (an invoice or an opening bill of
// the same customer).
type ApplicationLineDto struct {
	TargetKind  string `json:"target_kind"`
	TargetID    string `json:"target_id"`
	AmountPaise int64  `json:"amount_paise"`
}

// RecordReceiptRequest is the body of POST /orders/receipts: customer money received, applied to the named bills as it
// is entered (the rest stays on account), or, with order_id, the token of an order waiting for one (then no
// applications). received_on is a date, YYYY-MM-DD.
type RecordReceiptRequest struct {
	CustomerLeadID string               `json:"customer_lead_id"`
	AmountPaise    int64                `json:"amount_paise"`
	Method         string               `json:"method"`
	Reference      string               `json:"reference,omitzero"`
	ReceivedOn     string               `json:"received_on"`
	Notes          string               `json:"notes,omitzero"`
	OrderID        string               `json:"order_id,omitzero"`
	Applications   []ApplicationLineDto `json:"applications,omitzero"`
}

// CreatedNumberResponse is the answer of a create of a numbered document: its id and its number (ADR 0074).
type CreatedNumberResponse struct {
	ID     string `json:"id"`
	Number string `json:"number"`
}

// ReceiptRowDto is one receipt as the list shows it. received_on is a date; order_id the order it is earmarked to;
// earmark none | pending | held | applied | released, earmark_reason why a released one was released; stalled is true
// while it waits past the saga's stall time (pending for its order's answer, held while its order is invoiced, or
// cancelled while its order's step is on its way).
type ReceiptRowDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version        int64      `json:"version"`
	ID             string     `json:"id"`
	Number         string     `json:"number"`
	CustomerLeadID string     `json:"customer_lead_id"`
	CustomerName   string     `json:"customer_name"`
	AmountPaise    int64      `json:"amount_paise"`
	OnAccountPaise int64      `json:"on_account_paise"`
	RefundedPaise  int64      `json:"refunded_paise"`
	Method         string     `json:"method"`
	Reference      string     `json:"reference"`
	ReceivedOn     string     `json:"received_on"`
	OrderID        string     `json:"order_id,omitzero"`
	OrderNumber    string     `json:"order_number,omitzero"`
	Earmark        string     `json:"earmark"`
	EarmarkReason  string     `json:"earmark_reason,omitzero"`
	CancelledAt    *time.Time `json:"cancelled_at,omitzero"`
	Stalled        bool       `json:"stalled"`
}

// ListReceiptsResponse is GET /orders/receipts: the keyset envelope shared by every list (ADR 0038).
type ListReceiptsResponse struct {
	Items      []ReceiptRowDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitempty"`
	// Sort is the sort the list applied ("date:desc"), the default when none was asked (ADR 0089).
	Sort string `json:"sort"`
}

// OrderEffectDto is the outcome of a cancelled receipt's order step: pending, applied, or failed with why and the
// order's state then.
type OrderEffectDto struct {
	Status     string `json:"status"`
	Reason     string `json:"reason,omitzero"`
	OrderState string `json:"order_state,omitzero"`
	// Dismissal is present once a person dismissed the failed notice: the order read stops listing it, this history keeps it.
	Dismissal *EffectDismissalDto `json:"dismissal,omitzero"`
}

// EffectDismissalDto is a failed notice dismissed: when, why and by whom. dismissed_by_membership_id is absent when LeadKart
// support dismissed it (dismissed_by_support), the person is never named to the company.
type EffectDismissalDto struct {
	DismissedAt           time.Time `json:"dismissed_at"`
	Reason                string    `json:"reason"`
	DismissedByMembership string    `json:"dismissed_by_membership_id,omitzero"`
	DismissedBySupport    bool      `json:"dismissed_by_support"`
}

// AdvanceRefundDto is a refund of a receipt's money on account (RFD-0001), or the reversal of one: a reversal has no
// number and names the refund it undoes (reverses_id) with its reason; a refund undone names its reversal
// (reversed_by_id). refunded_on is a date.
type AdvanceRefundDto struct {
	ID           string `json:"id"`
	Number       string `json:"number,omitzero"`
	AmountPaise  int64  `json:"amount_paise"`
	Method       string `json:"method"`
	Reference    string `json:"reference"`
	RefundedOn   string `json:"refunded_on"`
	ReversesID   string `json:"reverses_id,omitzero"`
	ReversedByID string `json:"reversed_by_id,omitzero"`
	Reason       string `json:"reason,omitzero"`
}

// ReceiptDto is one receipt (GET /orders/receipts/{receiptId}): the row, its notes, who recorded it and when, its
// cancel (reason, and its author: a member, or LeadKart support never named), the outcome of its cancel's order step
// (null when none), the order an order_transfer came from, and its refunds, oldest first.
type ReceiptDto struct {
	ReceiptRowDto
	Notes                   string `json:"notes"`
	CancelReason            string `json:"cancel_reason,omitzero"`
	CancelledByMembershipID string `json:"cancelled_by_membership_id,omitzero"`
	CancelledBySupport      bool   `json:"cancelled_by_support"`
	CreatedByMembershipID   string `json:"created_by_membership_id,omitzero"`
	// CreatedBySupport is whether LeadKart support recorded the receipt inside the company's operator scope (the person is
	// never named; created_by_membership_id is then absent).
	CreatedBySupport bool               `json:"created_by_support"`
	CreatedAt        time.Time          `json:"created_at"`
	OrderEffect      *OrderEffectDto    `json:"order_effect"`
	FromOrderID      string             `json:"from_order_id,omitzero"`
	FromOrderNumber  string             `json:"from_order_number,omitzero"`
	Refunds          []AdvanceRefundDto `json:"refunds"`
	// Cancel is what cancelling the receipt offers now (AC3b): the choices the cancel accepts, from the rule it runs.
	Cancel ReceiptCancelDto `json:"cancel"`
}

// CancelReceiptRequest is the body of POST /orders/receipts/{receiptId}/cancellations: why, the person's choice for a
// token receipt's order (back_to_quotation | keep | cancel_order), and, with cancel_order, the order cancel's money
// fields.
type CancelReceiptRequest struct {
	Reason string             `json:"reason"`
	Order  string             `json:"order,omitzero"`
	Money  string             `json:"money,omitzero"`
	Refund *RefundInstruction `json:"refund,omitzero"`
}

// DismissOrderEffectRequest is the body of POST /orders/receipts/{receiptId}/effect-dismissals: why the failed notice is
// dismissed, 10 to 500 characters.
type DismissOrderEffectRequest struct {
	Reason string `json:"reason"`
}

// RefundAdvanceRequest is the body of POST /orders/receipts/{receiptId}/refunds: money on the receipt's account paid
// back. refunded_on is a date, YYYY-MM-DD.
type RefundAdvanceRequest struct {
	AmountPaise int64  `json:"amount_paise"`
	Method      string `json:"method"`
	Reference   string `json:"reference,omitzero"`
	RefundedOn  string `json:"refunded_on"`
	Notes       string `json:"notes,omitzero"`
}

// ReasonRequest is the body of a reversal: why.
type ReasonRequest struct {
	Reason string `json:"reason"`
}

// ApplyCreditRequest is the body of POST /orders/credit-applications: set a customer's credit (a receipt on account, an
// opening credit, an overpaid invoice) against the customer's bills. applied_on is a date, YYYY-MM-DD (the business day
// when left out).
type ApplyCreditRequest struct {
	PartyID      string               `json:"party_id"`
	SourceKind   string               `json:"source_kind"`
	SourceID     string               `json:"source_id"`
	AppliedOn    string               `json:"applied_on,omitzero"`
	Applications []ApplicationLineDto `json:"applications"`
}

// CreditApplicationDto is one entry of the credit-application list (apply credit plan 2 T14; plan 1's shape): an
// application of a customer's credit (a receipt's money on account, an opening credit, an overpaid invoice) to an
// invoice or an opening bill, or a reversal (reverses_id set) undoing one. The numbers are as people know them
// (RCT-0001, the invoice's number, the opening's own, maybe empty); created_by_membership_id is the member who wrote
// it, absent when LeadKart support did (created_by_support).
type CreditApplicationDto struct {
	ID                    string    `json:"id"`
	PartyID               string    `json:"party_id"`
	SourceKind            string    `json:"source_kind"`
	SourceID              string    `json:"source_id"`
	SourceNumber          string    `json:"source_number"`
	TargetKind            string    `json:"target_kind"`
	TargetID              string    `json:"target_id"`
	TargetNumber          string    `json:"target_number"`
	AmountPaise           int64     `json:"amount_paise"`
	AppliedOn             string    `json:"applied_on"`
	ReversesID            string    `json:"reverses_id,omitzero"`
	ReversedByID          string    `json:"reversed_by_id,omitzero"`
	Reason                string    `json:"reason"`
	CreatedAt             time.Time `json:"created_at"`
	CreatedByMembershipID string    `json:"created_by_membership_id,omitzero"`
	CreatedBySupport      bool      `json:"created_by_support"`
}

// ListCreditApplicationsResponse is GET /orders/credit-applications: the keyset envelope shared by every list (ADR 0038).
type ListCreditApplicationsResponse struct {
	Items      []CreditApplicationDto `json:"items"`
	HasMore    bool                   `json:"has_more"`
	NextCursor string                 `json:"next_cursor,omitempty"`
}

// CustomerCreditDto is one credit of a customer still to apply: a receipt's money on account, an opening credit or an
// overpaid invoice, with its number, its date (the one an application of it is checked against) and what it holds.
type CustomerCreditDto struct {
	SourceKind     string `json:"source_kind"`
	SourceID       string `json:"source_id"`
	Number         string `json:"number"`
	Date           string `json:"date"`
	AvailablePaise int64  `json:"available_paise"`
	// Settling: an invoice credit of a cancelled order with no settlement yet; it cannot be a source (order_settling).
	Settling bool `json:"settling"`
}

// CustomerCreditsDto is GET /orders/customers/{customerLeadId}/credits: what stands to the customer's credit, oldest
// date first, and their sum (the customer account's credit_to_apply_paise).
type CustomerCreditsDto struct {
	CreditToApplyPaise int64               `json:"credit_to_apply_paise"`
	Credits            []CustomerCreditDto `json:"credits"`
}

// CustomerStatementDto is GET /orders/customers/{customerLeadId}/statements: what the customer owes and why over
// [from, to]. A positive balance is owed by the customer (Dr), a negative one is held for them (Cr).
type CustomerStatementDto struct {
	CustomerLeadID      string              `json:"customer_lead_id"`
	CustomerName        string              `json:"customer_name"`
	CustomerPhoneE164   string              `json:"customer_phone_e164,omitempty"`
	From                string              `json:"from"`
	To                  string              `json:"to"`
	OpeningBalancePaise int64               `json:"opening_balance_paise"`
	TotalDebitPaise     int64               `json:"total_debit_paise"`
	TotalCreditPaise    int64               `json:"total_credit_paise"`
	ClosingBalancePaise int64               `json:"closing_balance_paise"`
	Entries             []StatementEntryDto `json:"entries"`
	OpenBills           []StatementBillDto  `json:"open_bills"`
	AsOf                time.Time           `json:"as_of"`
}

// StatementEntryDto is one line of a statement. An application has no debit or credit: applied_paise is what it moved.
type StatementEntryDto struct {
	Date         string `json:"date"`
	Kind         string `json:"kind"`
	DocumentKind string `json:"document_kind"`
	DocumentID   string `json:"document_id"`
	Number       string `json:"number"`
	Narration    string `json:"narration"`
	DebitPaise   int64  `json:"debit_paise"`
	CreditPaise  int64  `json:"credit_paise"`
	AppliedPaise int64  `json:"applied_paise,omitempty"`
	BalancePaise int64  `json:"balance_paise"`
}

// StatementBillDto is one unpaid bill of the statement's customer now.
type StatementBillDto struct {
	DocumentKind     string `json:"document_kind"`
	DocumentID       string `json:"document_id"`
	Number           string `json:"number"`
	Date             string `json:"date"`
	DueOn            string `json:"due_on"`
	AmountPaise      int64  `json:"amount_paise"`
	OutstandingPaise int64  `json:"outstanding_paise"`
	DaysOverdue      int    `json:"days_overdue"`
}

// ReceiptCancelDto is what cancelling a receipt offers now, from the rules `POST /receipts/{id}/cancellations` runs:
// Refusal is the code the cancel would answer (receipt_already_cancelled, receipt_token_pending, receipt_refunded,
// order_transfer_not_returned, order_settling) when it cannot be cancelled, else absent; OrderChoices the `order` values
// it accepts (back_to_quotation, keep, cancel_order; none for a receipt that keeps no order waiting); Money, when
// cancel_order is offered, the money cancelling the order frees besides this receipt and the `money` values for it
// (its receipts are always empty).
type ReceiptCancelDto struct {
	Refusal      string        `json:"refusal,omitzero"`
	OrderChoices []string      `json:"order_choices"`
	Money        *HeldMoneyDto `json:"money,omitzero"`
}

// InvoiceRowDto is one row of GET /orders/invoices. customer_name and buyer_gstin are what the invoice
// was issued to; due_on is a business date.
type InvoiceRowDto struct {
	ID               string    `json:"id"`
	NumberDisplay    string    `json:"number_display"`
	IssuedAt         time.Time `json:"issued_at"`
	OrderID          string    `json:"order_id"`
	CustomerLeadID   string    `json:"customer_lead_id"`
	CustomerName     string    `json:"customer_name"`
	BuyerGSTIN       string    `json:"buyer_gstin"`
	PlaceOfSupply    string    `json:"place_of_supply"`
	TaxablePaise     int64     `json:"taxable_paise"`
	CGSTPaise        int64     `json:"cgst_paise"`
	SGSTPaise        int64     `json:"sgst_paise"`
	IGSTPaise        int64     `json:"igst_paise"`
	RoundOffPaise    int64     `json:"round_off_paise"`
	GrandTotalPaise  int64     `json:"grand_total_paise"`
	OutstandingPaise int64     `json:"outstanding_paise"`
	DueOn            string    `json:"due_on"`
	// Status is open, overdue, paid or cancelled; a cancelled invoice owes nothing.
	Status string `json:"status"`
}

// ListInvoicesResponse is a page of GET /orders/invoices.
type ListInvoicesResponse struct {
	Items      []InvoiceRowDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor"`
	// Sort is the applied sort, `key:dir`.
	Sort string `json:"sort"`
}
