// Package payment owns the [Payment] aggregate: the immutable receipt for a
// single payment event against an order (BRD §6.4, ADR 0063). Money for an opening receivable is a
// receipt applied to it (apply credit), never a payment.
//
// Kinds (see [Kind]): "full" (a cleared cheque line, written by the clearance), "cheque_return" (that line taken back
// by the bank, or a clearance recorded by mistake), "refund" (money paid back on the order), "refund_reversal" (a refund
// recorded by mistake) and "transfer_out" (the cancel settlement's). Money received by
// hand is a receipt (orders.receipts), never a payment (apply credit plan 2 Task 13).
//
// Invariants:
//   - Append-only. Each payment is its own row; Order.paid_amount is the
//     derived sum of full payments less refunds, cheque returns and transfers out.
//   - Idempotency via the (tenant_id, external_reference) partial unique index
//     when ExternalReference is set — guards against double-recording the same
//     real-world payment (e.g. retried webhook). Empty ExternalReference
//     (manual entry) bypasses the check; the operator is trusted.
package payment

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// Limits mirroring the CHECK constraints on orders.payments, in characters.
const (
	MaxExternalReferenceChars = 100
	MaxNotesChars             = 2000
)

// ErrInvalid is the sentinel for ctor invariant violations.
var ErrInvalid = errors.New("payment: invalid")

// ErrChequeUseRegister is returned for a receipt by cheque that no cheque's clearance wrote: a cheque is
// logged in the cheque register and becomes a payment only when it clears (uncleared money is never
// counted as received). A refund paid out by cheque is still recorded here. Map to HTTP 422.
var ErrChequeUseRegister = errors.New("payment: a cheque is logged in the cheque register and becomes a payment when it clears")

// ID is a UUIDv7.
type ID string

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// String returns the underlying UUID string.
func (id ID) String() string { return string(id) }

// Kind tags the payment class.
type Kind string

// Closed catalogue.
const (
	// KindFull — a cleared cheque line: written only by the cheque's clearance, with its cheque.
	KindFull Kind = "full"
	// KindRefund — refund post-cancellation. AmountPaise is positive; the sign
	// in the derived paid_amount is applied at query time.
	KindRefund Kind = "refund"
	// KindChequeReturn — a cleared cheque that came back late (the bank's return memo after
	// clearance). Written by the cheque bounce, never recorded by hand; it counts negative, like a refund.
	KindChequeReturn Kind = "cheque_return"
	// KindTransferOut — an order's money moved to the customer's account when the order is cancelled (ruling Q3): method
	// order_transfer, never on a cheque. Counts negative; built only by [NewTransferOut].
	KindTransferOut Kind = "transfer_out"
	// KindRefundReversal — a refund recorded by mistake, taken back: built only by [NewReversal]. Counts positive.
	KindRefundReversal Kind = "refund_reversal"
)

// String returns the wire form.
func (k Kind) String() string { return string(k) }

// IsValid reports whether k is a known catalogue entry.
func (k Kind) IsValid() bool {
	switch k {
	case KindFull, KindRefund, KindChequeReturn, KindTransferOut, KindRefundReversal:
		return true
	}
	return false
}

// IsNegative reports whether the kind takes money out of what an order has received.
func (k Kind) IsNegative() bool {
	return k == KindRefund || k == KindChequeReturn || k == KindTransferOut
}

// NetPaise is what payments add up to for an order: receipts less refunds and cheque returns (the
// receivables projection's `net`, in Go).
func NetPaise(payments []*Payment) int64 {
	var net int64
	for _, p := range payments {
		if p.Kind().IsNegative() {
			net -= p.AmountPaise()
		} else {
			net += p.AmountPaise()
		}
	}
	return net
}

// Method is the payment instrument used.
type Method string

// Open catalogue — wire-stable strings. Persisted as text with a CHECK
// constraint; new values land via migration.
const (
	MethodUPI         Method = "upi"
	MethodNEFT        Method = "neft"
	MethodRTGS        Method = "rtgs"
	MethodIMPS        Method = "imps"
	MethodCheque      Method = "cheque"
	MethodCash        Method = "cash"
	MethodCardOffline Method = "card_offline"
	// MethodOrderTransfer — money moved from a cancelled order onto the customer's account; written only by the
	// cancel settlement ([NewTransferOut] and the receipt of [receipt.NewTransfer]).
	MethodOrderTransfer Method = "order_transfer"
)

// String returns the wire form.
func (m Method) String() string { return string(m) }

// IsValid reports whether m is a known catalogue entry.
func (m Method) IsValid() bool {
	switch m {
	case MethodUPI, MethodNEFT, MethodRTGS, MethodIMPS, MethodCheque, MethodCash, MethodCardOffline, MethodOrderTransfer:
		return true
	}
	return false
}

// Payment is the aggregate root. Append-only.
type Payment struct {
	id                   ID
	tenantID             tenancy.ID
	orderID              order.ID
	kind                 Kind
	method               Method
	amountPaise          int64
	externalReference    string
	notes                string
	receivedAt           time.Time
	recordedAt           time.Time
	recordedByMembership memberid.ID
	chequeID             string
	chequePresentation   int
	reversesPaymentID    ID
}

// NewInput is the ctor input.
type NewInput struct {
	ID                   ID
	TenantID             tenancy.ID
	OrderID              order.ID
	Kind                 Kind
	Method               Method
	AmountPaise          int64
	ExternalReference    string // optional; bank UTR / UPI ref / cheque no.
	Notes                string
	ReceivedAt           time.Time
	RecordedAt           time.Time
	RecordedByMembership memberid.ID
	// ChequeID is the cheque whose clearance wrote this payment ("" for every other receipt).
	ChequeID string
	// ChequePresentation is which presentation of that cheque it was (a cheque that bounces and is
	// re-presented clears more than once); 0 when ChequeID is empty.
	ChequePresentation int
}

// New constructs a Payment. A transfer out and the method order_transfer are the cancel settlement's alone
// ([NewTransferOut]), a refund reversal [NewReversal]'s: New refuses all three.
func New(in NewInput) (*Payment, error) {
	if in.Kind == KindTransferOut || in.Method == MethodOrderTransfer {
		return nil, fmt.Errorf("%w: a transfer out is built by NewTransferOut only", ErrInvalid)
	}
	if in.Kind == KindRefundReversal {
		return nil, fmt.Errorf("%w: a refund reversal is built by Reverse only", ErrInvalid)
	}
	return build(in)
}

// NewTransferOut constructs the payment that moves an order's money onto the customer's account when the order is
// cancelled (ruling Q3): kind transfer_out, method order_transfer, no external reference and no cheque. Kind and
// Method of in are ignored. The only way to build that kind.
func NewTransferOut(in NewInput) (*Payment, error) {
	in.Kind, in.Method = KindTransferOut, MethodOrderTransfer
	in.ExternalReference, in.ChequeID, in.ChequePresentation = "", "", 0
	return build(in)
}

func build(in NewInput) (*Payment, error) {
	if in.ID.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if in.TenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id required", ErrInvalid)
	}
	if in.OrderID == "" {
		return nil, fmt.Errorf("%w: order_id required", ErrInvalid)
	}
	if !in.Kind.IsValid() {
		return nil, fmt.Errorf("%w: kind %q not in catalogue", ErrInvalid, in.Kind)
	}
	if !in.Method.IsValid() {
		return nil, fmt.Errorf("%w: method %q not in catalogue", ErrInvalid, in.Method)
	}
	if in.Method == MethodCheque && in.ChequeID == "" && !in.Kind.IsNegative() && in.Kind != KindRefundReversal {
		return nil, ErrChequeUseRegister
	}
	if (in.Kind == KindFull || in.Kind == KindChequeReturn) && in.ChequeID == "" {
		// money received by hand is a receipt; a full payment or a cheque return is a cheque's alone
		return nil, fmt.Errorf("%w: a %s payment is written by a cheque's clearance or bounce only", ErrInvalid, in.Kind)
	}
	if in.AmountPaise <= 0 {
		return nil, fmt.Errorf("%w: amount_paise must be positive (got %d)", ErrInvalid, in.AmountPaise)
	}
	if in.ReceivedAt.IsZero() {
		return nil, fmt.Errorf("%w: received_at required", ErrInvalid)
	}
	if in.RecordedAt.IsZero() {
		return nil, fmt.Errorf("%w: recorded_at required", ErrInvalid)
	}
	if in.RecordedAt.Before(in.ReceivedAt) {
		return nil, fmt.Errorf("%w: recorded_at (%s) must be >= received_at (%s)",
			ErrInvalid, in.RecordedAt, in.ReceivedAt)
	}
	if in.RecordedByMembership == "" {
		return nil, fmt.Errorf("%w: recorded_by_membership required", ErrInvalid)
	}
	extRef := strings.TrimSpace(in.ExternalReference)
	notes := strings.TrimSpace(in.Notes)
	// DB: external_reference <= 100, notes <= 2000 characters (CHECK length()).
	if err := textlimit.Chars("external_reference", extRef, MaxExternalReferenceChars); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := textlimit.Chars("notes", notes, MaxNotesChars); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return &Payment{
		id:                   in.ID,
		tenantID:             in.TenantID,
		orderID:              in.OrderID,
		kind:                 in.Kind,
		method:               in.Method,
		amountPaise:          in.AmountPaise,
		externalReference:    extRef,
		notes:                notes,
		receivedAt:           in.ReceivedAt,
		recordedAt:           in.RecordedAt,
		recordedByMembership: in.RecordedByMembership,
		chequeID:             in.ChequeID,
		chequePresentation:   in.ChequePresentation,
	}, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                   ID
	TenantID             tenancy.ID
	OrderID              order.ID
	Kind                 Kind
	Method               Method
	AmountPaise          int64
	ExternalReference    string
	Notes                string
	ReceivedAt           time.Time
	RecordedAt           time.Time
	RecordedByMembership memberid.ID
	ChequeID             string
	ChequePresentation   int
	ReversesPaymentID    ID
}

// UnmarshalFromDB rehydrates the aggregate.
func UnmarshalFromDB(s Snapshot) *Payment {
	return &Payment{
		id:                   s.ID,
		tenantID:             s.TenantID,
		orderID:              s.OrderID,
		kind:                 s.Kind,
		method:               s.Method,
		amountPaise:          s.AmountPaise,
		externalReference:    s.ExternalReference,
		notes:                s.Notes,
		receivedAt:           s.ReceivedAt,
		recordedAt:           s.RecordedAt,
		recordedByMembership: s.RecordedByMembership,
		chequeID:             s.ChequeID,
		chequePresentation:   s.ChequePresentation,
		reversesPaymentID:    s.ReversesPaymentID,
	}
}

// ChequeID is the cheque whose clearance wrote this payment, or empty.
func (p *Payment) ChequeID() string { return p.chequeID }

// ChequePresentation is which presentation of the cheque wrote this payment (0 = no cheque).
func (p *Payment) ChequePresentation() int { return p.chequePresentation }

// ----- Getters --------------------------------------------------------------

// ID returns the aggregate identity.
func (p *Payment) ID() ID { return p.id }

// TenantID returns the owning tenant.
func (p *Payment) TenantID() tenancy.ID { return p.tenantID }

// OrderID returns the linked order.
func (p *Payment) OrderID() order.ID { return p.orderID }

// Kind returns the payment class.
func (p *Payment) Kind() Kind { return p.kind }

// Method returns the payment instrument.
func (p *Payment) Method() Method { return p.method }

// AmountPaise returns the absolute payment amount.
func (p *Payment) AmountPaise() int64 { return p.amountPaise }

// ExternalReference returns the operator-supplied external ref (UTR / UPI ref /
// cheque no), or empty.
func (p *Payment) ExternalReference() string { return p.externalReference }

// Notes returns the operator-supplied free-form note.
func (p *Payment) Notes() string { return p.notes }

// ReceivedAt returns the real-world payment timestamp (bank-side).
func (p *Payment) ReceivedAt() time.Time { return p.receivedAt }

// RecordedAt returns the in-system record timestamp.
func (p *Payment) RecordedAt() time.Time { return p.recordedAt }

// RecordedByMembership returns the operator.
func (p *Payment) RecordedByMembership() memberid.ID { return p.recordedByMembership }
