// Package advancerefund owns the [Refund] aggregate: money on a receipt's account paid back to the customer
// (RFD-0001; apply credit spec 2026-12-14), from one receipt, maybe at an order's cancel.
//
// A refund is written once and never edited or deleted (ADR 0071). A wrong one is undone by a reversal ([NewReversal]):
// an unnumbered row of the same receipt, customer, amount, method and reference, naming the refund (ReversesID),
// with a reason and its author. A refund is reversed at most once and a reversal never. The receipt's own
// on-account and refunded amounts move in the same transaction ([receipt.Receipt.Refund] and RestoreRefund).
package advancerefund

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// Sentinels.
var (
	// ErrInvalid is the sentinel for constructor invariant violations (422).
	ErrInvalid = errors.New("advancerefund: invalid")
	// ErrAlreadyReversed — the refund has its reversal (409 already_reversed).
	ErrAlreadyReversed = errors.New("advancerefund: already reversed")
	// ErrNotReversible — the row is a reversal, never reversed itself (409 reversal_not_reversible).
	ErrNotReversible = errors.New("advancerefund: a reversal is not reversible")
)

// Limits mirroring the CHECK constraints of orders.advance_refunds.
const (
	MaxReferenceChars = 100
	MaxNotesChars     = 2000
	MaxReasonChars    = 500
)

// ID is the primary key of a refund or reversal (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// NewInput is the input of [New]. PaidOn is the day the money was paid back (the column paid_on); a calendar date.
type NewInput struct {
	ID             ID
	TenantID       tenant.ID
	NumberSeq      int64
	CustomerLeadID string
	ReceiptID      receipt.ID
	// OrderID is the cancelled order whose choice made the refund, or "".
	OrderID     string
	AmountPaise int64
	// Method is how it was paid back: a cheque is allowed here (a refund paid out by cheque), order_transfer is not.
	Method    payment.Method
	Reference string
	Notes     string
	PaidOn    time.Time
	Author    creditapplication.Author
	Now       time.Time
}

// Refund is the aggregate root: an advance refund, or the reversal of one.
type Refund struct {
	id             ID
	tenantID       tenant.ID
	numberSeq      int64
	customerLeadID string
	receiptID      receipt.ID
	orderID        string
	amount         int64
	method         payment.Method
	reference      string
	notes          string
	paidOn         time.Time
	reversesID     ID
	reason         string
	createdAt      time.Time
	author         creditapplication.Author
	reversedByID   ID
	events         []Event
}

// New constructs an advance refund: a positive amount, a known method (not order_transfer), uuids, one author,
// the day it was paid back. It is numbered (RFD-0001). It records [Refunded].
func New(in NewInput) (*Refund, error) {
	for _, f := range [...]struct{ name, v string }{
		{"id", in.ID.String()}, {"tenant_id", in.TenantID.String()}, {"customer_lead_id", in.CustomerLeadID}, {"receipt_id", in.ReceiptID.String()},
	} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return nil, err
		}
	}
	if in.OrderID != "" {
		if err := fieldcheck.UUID(ErrInvalid, "order_id", in.OrderID); err != nil {
			return nil, err
		}
	}
	if in.NumberSeq <= 0 || in.PaidOn.IsZero() || in.Now.IsZero() {
		return nil, fmt.Errorf("%w: number_seq, paid_on and now are required", ErrInvalid)
	}
	if !in.Method.IsValid() || in.Method == payment.MethodOrderTransfer {
		return nil, fieldcheck.Invalid(ErrInvalid, "method", "invalid", "method %q is not a way to pay money back", in.Method)
	}
	if err := fieldcheck.Positive(ErrInvalid, "amount_paise", in.AmountPaise); err != nil {
		return nil, err
	}
	if err := in.Author.Check(ErrInvalid); err != nil {
		return nil, err
	}
	ref, err := fieldcheck.Text(ErrInvalid, "reference", in.Reference, MaxReferenceChars, true)
	if err != nil {
		return nil, err
	}
	notes, err := fieldcheck.Text(ErrInvalid, "notes", in.Notes, MaxNotesChars, true)
	if err != nil {
		return nil, err
	}
	r := &Refund{id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, customerLeadID: in.CustomerLeadID, receiptID: in.ReceiptID,
		orderID: in.OrderID, amount: in.AmountPaise, method: in.Method, reference: ref, notes: notes, paidOn: fieldcheck.CalendarDate(in.PaidOn),
		createdAt: in.Now.UTC(), author: in.Author}
	r.recordEvent(Refunded{RefundID: r.id, TenantID: r.tenantID, Number: r.Number(), CustomerLeadID: r.customerLeadID, ReceiptID: r.receiptID,
		OrderID: r.orderID, AmountPaise: r.amount, Method: r.method, PaidOn: r.paidOn, At: r.createdAt})
	return r, nil
}

// CheckNew is [New]'s refusal of in, its number aside: a writer runs it before it takes the customer's money lock and
// the refund's number, so a refund the input alone refuses takes neither. It is pure: what it builds is dropped.
func CheckNew(in NewInput) error {
	in.NumberSeq = 1 // the number is taken last, once every check has passed
	_, err := New(in)
	return err
}

// NewReversal undoes the refund of: an unnumbered row of the same receipt, customer, amount, method and reference,
// naming it, with the reason (trimmed, 1 to [MaxReasonChars] characters) and author given. Its paid_on is the
// calendar date on (the caller passes the company's business day), never before the refund's own PaidOn
// ([ErrInvalid]); its created_at the instant now. A reversal is [ErrNotReversible]; a refund already reversed is
// [ErrAlreadyReversed] (the repository rehydrates ReversedByID and its unique key is the backstop of a race). It
// records [Reversed].
func NewReversal(of *Refund, reason string, author creditapplication.Author, on, now time.Time, id ID) (*Refund, error) {
	if of == nil {
		return nil, fmt.Errorf("%w: nothing to reverse", ErrInvalid)
	}
	if of.reversesID != "" {
		return nil, fmt.Errorf("%w: %s reverses %s", ErrNotReversible, of.id, of.reversesID)
	}
	if of.reversedByID != "" {
		return nil, fmt.Errorf("%w: %s by %s", ErrAlreadyReversed, of.id, of.reversedByID)
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, MaxReasonChars, false)
	if err != nil {
		return nil, err
	}
	if err := author.Check(ErrInvalid); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "id", id.String()); err != nil {
		return nil, err
	}
	if on.IsZero() || now.IsZero() {
		return nil, fmt.Errorf("%w: paid_on and now are required", ErrInvalid)
	}
	if fieldcheck.CalendarDate(on).Before(fieldcheck.CalendarDate(of.paidOn)) {
		return nil, fmt.Errorf("%w: a reversal on %s is before the refund's day %s", ErrInvalid, fieldcheck.CalendarDate(on).Format(time.DateOnly), of.paidOn.Format(time.DateOnly))
	}
	r := &Refund{id: id, tenantID: of.tenantID, customerLeadID: of.customerLeadID, receiptID: of.receiptID, orderID: of.orderID,
		amount: of.amount, method: of.method, reference: of.reference, paidOn: fieldcheck.CalendarDate(on), reversesID: of.id, reason: reason,
		createdAt: now.UTC(), author: author}
	r.recordEvent(Reversed{RefundID: of.id, ReversalID: id, TenantID: r.tenantID, CustomerLeadID: r.customerLeadID, ReceiptID: r.receiptID,
		OrderID: r.orderID, AmountPaise: r.amount, Reason: reason, By: author, At: r.createdAt})
	return r, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID             ID
	TenantID       tenant.ID
	NumberSeq      int64
	CustomerLeadID string
	ReceiptID      receipt.ID
	OrderID        string
	AmountPaise    int64
	Method         payment.Method
	Reference      string
	Notes          string
	PaidOn         time.Time
	ReversesID     ID
	Reason         string
	CreatedAt      time.Time
	Author         creditapplication.Author
	// ReversedByID is the id of the row reversing this one, or "" (read from the reversal's row).
	ReversedByID ID
}

// UnmarshalFromDB rehydrates a row without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Refund {
	return &Refund{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, customerLeadID: s.CustomerLeadID, receiptID: s.ReceiptID,
		orderID: s.OrderID, amount: s.AmountPaise, method: s.Method, reference: s.Reference, notes: s.Notes, paidOn: s.PaidOn,
		reversesID: s.ReversesID, reason: s.Reason, createdAt: s.CreatedAt, author: s.Author, reversedByID: s.ReversedByID}
}

// ID returns the primary key.
func (r *Refund) ID() ID { return r.id }

// TenantID returns the owning company.
func (r *Refund) TenantID() tenant.ID { return r.tenantID }

// NumberSeq returns the refund's place in the company's RFD series; 0 for a reversal.
func (r *Refund) NumberSeq() int64 { return r.numberSeq }

// Number returns the display number, RFD-0001; "" for a reversal.
func (r *Refund) Number() string {
	if r.numberSeq == 0 {
		return ""
	}
	return documentnumber.Format(documentnumber.KindRefund, r.numberSeq)
}

// CustomerLeadID returns the CRM lead paid back.
func (r *Refund) CustomerLeadID() string { return r.customerLeadID }

// ReceiptID returns the receipt whose money was paid back.
func (r *Refund) ReceiptID() receipt.ID { return r.receiptID }

// OrderID returns the cancelled order whose choice made the refund, or "".
func (r *Refund) OrderID() string { return r.orderID }

// AmountPaise returns the amount paid back (or, for a reversal, given back).
func (r *Refund) AmountPaise() int64 { return r.amount }

// Method returns how the money was paid back.
func (r *Refund) Method() payment.Method { return r.method }

// Reference returns the bank reference, or "".
func (r *Refund) Reference() string { return r.reference }

// Notes returns the free-form note.
func (r *Refund) Notes() string { return r.notes }

// PaidOn returns the day the money was paid back (a reversal's own accounting date); the column paid_on.
func (r *Refund) PaidOn() time.Time { return r.paidOn }

// ReversesID returns the refund this row reverses, or "" for a refund.
func (r *Refund) ReversesID() ID { return r.reversesID }

// Reason returns why a reversal was made ("" for a refund).
func (r *Refund) Reason() string { return r.reason }

// CreatedAt returns when the row was written.
func (r *Refund) CreatedAt() time.Time { return r.createdAt }

// Author returns who wrote the row.
func (r *Refund) Author() creditapplication.Author { return r.author }

// ReversedByID returns the row reversing this one, or "" while it stands.
func (r *Refund) ReversedByID() ID { return r.reversedByID }

// PullEvents drains the recorded domain events.
func (r *Refund) PullEvents() []Event {
	out := r.events
	r.events = nil
	return out
}

func (r *Refund) recordEvent(e Event) { r.events = append(r.events, e) }
