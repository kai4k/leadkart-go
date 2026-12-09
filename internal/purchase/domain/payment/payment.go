// Package payment owns the [Payment] aggregate (supplier payment, PAY-0001): money paid to a supplier,
// allocated bill by bill (Tally's "Agst Ref"). What is not allocated stays "on account", an advance
// to set against a later bill.
//
// A payment is written once and never edited. The handler checks each allocation against the bill's
// outstanding amount under the bill's row lock; this aggregate checks the payment's own arithmetic.
package payment

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// ErrInvalid is the sentinel for constructor invariant violations (422).
var ErrInvalid = errors.New("payment: invalid")

// CashWarningPaise is the cash a company may pay one supplier in a day before the payment draws a
// warning: Income Tax Act s.40A(3) disallows cash payments above 10,000 rupees a day to one person.
const CashWarningPaise = 10_000 * 100

// MaxAllocations bounds a document.
const MaxAllocations = 100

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

// Allocation is the part of a payment set against one bill, or against one opening payable (what was
// owed to the supplier at the cut-over to LeadKart, workbook importer): exactly one of BillID and
// OpeningPayableID is set.
type Allocation struct {
	BillID           string `json:"bill_id,omitzero"`
	OpeningPayableID string `json:"opening_payable_id,omitzero"`
	AmountPaise      int64  `json:"amount_paise"`
}

// IsOpening reports an allocation to an opening payable.
func (a Allocation) IsOpening() bool { return a.OpeningPayableID != "" }

// target is what the allocation settles, unique across both kinds.
func (a Allocation) target() string {
	if a.IsOpening() {
		return "opening:" + a.OpeningPayableID
	}
	return "bill:" + a.BillID
}

// NewInput is the constructor input.
type NewInput struct {
	ID          ID
	TenantID    tenant.ID
	NumberSeq   int64
	Actor       membership.ID
	SupplierID  string
	AmountPaise int64
	Method      Method
	Reference   string
	PaidOn      time.Time
	Allocations []Allocation
	Now         time.Time
}

// Payment is the aggregate root.
type Payment struct {
	id          ID
	tenantID    tenant.ID
	numberSeq   int64
	supplierID  string
	amount      int64
	method      Method
	reference   string
	paidOn      time.Time
	allocations []Allocation
	onAccount   int64
	version     int64
	createdAt   time.Time
	createdBy   membership.ID
	events      []Event
}

// New constructs a payment: the allocations are distinct bills or opening payables, each positive, and sum to at most
// the amount; the rest is on account.
func New(in NewInput) (*Payment, error) {
	if err := validate.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if err := validate.UUID(ErrInvalid, "supplier_id", in.SupplierID); err != nil {
		return nil, err
	}
	if in.NumberSeq <= 0 || in.PaidOn.IsZero() || !in.Method.IsValid() {
		return nil, fmt.Errorf("%w: number_seq, paid_on and a known method are required", ErrInvalid)
	}
	if err := validate.Positive(ErrInvalid, "amount_paise", in.AmountPaise); err != nil {
		return nil, err
	}
	ref, err := validate.Text(ErrInvalid, "reference", in.Reference, 100, true)
	if err != nil {
		return nil, err
	}
	if len(in.Allocations) > MaxAllocations {
		return nil, fmt.Errorf("%w: at most %d allocations", ErrInvalid, MaxAllocations)
	}
	allocated, err := checkAllocations(in.Allocations)
	if err != nil {
		return nil, err
	}
	if allocated > in.AmountPaise {
		return nil, fmt.Errorf("%w: allocations (%d) exceed the payment (%d)", ErrInvalid, allocated, in.AmountPaise)
	}
	now := in.Now.UTC()
	p := &Payment{id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.SupplierID, amount: in.AmountPaise,
		method: in.Method, reference: ref, paidOn: in.PaidOn.UTC(), allocations: append([]Allocation(nil), in.Allocations...),
		onAccount: in.AmountPaise - allocated, createdAt: now, createdBy: in.Actor}
	p.recordEvent(ChangedEvent{PaymentID: p.id, TenantID: p.tenantID, SupplierID: p.supplierID, AmountPaise: p.amount, Action: ActionRecorded, At: now})
	return p, nil
}

func checkAllocations(as []Allocation) (int64, error) {
	var sum int64
	seen := map[string]bool{}
	for _, a := range as {
		if (a.BillID == "") == (a.OpeningPayableID == "") {
			return 0, fmt.Errorf("%w: an allocation names a bill or an opening payable, exactly one", ErrInvalid)
		}
		if err := validate.UUID(ErrInvalid, "allocation target", a.BillID+a.OpeningPayableID); err != nil {
			return 0, err
		}
		if err := validate.Positive(ErrInvalid, "allocation amount_paise", a.AmountPaise); err != nil {
			return 0, err
		}
		if seen[a.target()] {
			return 0, fmt.Errorf("%w: %s is allocated twice", ErrInvalid, a.target())
		}
		seen[a.target()] = true
		sum += a.AmountPaise
	}
	return sum, nil
}

// ApplyAdvance sets money held on account against bills (Tally's Agst Ref from On Account): each
// allocation joins the payment's allocations (a bill already allocated gets more), and the on-account
// amount comes down by their sum. More than is on account is [ErrExceedsOnAccount]. The bills themselves
// are settled by the handler under their row locks.
func (p *Payment) ApplyAdvance(as []Allocation, now time.Time) error {
	if len(as) == 0 || len(p.allocations)+len(as) > MaxAllocations {
		return fmt.Errorf("%w: between 1 allocation and %d in all", ErrInvalid, MaxAllocations)
	}
	sum, err := checkAllocations(as)
	if err != nil {
		return err
	}
	if sum > p.onAccount {
		return fmt.Errorf("%w: %d on account, %d asked", ErrExceedsOnAccount, p.onAccount, sum)
	}
	p.allocations = mergeAllocations(p.allocations, as)
	p.onAccount -= sum
	p.version++
	p.recordEvent(ChangedEvent{PaymentID: p.id, TenantID: p.tenantID, SupplierID: p.supplierID, AmountPaise: sum, Action: ActionAdvanceApplied, At: now.UTC()})
	return nil
}

// ErrExceedsOnAccount — an advance applied beyond what the payment holds on account (409).
var ErrExceedsOnAccount = errors.New("payment: more than the amount held on account")

func mergeAllocations(have, add []Allocation) []Allocation {
	out := append([]Allocation(nil), have...)
	for _, a := range add {
		merged := false
		for i := range out {
			if out[i].target() == a.target() {
				out[i].AmountPaise += a.AmountPaise
				merged = true
			}
		}
		if !merged {
			out = append(out, a)
		}
	}
	return out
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
	Allocations []Allocation
	OnAccount   int64
	Version     int64
	CreatedAt   time.Time
	CreatedBy   membership.ID
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *Payment {
	return &Payment{id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID, amount: s.AmountPaise,
		method: s.Method, reference: s.Reference, paidOn: s.PaidOn, allocations: s.Allocations, onAccount: s.OnAccount,
		version: s.Version, createdAt: s.CreatedAt, createdBy: s.CreatedBy}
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

// Allocations returns a copy of the bill-wise allocations.
func (p *Payment) Allocations() []Allocation { return append([]Allocation(nil), p.allocations...) }

// OnAccountPaise is the part not set against a bill (an advance).
func (p *Payment) OnAccountPaise() int64 { return p.onAccount }

// CreatedAt returns the creation instant.
func (p *Payment) CreatedAt() time.Time { return p.createdAt }

// CreatedBy returns the member that recorded the payment.
func (p *Payment) CreatedBy() membership.ID { return p.createdBy }

// PullEvents drains the recorded domain events.
func (p *Payment) PullEvents() []Event {
	out := p.events
	p.events = nil
	return out
}

func (p *Payment) recordEvent(e Event) { p.events = append(p.events, e) }
