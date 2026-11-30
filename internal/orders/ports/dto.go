// Package ports holds the Orders module's inbound HTTP + subscriber adapters
// per ADR 0002 + the TDL hexagonal terminology canon.
//
// HTTP handlers translate request/response shapes into [app.Application]
// command + query calls. Per ADR 0046 the wire shapes here are MIRRORED in
// api/openapi.yaml — adding a route or field requires a paired spec update
// (CI-gated by the route-spec-drift test).
package ports

import "time"

// ----- Shared line item -----------------------------------------------------

// LineItemDto is one product line on a quotation / order / invoice, as Go priced it from the
// product master: list_rate_paise is the rate the discount is measured against; rate_overridden marks
// a quotation line whose sale rate a permitted member typed.
type LineItemDto struct {
	ProductID      string `json:"product_id"`
	SKU            string `json:"sku"`
	Description    string `json:"description,omitzero"`
	Quantity       int32  `json:"quantity"`
	UnitMrpPaise   int64  `json:"unit_mrp_paise,omitzero"`
	ListRatePaise  int64  `json:"list_rate_paise,omitzero"`
	DiscountBps    int32  `json:"discount_bps"`
	UnitSalePaise  int64  `json:"unit_sale_paise"`
	GstRateBps     int32  `json:"gst_rate_bps"`
	RateOverridden bool   `json:"rate_overridden,omitzero"`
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
}

// ----- Quotation ------------------------------------------------------------

// CreateQuotationRequest is the body for POST /quotations.
type CreateQuotationRequest struct {
	CustomerLeadID string                 `json:"customer_lead_id"`
	Items          []QuotationLineRequest `json:"items"`
	Note           string                 `json:"note,omitzero"`
}

// CreateQuotationResponse returns the new quotation ID.
type CreateQuotationResponse struct {
	QuotationID string `json:"quotation_id"`
}

// ReviseQuotationRequest is the body for POST /quotations/{id}/revise.
type ReviseQuotationRequest struct {
	Items []QuotationLineRequest `json:"items"`
	Note  string                 `json:"note,omitzero"`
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
	RejectionReason   string        `json:"rejection_reason,omitzero"`
	CreatedAt         time.Time     `json:"created_at"`
	// Discount is on the single read and every write answer; the list leaves it out.
	Discount *QuotationDiscountDto `json:"discount,omitzero"`
}

// ----- Order ----------------------------------------------------------------

// OrderDto is the wire shape returned by GET /orders/{id}.
type OrderDto struct {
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
	InvoiceID           string        `json:"invoice_id,omitzero"`
	ConsignmentNoteID   string        `json:"consignment_note_id,omitzero"`
	ConfirmedAt         *time.Time    `json:"confirmed_at,omitzero"`
	PackedAt            *time.Time    `json:"packed_at,omitzero"`
	InvoicedAt          *time.Time    `json:"invoiced_at,omitzero"`
	DispatchedAt        *time.Time    `json:"dispatched_at,omitzero"`
	DeliveredAt         *time.Time    `json:"delivered_at,omitzero"`
	CompletedAt         *time.Time    `json:"completed_at,omitzero"`
	CancelledAt         *time.Time    `json:"cancelled_at,omitzero"`
	CancellationReason  string        `json:"cancellation_reason,omitzero"`
	CreatedAt           time.Time     `json:"created_at"`
	// Receivable is what the order's invoice owes, from Go's receivables projection: present on the
	// single read (and the order write answers) once the order is invoiced, to a caller holding
	// orders.invoices.read; absent from the list.
	Receivable *ReceivableDto `json:"receivable,omitzero"`
}

// ReceivableDto is an invoice's receivable: outstanding = billed − net received − credited −
// written off (and, with the receivables work, + bounce charges). The web shows Go's figure.
type ReceivableDto struct {
	BilledPaise      int64 `json:"billed_paise"`
	ReceivedPaise    int64 `json:"received_paise"`
	CreditedPaise    int64 `json:"credited_paise"`
	WrittenOffPaise  int64 `json:"written_off_paise"`
	OutstandingPaise int64 `json:"outstanding_paise"`
}

// ListOrdersResponse is the wire shape returned by GET /orders/orders:
// the keyset envelope shared by every list (ADR 0038).
type ListOrdersResponse struct {
	Items      []OrderDto `json:"items"`
	HasMore    bool       `json:"has_more"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// ListQuotationsResponse is the wire shape returned by GET /orders/quotations.
type ListQuotationsResponse struct {
	Items      []QuotationDto `json:"items"`
	HasMore    bool           `json:"has_more"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// RecordTokenPaymentRequest is the body for POST /orders/{id}/token-payment.
type RecordTokenPaymentRequest struct {
	Method            string `json:"method"`
	AmountPaise       int64  `json:"amount_paise"`
	ExternalReference string `json:"external_reference,omitzero"`
	Notes             string `json:"notes,omitzero"`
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

// CancelOrderRequest is the body for POST /orders/{id}/cancel.
type CancelOrderRequest struct {
	Reason string `json:"reason"`
}

// ----- Payment / Invoice ----------------------------------------------------

// RecordPaymentRequest is the body for POST /orders/{id}/payments.
type RecordPaymentRequest struct {
	Kind              string     `json:"kind"`
	Method            string     `json:"method"`
	AmountPaise       int64      `json:"amount_paise"`
	ExternalReference string     `json:"external_reference,omitzero"`
	Notes             string     `json:"notes,omitzero"`
	ReceivedAt        *time.Time `json:"received_at,omitzero"`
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
}

// ListPaymentsResponse wraps the payments list.
type ListPaymentsResponse struct {
	Payments []PaymentDto `json:"payments"`
}

// InvoiceDto is the wire shape returned by GET /orders/{id}/invoice.
type InvoiceDto struct {
	ID              string        `json:"id"`
	OrderID         string        `json:"order_id"`
	NumberDisplay   string        `json:"number_display"`
	Items           []LineItemDto `json:"items"`
	SubtotalPaise   int64         `json:"subtotal_paise"`
	TaxPaise        int64         `json:"tax_paise"`
	GrandTotalPaise int64         `json:"grand_total_paise"`
	IssuedAt        time.Time     `json:"issued_at"`
}

// CreditNoteDto is one credit note of an order (LB-9).
type CreditNoteDto struct {
	ID            string    `json:"id"`
	OrderID       string    `json:"order_id"`
	InvoiceID     string    `json:"invoice_id"`
	NumberDisplay string    `json:"number_display"`
	Reason        string    `json:"reason"`
	AmountPaise   int64     `json:"amount_paise"`
	IssuedAt      time.Time `json:"issued_at"`
}

// ListCreditNotesResponse wraps the credit notes of an order, oldest first.
type ListCreditNotesResponse struct {
	CreditNotes []CreditNoteDto `json:"credit_notes"`
}

// MintCreditNoteRequest is the body for POST
// /api/v1/orders/orders/{orderId}/credit-notes — an operator-driven
// post-delivery return (BRD §A-014). Amount may be partial (≤ invoice total).
type MintCreditNoteRequest struct {
	Reason      string `json:"reason"`
	AmountPaise int64  `json:"amount_paise"`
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
}

// ListWriteOffsResponse is the keyset envelope of an order's write-offs, oldest first.
type ListWriteOffsResponse struct {
	Items      []WriteOffDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// ApprovalDto is one discount or write-off request, with the caller's say on it.
type ApprovalDto struct {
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
