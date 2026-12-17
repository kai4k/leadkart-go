// Package payment owns the [Payment] aggregate (supplier payment, PAY-0001): money paid to a supplier. Part of it
// may be set against bills and opening payables when it is entered, and the rest later (Tally's "Agst Ref"): each
// such setting is a credit application (package creditapplication). What is not applied stays "on account", an
// advance to set against a later bill.
//
// A payment's facts are written once and never edited. Only its on-account amount moves, under the payment's row
// lock, as its credit is applied ([Payment.UseCredit]) or an application is reversed ([Payment.RestoreCredit]). A
// payment entered by mistake is cancelled ([Payment.Cancel]) once all its applications are reversed: it keeps its
// number, and its money no longer counts.
package payment

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// Sentinels.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("payment: invalid")
	// ErrAlreadyCancelled — the payment is cancelled already (409 already_cancelled).
	ErrAlreadyCancelled = errors.New("payment: already cancelled")
)

// CashWarningPaise is the cash a company may pay one supplier in a day before the payment draws a
// warning: Income Tax Act s.40A(3) disallows cash payments above 10,000 rupees a day to one person.
const CashWarningPaise = 10_000 * 100

// MaxCancelReasonChars bounds a cancellation's reason (the CHECK of purchase.supplier_payments.cancel_reason).
const MaxCancelReasonChars = 500

// ID is the payment primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Method is how the money moved.
type Method string

// The closed set of methods; they match the CHECK of purchase.supplier_payments.method.
const (
	MethodNEFT   Method = "neft"
	MethodRTGS   Method = "rtgs"
	MethodUPI    Method = "upi"
	MethodCheque Method = "cheque"
	MethodCash   Method = "cash"
)

// IsValid reports whether m is in the closed set.
func (m Method) IsValid() bool {
	switch m {
	case MethodNEFT, MethodRTGS, MethodUPI, MethodCheque, MethodCash:
		return true
	}
	return false
}

// NewInput is the constructor input.
type NewInput struct {
	ID        ID
	TenantID  tenant.ID
	NumberSeq int64
	Actor     membership.ID
	// OperatorPersonID is LeadKart's operator person when staff record the payment inside the company's operator scope, else
	// "" (Actor is then the session membership); the payment read says created_by_support from it.
	OperatorPersonID string
	SupplierID       string
	AmountPaise      int64
	Method           Method
	Reference        string
	PaidOn           time.Time
	// AppliedPaise is what the entry sets against bills and opening payables at once (the sum of its
	// applications), 0 to AmountPaise; the rest is on account.
	AppliedPaise int64
	Now          time.Time
}

// Payment is the aggregate root.
type Payment struct {
	id                ID
	tenantID          tenant.ID
	numberSeq         int64
	supplierID        string
	amount            int64
	method            Method
	reference         string
	paidOn            time.Time
	onAccount         int64
	cancelledAt       *time.Time
	cancelReason      string
	cancelledBy       creditapplication.Author
	version           int64
	createdAt         time.Time
	createdBy         membership.ID
	createdByOperator string
	events            []Event
}

// New constructs a payment: what its applications take at entry (AppliedPaise) is 0 to the amount; the rest is on
// account.
func New(in NewInput) (*Payment, error) {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if in.OperatorPersonID != "" {
		if err := fieldcheck.UUID(ErrInvalid, "operator_person_id", in.OperatorPersonID); err != nil {
			return nil, err
		}
	}
	if err := fieldcheck.UUID(ErrInvalid, "supplier_id", in.SupplierID); err != nil {
		return nil, err
	}
	if in.NumberSeq <= 0 || in.PaidOn.IsZero() || !in.Method.IsValid() {
		return nil, fmt.Errorf("%w: number_seq, paid_on and a known method are required", ErrInvalid)
	}
	if err := fieldcheck.Positive(ErrInvalid, "amount_paise", in.AmountPaise); err != nil {
		return nil, err
	}
	ref, err := fieldcheck.Text(ErrInvalid, "reference", in.Reference, 100, true)
	if err != nil {
		return nil, err
	}
	if in.AppliedPaise < 0 || in.AppliedPaise > in.AmountPaise {
		return nil, fmt.Errorf("%w: applied (%d) is 0 to the payment (%d)", ErrInvalid, in.AppliedPaise, in.AmountPaise)
	}
	now := in.Now.UTC()
	p := &Payment{id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.SupplierID, amount: in.AmountPaise,
		method: in.Method, reference: ref, paidOn: in.PaidOn.UTC(), onAccount: in.AmountPaise - in.AppliedPaise,
		createdAt: now, createdBy: in.Actor, createdByOperator: in.OperatorPersonID}
	p.recordEvent(Recorded{PaymentID: p.id, TenantID: p.tenantID, SupplierID: p.supplierID, AmountPaise: p.amount, At: now})
	return p, nil
}

// CheckNew is [New]'s refusal of in, or nil, decided before the payment's number is taken: the number is the one
// field it does not judge (it is given 1 when in has none) and the payment New builds is dropped, so it is pure.
func CheckNew(in NewInput) error {
	if in.NumberSeq == 0 {
		in.NumberSeq = 1
	}
	_, err := New(in)
	return err
}

// UseCredit takes amount off what the payment holds on account, for applications set against bills and opening
// payables. A cancelled payment holds none ([creditapplication.ErrSourceNotCredit]); more than is on account is
// [creditapplication.ErrExceedsCredit]; a non-positive amount is [ErrInvalid].
//
// It records no event, and neither does [Payment.RestoreCredit]: the credit application written in the same
// transaction records the fact (creditapplication.Applied, or Reversed for a restore), one event per fact (ADR
// 0083), so an event here would be a second record of it. The refusal lives in [checkUse], a pure guard that reads
// the payment and changes nothing; the method itself only moves the on-account amount and the version.
func (p *Payment) UseCredit(amount int64, _ time.Time) error {
	if err := checkUse(p, amount); err != nil {
		return err
	}
	p.onAccount -= amount
	p.version++
	return nil
}

// checkUse is the refusal of [Payment.UseCredit], or nil: pure validation, it reads the payment and changes
// nothing (why the move records no event: [Payment.UseCredit]).
func checkUse(p *Payment, amount int64) error {
	switch {
	case p.cancelledAt != nil:
		return fmt.Errorf("%w: payment %s is cancelled", creditapplication.ErrSourceNotCredit, p.id)
	case amount <= 0:
		return fmt.Errorf("%w: amount must be > 0", ErrInvalid)
	case amount > p.onAccount:
		return fmt.Errorf("%w: %d on account, %d asked", creditapplication.ErrExceedsCredit, p.onAccount, amount)
	}
	return nil
}

// RestoreCredit puts amount back on account when an application of this payment is reversed. Never more is on
// account than was paid ([ErrInvalid]). It records no event: the reversal written in the same transaction
// (creditapplication.Reversed) is the fact (ADR 0083; see [Payment.UseCredit]).
func (p *Payment) RestoreCredit(amount int64, _ time.Time) error {
	if amount <= 0 || p.onAccount+amount > p.amount {
		return fmt.Errorf("%w: %d on account of %d, %d given back", ErrInvalid, p.onAccount, p.amount, amount)
	}
	p.onAccount += amount
	p.version++
	return nil
}

// Cancel marks a payment entered by mistake cancelled: it keeps its number, and its money no longer counts. Only
// a payment none of whose money is applied may be cancelled (its applications are reversed first, else
// [ErrInvalid]); a second cancel is [ErrAlreadyCancelled]. The reason is trimmed, 1 to [MaxCancelReasonChars]
// characters; by is a member, or LeadKart's operator person inside the company's operator scope (ADR 0080), exactly
// one. It records [Cancelled].
func (p *Payment) Cancel(reason string, by creditapplication.Author, now time.Time) error {
	if p.cancelledAt != nil {
		return fmt.Errorf("%w: %s", ErrAlreadyCancelled, p.id)
	}
	if p.onAccount != p.amount {
		return fmt.Errorf("%w: %d of %d is applied: reverse its applications first", ErrInvalid, p.amount-p.onAccount, p.amount)
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, MaxCancelReasonChars, false)
	if err != nil {
		return err
	}
	if err := by.Check(ErrInvalid); err != nil {
		return err
	}
	at := now.UTC()
	p.cancelledAt, p.cancelReason, p.cancelledBy = &at, reason, by
	p.version++
	p.recordEvent(Cancelled{PaymentID: p.id, TenantID: p.tenantID, SupplierID: p.supplierID, AmountPaise: p.amount, Reason: reason, At: at})
	return nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID          ID
	TenantID    tenant.ID
	NumberSeq   int64
	SupplierID  string
	AmountPaise int64
	Method      Method
	Reference   string
	PaidOn      time.Time
	OnAccount   int64
	// CancelledAt is nil while the payment stands; CancelReason and CancelledBy are set with it.
	CancelledAt  *time.Time
	CancelReason string
	CancelledBy  creditapplication.Author
	Version      int64
	CreatedAt    time.Time
	CreatedBy    membership.ID
	// CreatedByOperatorPersonID is the operator person who recorded it, or "".
	CreatedByOperatorPersonID string
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Payment {
	return &Payment{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID, amount: s.AmountPaise,
		method: s.Method, reference: s.Reference, paidOn: s.PaidOn, onAccount: s.OnAccount, cancelledAt: copyTime(s.CancelledAt),
		cancelReason: s.CancelReason, cancelledBy: s.CancelledBy, version: s.Version, createdAt: s.CreatedAt, createdBy: s.CreatedBy, createdByOperator: s.CreatedByOperatorPersonID}
}

func copyTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

// Version is the optimistic-concurrency token.
func (p *Payment) Version() int64 { return p.version }

// ID returns the primary key.
func (p *Payment) ID() ID { return p.id }

// TenantID returns the owning company.
func (p *Payment) TenantID() tenant.ID { return p.tenantID }

// NumberSeq is the sequence value of the display number (PAY-0001).
func (p *Payment) NumberSeq() int64 { return p.numberSeq }

// SupplierID returns the supplier paid.
func (p *Payment) SupplierID() string { return p.supplierID }

// AmountPaise returns the amount paid.
func (p *Payment) AmountPaise() int64 { return p.amount }

// Method returns how the money moved.
func (p *Payment) Method() Method { return p.method }

// Reference returns the bank or cheque reference.
func (p *Payment) Reference() string { return p.reference }

// PaidOn returns the payment date.
func (p *Payment) PaidOn() time.Time { return p.paidOn }

// OnAccountPaise is the part not set against a bill (an advance).
func (p *Payment) OnAccountPaise() int64 { return p.onAccount }

// CancelledAt returns a copy of when the payment was cancelled, or nil while it stands.
func (p *Payment) CancelledAt() *time.Time { return copyTime(p.cancelledAt) }

// CancelReason returns why the payment was cancelled, or "".
func (p *Payment) CancelReason() string { return p.cancelReason }

// CancelledBy returns who cancelled the payment (a member or the operator person), or the zero Author while it
// stands.
func (p *Payment) CancelledBy() creditapplication.Author { return p.cancelledBy }

// CreatedAt returns the creation instant.
func (p *Payment) CreatedAt() time.Time { return p.createdAt }

// CreatedBy returns the member that recorded the payment.
func (p *Payment) CreatedBy() membership.ID { return p.createdBy }

// CreatedByOperatorPersonID is the LeadKart operator person who recorded the payment inside the company's operator scope,
// or "": the payment read says created_by_support, never the person.
func (p *Payment) CreatedByOperatorPersonID() string { return p.createdByOperator }

// PullEvents drains the recorded domain events.
func (p *Payment) PullEvents() []Event {
	out := p.events
	p.events = nil
	return out
}

func (p *Payment) recordEvent(e Event) { p.events = append(p.events, e) }
