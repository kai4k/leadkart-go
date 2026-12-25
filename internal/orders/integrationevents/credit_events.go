package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// The customer money facts of apply credit (spec 2026-12-14, plan 2): a receipt recorded or cancelled, credit set
// against bills and its reversal, an advance refund and its reversal. One event per fact (ADR 0083); each is written to
// the outbox in the transaction that wrote the fact, under the customer's money lock. TenantScoped.

// ReceiptRecordedV2 — a customer receipt (RCT-0001) was recorded. OnAccountPaise is what no application took at entry.
// OrderID is set for a token receipt pending for its order (the token saga: the order answers with
// orders.order_token_accepted.v1 or its refusal); FromOrderID for the money of a cancelled order kept as an advance (a
// transfer). RecordedByMembershipID is the member who recorded it, or RecordedByOperatorPersonID the operator person.
type ReceiptRecordedV2 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	ReceiptID      string    `json:"receipt_id"`
	Number         string    `json:"number"`
	CustomerLeadID string    `json:"customer_lead_id"`
	AmountPaise    int64     `json:"amount_paise"`
	OnAccountPaise int64     `json:"on_account_paise"`
	OrderID        string    `json:"order_id,omitempty"`
	FromOrderID    string    `json:"from_order_id,omitempty"`
	// ByMembershipID is the membership the order's token steps move with (an operator's session membership included; never the
	// author) for a receipt for an order, empty for any other.
	ByMembershipID         string `json:"by_membership_id,omitzero"`
	RecordedByMembershipID string `json:"recorded_by_membership_id,omitzero"`
	// RecordedByOperatorPersonID is the LeadKart operator person when staff recorded it inside the company's operator scope: then
	// there is no RecordedByMembershipID (exactly one of the two).
	RecordedByOperatorPersonID string    `json:"recorded_by_operator_person_id,omitzero"`
	OccurredAtUTC              time.Time `json:"occurred_at_utc"`
	// ReceivedOn is the date (YYYY-MM-DD) the money was received, which can be before the recording.
	ReceivedOn string `json:"received_on,omitzero"`
}

// TopicReceiptRecordedV2 is the canonical wire alias.
const TopicReceiptRecordedV2 = "orders.receipt_recorded.v2"

// Topic returns the canonical wire alias.
func (ReceiptRecordedV2) Topic() string { return TopicReceiptRecordedV2 }

// OccurredAt returns the domain timestamp.
func (e ReceiptRecordedV2) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ReceiptRecordedV2) TenantID() uuid.UUID { return e.TenantIDClaim }

// ReceiptCancelledV1 — a receipt entered by mistake was cancelled: it keeps its number and its money no longer counts.
// OrderID is the order it was earmarked to, and OrderChoice what the person chose for that order (back_to_quotation,
// keep, cancel_order; omitted when no choice was left), and OrderStateSeen the order's state the choice was made on
// (optional: the order's step records the choice failed when the order has since moved in a way that changes it). For
// cancel_order, Money is the order cancel's money choice, Refund how a refund is paid back and MoneySeenPaise the money
// on the order besides this receipt the person was asked about (the order's step refuses the cancel when it changed).
// ByMembershipID is the actor the order's handler moves the order with (an operator's synthetic membership included); the
// author pair says who cancelled it: the member, or LeadKart's operator person inside the company's operator scope
// (exactly one).
type ReceiptCancelledV1 struct {
	TenantIDClaim               uuid.UUID          `json:"tenant_id"`
	ReceiptID                   string             `json:"receipt_id"`
	CustomerLeadID              string             `json:"customer_lead_id"`
	OrderID                     string             `json:"order_id,omitempty"`
	OrderChoice                 string             `json:"order_choice,omitempty"`
	OrderStateSeen              string             `json:"order_state_seen,omitempty"`
	Money                       string             `json:"money,omitempty"`
	Refund                      *RefundInstruction `json:"refund,omitzero"`
	MoneySeenPaise              int64              `json:"money_seen_paise,omitzero"`
	Reason                      string             `json:"reason"`
	ByMembershipID              string             `json:"by_membership_id"`
	CancelledByMembershipID     string             `json:"cancelled_by_membership_id,omitzero"`
	CancelledByOperatorPersonID string             `json:"cancelled_by_operator_person_id,omitzero"`
	OccurredAtUTC               time.Time          `json:"occurred_at_utc"`
}

// TopicReceiptCancelledV1 is the canonical wire alias.
const TopicReceiptCancelledV1 = "orders.receipt_cancelled.v1"

// Topic returns the canonical wire alias.
func (ReceiptCancelledV1) Topic() string { return TopicReceiptCancelledV1 }

// OccurredAt returns the domain timestamp.
func (e ReceiptCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ReceiptCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CreditAppliedItem is one application of a [CreditAppliedV1]: an amount set against one target (TargetKind `invoice`
// or `opening`).
type CreditAppliedItem struct {
	ApplicationID string `json:"application_id"`
	TargetKind    string `json:"target_kind"`
	TargetID      string `json:"target_id"`
	AmountPaise   int64  `json:"amount_paise"`
}

// CreditAppliedV1 — credit one source of a customer held was set against what the customer owes: SourceKind `receipt`
// (money on account), `opening` (an opening credit) or `invoice` (an overpaid invoice); one event per write, its
// applications as Items in the order the write named them.
type CreditAppliedV1 struct {
	TenantIDClaim  uuid.UUID           `json:"tenant_id"`
	CustomerLeadID string              `json:"customer_lead_id"`
	SourceKind     string              `json:"source_kind"`
	SourceID       string              `json:"source_id"`
	Items          []CreditAppliedItem `json:"items"`
	OccurredAtUTC  time.Time           `json:"occurred_at_utc"`
}

// TopicCreditAppliedV1 is the canonical wire alias.
const TopicCreditAppliedV1 = "orders.credit_applied.v1"

// Topic returns the canonical wire alias.
func (CreditAppliedV1) Topic() string { return TopicCreditAppliedV1 }

// OccurredAt returns the domain timestamp.
func (e CreditAppliedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CreditAppliedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CreditApplicationReversedV1 — an application of customer credit was undone: its amount went back to the source and
// onto the target again. ReversalID is the entry that undid ApplicationID; Reason is why.
type CreditApplicationReversedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	ApplicationID  string    `json:"application_id"`
	ReversalID     string    `json:"reversal_id"`
	SourceKind     string    `json:"source_kind"`
	SourceID       string    `json:"source_id"`
	TargetKind     string    `json:"target_kind"`
	TargetID       string    `json:"target_id"`
	AmountPaise    int64     `json:"amount_paise"`
	Reason         string    `json:"reason"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// TopicCreditApplicationReversedV1 is the canonical wire alias.
const TopicCreditApplicationReversedV1 = "orders.credit_application_reversed.v1"

// Topic returns the canonical wire alias.
func (CreditApplicationReversedV1) Topic() string { return TopicCreditApplicationReversedV1 }

// OccurredAt returns the domain timestamp.
func (e CreditApplicationReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CreditApplicationReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// AdvanceRefundedV1 — money on a receipt's account was paid back to the customer (RFD-0001). OrderID is the cancelled
// order whose choice made the refund, or omitted; RefundedOn is the day it was paid back (the column paid_on).
type AdvanceRefundedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	RefundID       string    `json:"refund_id"`
	Number         string    `json:"number"`
	ReceiptID      string    `json:"receipt_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	OrderID        string    `json:"order_id,omitempty"`
	AmountPaise    int64     `json:"amount_paise"`
	RefundedOn     time.Time `json:"refunded_on"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// TopicAdvanceRefundedV1 is the canonical wire alias.
const TopicAdvanceRefundedV1 = "orders.advance_refunded.v1"

// Topic returns the canonical wire alias.
func (AdvanceRefundedV1) Topic() string { return TopicAdvanceRefundedV1 }

// OccurredAt returns the domain timestamp.
func (e AdvanceRefundedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e AdvanceRefundedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// AdvanceRefundReversedV1 — a wrong advance refund was undone: its amount is back on the receipt's account. ReversalID
// is the row that undid RefundID; the author pair says who: the member, or LeadKart's operator person inside the
// company's operator scope (exactly one).
type AdvanceRefundReversedV1 struct {
	TenantIDClaim              uuid.UUID `json:"tenant_id"`
	ReversalID                 string    `json:"reversal_id"`
	RefundID                   string    `json:"refund_id"`
	ReceiptID                  string    `json:"receipt_id"`
	CustomerLeadID             string    `json:"customer_lead_id"`
	AmountPaise                int64     `json:"amount_paise"`
	Reason                     string    `json:"reason"`
	ReversedByMembershipID     string    `json:"reversed_by_membership_id,omitzero"`
	ReversedByOperatorPersonID string    `json:"reversed_by_operator_person_id,omitzero"`
	OccurredAtUTC              time.Time `json:"occurred_at_utc"`
}

// TopicAdvanceRefundReversedV1 is the canonical wire alias.
const TopicAdvanceRefundReversedV1 = "orders.advance_refund_reversed.v1"

// Topic returns the canonical wire alias.
func (AdvanceRefundReversedV1) Topic() string { return TopicAdvanceRefundReversedV1 }

// OccurredAt returns the domain timestamp.
func (e AdvanceRefundReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e AdvanceRefundReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ReceiptRecordedV2{}
	_ TenantScoped = ReceiptCancelledV1{}
	_ TenantScoped = CreditAppliedV1{}
	_ TenantScoped = CreditApplicationReversedV1{}
	_ TenantScoped = AdvanceRefundedV1{}
	_ TenantScoped = AdvanceRefundReversedV1{}

	_ = register(ReceiptRecordedV2{})
	_ = register(ReceiptCancelledV1{})
	_ = register(CreditAppliedV1{})
	_ = register(CreditApplicationReversedV1{})
	_ = register(AdvanceRefundedV1{})
	_ = register(AdvanceRefundReversedV1{})
)
