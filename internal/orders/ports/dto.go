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

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ----- Shared line item -----------------------------------------------------

// LineItemDto is one product line on a quotation / order / invoice.
type LineItemDto struct {
	ProductID     string `json:"product_id"`
	SKU           string `json:"sku"`
	Description   string `json:"description,omitzero"`
	Quantity      int32  `json:"quantity"`
	UnitMrpPaise  int64  `json:"unit_mrp_paise,omitzero"`
	UnitSalePaise int64  `json:"unit_sale_paise"`
	GstRateBps    int32  `json:"gst_rate_bps"`
}

// ----- Quotation ------------------------------------------------------------

// CreateQuotationRequest is the body for POST /quotations.
type CreateQuotationRequest struct {
	CustomerLeadID string        `json:"customer_lead_id"`
	Items          []LineItemDto `json:"items"`
	Note           string        `json:"note,omitzero"`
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
	Items []LineItemDto `json:"items"`
	Note  string        `json:"note,omitzero"`
	// CreditTermsDays is the credit terms the revision asks for: a revision is whole, so absent goes back
	// to the customer's standard terms.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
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
	// CreditTermsDays is the credit terms the quotation asks for; absent means the customer's standard terms.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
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
	// CreditTermsDays is the credit terms the order was confirmed under; CreditOverride is set when it
	// was confirmed past a credit hold; CreditWarnings is on a confirm answer only, when the company
	// warns instead of blocking.
	CreditTermsDays *int               `json:"credit_terms_days,omitzero"`
	CreditOverride  *CreditOverrideDto `json:"credit_override,omitzero"`
	CreditWarnings  []string           `json:"credit_warnings,omitzero"`
}

// CreditOverrideDto records a confirm past a credit hold: who, why and when.
type CreditOverrideDto struct {
	ByMembershipID string    `json:"by_membership_id"`
	Reason         string    `json:"reason"`
	At             time.Time `json:"at"`
}

// ConfirmOrderRequest is the optional body of POST /orders/orders/{id}/confirm.
type ConfirmOrderRequest struct {
	// CreditOverrideReason confirms past a credit hold; it needs orders.credit.override.
	CreditOverrideReason string `json:"credit_override_reason,omitzero"`
	// CreditTermsDays asks for credit terms for this order; longer than the customer's standard needs
	// orders.credit.manage.
	CreditTermsDays *int `json:"credit_terms_days,omitzero"`
}

// CreditHoldProblem is the 409 credit_hold body: the problem plus why, and the position judged.
type CreditHoldProblem struct {
	httpanswer.Problem
	Reasons       []string `json:"reasons"`
	ExposurePaise int64    `json:"exposure_paise"`
	LimitPaise    int64    `json:"limit_paise"`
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

// ReceivableDto is one invoice's receivable: what is billed, received, credited and still owed,
// with its due date and the due status derived on the company's business date. Only status
// `overdue` is red.
type ReceivableDto struct {
	InvoiceID         string     `json:"invoice_id"`
	OrderID           string     `json:"order_id"`
	CustomerLeadID    string     `json:"customer_lead_id"`
	CustomerName      string     `json:"customer_name"`
	CustomerPhoneE164 string     `json:"customer_phone_e164"`
	InvoiceNumber     string     `json:"invoice_number"`
	IssuedAt          time.Time  `json:"issued_at"`
	DueOn             string     `json:"due_on"`
	Status            string     `json:"status"`
	DaysPastDue       int        `json:"days_past_due"`
	Bucket            string     `json:"bucket"`
	BilledPaise       int64      `json:"billed_paise"`
	ReceivedPaise     int64      `json:"received_paise"`
	CreditedPaise     int64      `json:"credited_paise"`
	OutstandingPaise  int64      `json:"outstanding_paise"`
	InChequesPaise    int64      `json:"in_cheques_paise"`
	LastRemindedAt    *time.Time `json:"last_reminded_at"`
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

// ListReceivablesResponse is a keyset page of open receivables, oldest due date first.
type ListReceivablesResponse struct {
	Items      []ReceivableDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor"`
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

// CreatedIDResponse is the answer of a create whose resource has no GET of its own.
type CreatedIDResponse struct {
	ID string `json:"id"`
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
	Legal            *ChequeLegalDto       `json:"legal"`
}

// ListChequesResponse is a keyset page of cheques, oldest cheque date first.
type ListChequesResponse struct {
	Items      []ChequeDto `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor string      `json:"next_cursor"`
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

// MintCreditNoteResponse returns the new credit-note id + gapless display number.
type MintCreditNoteResponse struct {
	CreditNoteID  string `json:"credit_note_id"`
	NumberDisplay string `json:"number_display"`
}
