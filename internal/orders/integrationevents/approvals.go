package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ApprovalRequestedV1 signals a discount or write-off approval request was raised. The outbox row is
// the audit (ADR 0027); Notifications tells the nearest eligible approver. RequesterRank is the
// requester's rank stamped on the request (a decider must strictly outrank it); Ref is the
// subject's human number (QT-0935 for a discount, SO-1042 for a write-off).
type ApprovalRequestedV1 struct {
	RequestID      string    `json:"request_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	Kind           string    `json:"kind"` // discount | write_off
	QuotationID    string    `json:"quotation_id,omitempty"`
	RevisionNumber int64     `json:"revision_number,omitempty"`
	OrderID        string    `json:"order_id,omitempty"`
	InvoiceID      string    `json:"invoice_id,omitempty"`
	RequestedValue int64     `json:"requested_value"` // bps (discount) or paise (write_off)
	LimitAtRequest int64     `json:"limit_at_request"`
	Requester      string    `json:"requester_membership_id"`
	RequesterRank  int       `json:"requester_rank"`
	Ref            string    `json:"ref"`
	RequestedAtUTC time.Time `json:"requested_at_utc"`
}

// TopicApprovalRequestedV1 is the canonical wire alias.
const TopicApprovalRequestedV1 = "orders.approval_requested.v1"

// Topic returns the canonical wire alias.
func (ApprovalRequestedV1) Topic() string { return TopicApprovalRequestedV1 }

// OccurredAt returns the domain timestamp.
func (e ApprovalRequestedV1) OccurredAt() time.Time { return e.RequestedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ApprovalRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ApprovalDecidedV1 signals a request left pending or approved: approved, rejected, withdrawn or
// superseded. Notifications tells the requester of an approval or a rejection. Ref is the subject's
// human number.
type ApprovalDecidedV1 struct {
	RequestID      string    `json:"request_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	Kind           string    `json:"kind"`
	State          string    `json:"state"`
	QuotationID    string    `json:"quotation_id,omitempty"`
	OrderID        string    `json:"order_id,omitempty"`
	RequestedValue int64     `json:"requested_value"`
	Requester      string    `json:"requester_membership_id"`
	DecidedBy      string    `json:"decided_by_membership_id,omitempty"`
	DecisionReason string    `json:"decision_reason,omitempty"`
	WriteOffID     string    `json:"write_off_id,omitempty"`
	Ref            string    `json:"ref"`
	DecidedAtUTC   time.Time `json:"decided_at_utc"`
}

// TopicApprovalDecidedV1 is the canonical wire alias.
const TopicApprovalDecidedV1 = "orders.approval_decided.v1"

// Topic returns the canonical wire alias.
func (ApprovalDecidedV1) Topic() string { return TopicApprovalDecidedV1 }

// OccurredAt returns the domain timestamp.
func (e ApprovalDecidedV1) OccurredAt() time.Time { return e.DecidedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ApprovalDecidedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// WriteOffPostedV1 signals a write-off voucher posted against an invoice's unpaid balance.
type WriteOffPostedV1 struct {
	WriteOffID        string    `json:"write_off_id"`
	TenantIDClaim     uuid.UUID `json:"tenant_id"`
	OrderID           string    `json:"order_id"`
	InvoiceID         string    `json:"invoice_id"`
	NumberSeq         int64     `json:"number_seq"`
	AmountPaise       int64     `json:"amount_paise"`
	ApprovalRequestID string    `json:"approval_request_id,omitempty"`
	IssuedBy          string    `json:"issued_by_membership_id"`
	IssuedAtUTC       time.Time `json:"issued_at_utc"`
}

// WriteOffReversedV1 signals that a write-off was taken back by a reversing voucher: the invoice owes the amount again.
type WriteOffReversedV1 struct {
	WriteOffID    string    `json:"write_off_id"`
	ReversalID    string    `json:"reversal_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OrderID       string    `json:"order_id"`
	InvoiceID     string    `json:"invoice_id"`
	NumberSeq     int64     `json:"number_seq"`
	AmountPaise   int64     `json:"amount_paise"`
	ReversedBy    string    `json:"reversed_by_membership_id"`
	ReversedAtUTC time.Time `json:"reversed_at_utc"`
}

// TopicWriteOffReversedV1 is the canonical wire alias.
const TopicWriteOffReversedV1 = "orders.write_off_reversed.v1"

// Topic satisfies [Event].
func (WriteOffReversedV1) Topic() string { return TopicWriteOffReversedV1 }

// OccurredAt satisfies [Event].
func (e WriteOffReversedV1) OccurredAt() time.Time { return e.ReversedAtUTC }

// TenantID satisfies [TenantScoped].
func (e WriteOffReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// TopicWriteOffPostedV1 is the canonical wire alias.
const TopicWriteOffPostedV1 = "orders.write_off_posted.v1"

// Topic returns the canonical wire alias.
func (WriteOffPostedV1) Topic() string { return TopicWriteOffPostedV1 }

// OccurredAt returns the domain timestamp.
func (e WriteOffPostedV1) OccurredAt() time.Time { return e.IssuedAtUTC }

// TenantID satisfies [TenantScoped].
func (e WriteOffPostedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ApprovalRequestedV1{}
	_ TenantScoped = ApprovalDecidedV1{}
	_ TenantScoped = WriteOffPostedV1{}
	_ TenantScoped = WriteOffReversedV1{}
	_              = register(ApprovalRequestedV1{})
	_              = register(ApprovalDecidedV1{})
	_              = register(WriteOffPostedV1{})
	_              = register(WriteOffReversedV1{})
)
