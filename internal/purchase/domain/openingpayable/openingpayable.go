// Package openingpayable owns the [OpeningPayable]: what the company owed a supplier on the day it moved
// to LeadKart, imported from its old books (workbook importer, spec "Opening balances"). One row per
// open supplier bill, plus one "difference" entry where the supplier's ledger total differs from the
// sum of its open bills. It is the mirror of Orders' opening receivable. An on-account payment
// (money the company paid that the old books never set against a bill) is a third kind: a credit on the
// supplier's account, never a bill, never paid.
//
// It counts like a purchase bill in the payables list, the ageing, the supplier's statement and its
// balance, and supplier credit (a payment, an opening credit, a bill-less debit note) is applied to it
// while it still owes ([OpeningPayable.ApplyPayment]). A negative open amount is an advance the company
// paid: it stands on account in the supplier's balance and is never aged, and an on-account payment does
// the same. Such an opening credit is itself a source of credit, applied to the supplier's bills and opening
// bills ([OpeningPayable.UseCredit], apply-credit spec 2026-12-14); until it is, it covers none of them on
// the read side: they are listed, aged and due in full, and their due alert says what stands on account.
//
// The imported values are written once and never change (a released bill keeps them); like a bill row,
// only the settlement (paid, applied, outstanding = open - paid + applied) moves, under the row's lock.
package openingpayable

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// Sentinels.
var (
	// ErrInvalid is a constructor or payment refusal (422).
	ErrInvalid = errors.New("openingpayable: invalid")
	// ErrExceedsOutstanding — a payment larger than what is still owed (409).
	ErrExceedsOutstanding = errors.New("openingpayable: more than the outstanding amount")
	// ErrSettled — money was paid on the entry or used from it, so it can no longer be cancelled (409).
	ErrSettled = errors.New("openingpayable: money has already moved on this entry")
	// ErrCancelled — the entry is cancelled and takes no further change (409).
	ErrCancelled = errors.New("openingpayable: the entry is cancelled")
)

// Limits mirroring the CHECK constraints of purchase.opening_payables.
const (
	// MaxNumberChars bounds the supplier's bill number (a purchase bill's invoice_no is 1..100).
	MaxNumberChars = 100
	// MaxTermsDays bounds the credit terms a missing due date is worked out from.
	MaxTermsDays = 365
	// MaxReasonChars bounds why an entry was cancelled.
	MaxReasonChars = 500
)

// ID is the primary key (a UUID).
type ID string

// String returns the UUID string.
func (id ID) String() string { return string(id) }

// Kind says what the entry stands for.
type Kind string

// The closed set of kinds (the CHECK of purchase.opening_payables.kind).
const (
	// KindBill is one open supplier bill of the old books; it carries the bill's number, or misses it
	// ([OpeningPayable.MissingFields]).
	KindBill Kind = "bill"
	// KindDifference is the gap between the supplier's ledger total and its open bills; no number.
	KindDifference Kind = "difference"
	// KindOnAccount is an on-account payment: money the company paid the supplier that the old books never
	// set against a bill (MARG's `*` bill of invoice type O; owner 2026-12-14). It is a credit on the
	// supplier's account, never a bill: never due, never aged, never paid. Its number is the voucher's,
	// optional.
	KindOnAccount Kind = "on_account"
)

// IsValid reports whether k is in the closed set.
func (k Kind) IsValid() bool { return k == KindBill || k == KindDifference || k == KindOnAccount }

// NewInput is the constructor input.
type NewInput struct {
	ID         ID
	TenantID   tenancy.ID
	SupplierID string
	Kind       Kind
	Number     string
	// BillDate is the bill's date in the old books; DueOn its due date, zero for "work it out":
	// BillDate plus TermsDays.
	BillDate, DueOn time.Time
	TermsDays       int
	// BillAmountPaise is the bill's full amount when the source has it (information only).
	BillAmountPaise *int64
	// OpenPaise is what was still open at the cut-over: positive is owed, negative an advance paid.
	OpenPaise int64
	// ImportID is the import that posted it.
	ImportID string
	// Actor is the member who posted it; OperatorPersonID the LeadKart operator's person instead, when
	// staff import inside the company's operator scope without a membership there (ADR 0080). Exactly
	// one is set.
	Actor            memberid.ID
	OperatorPersonID string
	Now              time.Time
}

// OpeningPayable is the aggregate root.
type OpeningPayable struct {
	id              ID
	tenantID        tenancy.ID
	supplierID      string
	kind            Kind
	number          string
	billDate        time.Time
	dueOn           time.Time
	termsDays       int
	billAmountPaise *int64
	openPaise       int64
	paid            int64
	applied         int64
	outstanding     int64
	importID        string
	version         int64
	createdAt       time.Time
	updatedAt       time.Time
	createdBy       memberid.ID
	operatorPerson  string
	origin          *bulkimport.Origin
	events          []Event
	cancelledAt     time.Time
	cancelReason    string
	cancelledBy     memberid.ID
	cancelOperator  string
}

// build checks the input and makes the entry; its factories record the fact.
//
// An opening payable is posted by an import: [NewImported] is the factory the importer calls, [New] the
// same entry with no origin (tests and the Orders poster that [NewImported] replaces).
//
// A zero DueOn is BillDate plus TermsDays; OpenPaise is never zero; any entry may have no Number (a bill
// without one is incomplete: [OpeningPayable.MissingFields]). Dates are calendar dates: the wall-clock date of the time
// given, kept at midnight UTC. Nothing is paid yet: the outstanding amount is the open one.
func build(in NewInput) (*OpeningPayable, error) {
	for _, f := range [...]struct{ name, v string }{
		{"id", in.ID.String()}, {"tenant_id", in.TenantID.String()}, {"supplier_id", in.SupplierID},
		{"import_id", in.ImportID},
	} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return nil, err
		}
	}
	if err := checkAuthor(in.Actor, in.OperatorPersonID); err != nil {
		return nil, err
	}
	if !in.Kind.IsValid() {
		return nil, fmt.Errorf("%w: kind %q is not bill, difference or on_account", ErrInvalid, in.Kind)
	}
	if err := checkOnAccount(in); err != nil {
		return nil, err
	}
	number, err := fieldcheck.Text(ErrInvalid, "number", in.Number, MaxNumberChars, true)
	if err != nil {
		return nil, err
	}
	if in.OpenPaise == 0 {
		return nil, fmt.Errorf("%w: open_paise must not be zero", ErrInvalid)
	}
	if in.BillDate.IsZero() || in.Now.IsZero() {
		return nil, fmt.Errorf("%w: bill_date and now are required", ErrInvalid)
	}
	if in.TermsDays < 0 || in.TermsDays > MaxTermsDays {
		return nil, fmt.Errorf("%w: terms are 0 to %d days", ErrInvalid, MaxTermsDays)
	}
	billDate := fieldcheck.CalendarDate(in.BillDate)
	dueOn := billDate.AddDate(0, 0, in.TermsDays)
	if !in.DueOn.IsZero() {
		dueOn = fieldcheck.CalendarDate(in.DueOn)
	}
	if dueOn.Before(billDate) {
		return nil, fmt.Errorf("%w: due_on %s is before bill_date %s", ErrInvalid, dueOn.Format(time.DateOnly), billDate.Format(time.DateOnly))
	}
	var amount *int64
	if in.BillAmountPaise != nil {
		v := *in.BillAmountPaise
		amount = &v
	}
	return &OpeningPayable{
		id: in.ID, tenantID: in.TenantID, supplierID: in.SupplierID, kind: in.Kind, number: number,
		billDate: billDate, dueOn: dueOn, termsDays: in.TermsDays, billAmountPaise: amount, openPaise: in.OpenPaise,
		outstanding: in.OpenPaise, importID: in.ImportID, createdAt: in.Now, updatedAt: in.Now, createdBy: in.Actor,
		operatorPerson: in.OperatorPersonID,
	}, nil
}

// checkOnAccount holds the rules of an on-account payment: a credit (open below zero) with no due date,
// no terms and no bill amount; it is never due, so its due date is its own date.
func checkOnAccount(in NewInput) error {
	switch {
	case in.Kind != KindOnAccount:
		return nil
	case in.OpenPaise >= 0:
		return fmt.Errorf("%w: an on-account payment is a credit: open_paise must be below zero", ErrInvalid)
	case !in.DueOn.IsZero() || in.TermsDays != 0 || in.BillAmountPaise != nil:
		return fmt.Errorf("%w: an on-account payment has no due date, terms or bill amount", ErrInvalid)
	}
	return nil
}

// checkAuthor holds the ADR 0080 creator rule: exactly one of the member and the operator's person, a uuid.
func checkAuthor(actor memberid.ID, operatorPersonID string) error {
	author := actor.String()
	if (author == "") == (operatorPersonID == "") {
		return fmt.Errorf("%w: exactly one of the actor and the operator person", ErrInvalid)
	}
	if author == "" {
		author = operatorPersonID
	}
	return fieldcheck.UUID(ErrInvalid, "author", author)
}

// calendarDate is t's wall-clock date at midnight UTC (the storage of a `date`).

// ApplyPayment takes an application of supplier credit (a payment or an opening credit) off what is still owed.
// Only an open entry takes one: a bill or a difference that still owes; an on-account entry, a credit and an
// entry paid in full are [creditapplication.ErrTargetNotOpen]. More than is owed is [ErrExceedsOutstanding]; a
// non-positive amount is [ErrInvalid].
//
// Neither it nor the other settlement moves below record a domain event, as Orders' opening receivable records
// none (T9 review m5): the credit application's own Applied or Reversed event is the event of this change, in the
// same transaction, and nothing consumes a per-payable settlement event.
func (o *OpeningPayable) ApplyPayment(amount int64, now time.Time) error {
	if err := o.Balance().CheckPayment(amount); err != nil {
		return err
	}
	o.paid += amount
	o.outstanding -= amount
	o.touch(now)
	return nil
}

// Balance is what an opening payable owes as it stands: the fields a settlement of it reads (its kind, what it was
// opened at, its bill date and what is outstanding), taken from the whole entry ([OpeningPayable.Balance]) or read
// alone (a credit write checking its targets in one read before its first write).
type Balance struct {
	ID          ID
	Kind        Kind
	OpenPaise   int64
	BillDate    time.Time
	Outstanding int64
}

// IsCredit reports an advance paid to the supplier (OpenPaise < 0): a source of credit, never a target.
func (b Balance) IsCredit() bool { return b.OpenPaise < 0 }

// CheckPayment is the refusal of [OpeningPayable.ApplyPayment] of amount, or nil, in this order: not open
// ([creditapplication.ErrTargetNotOpen]), a non-positive amount ([ErrInvalid]), more than is owed
// ([ErrExceedsOutstanding]). It is pure, the one place of the rule: the entry's own payment asks it, and so can a
// writer deciding a refusal before its first write.
func (b Balance) CheckPayment(amount int64) error {
	if b.Kind == KindOnAccount || b.Outstanding <= 0 {
		return fmt.Errorf("%w: opening payable %s owes nothing (%s, %d outstanding)", creditapplication.ErrTargetNotOpen, b.ID, b.Kind, b.Outstanding)
	}
	if err := fieldcheck.Positive(ErrInvalid, "amount_paise", amount); err != nil {
		return err
	}
	if amount > b.Outstanding {
		return fmt.Errorf("%w: %d owed, %d asked", ErrExceedsOutstanding, b.Outstanding, amount)
	}
	return nil
}

// Balance is the entry's [Balance] as it stands.
func (o *OpeningPayable) Balance() Balance {
	return Balance{ID: o.id, Kind: o.kind, OpenPaise: o.openPaise, BillDate: o.billDate, Outstanding: o.outstanding}
}

// ReversePayment puts back on what is owed an amount an application had paid, when that application is
// reversed. It refuses only an amount the entry was never paid ([ErrInvalid]): for one it was paid it never
// refuses, whatever was paid since.
func (o *OpeningPayable) ReversePayment(amount int64, now time.Time) error {
	if amount <= 0 || amount > o.paid {
		return fmt.Errorf("%w: %d asked back of %d paid", ErrInvalid, amount, o.paid)
	}
	o.paid -= amount
	o.outstanding += amount
	o.touch(now)
	return nil
}

// UseCredit applies amount of an opening credit (an entry imported below zero, with credit left) to the
// supplier's bills: the outstanding rises toward zero and the applied amount counts it. An entry that owes, or
// whose credit is used up, is [creditapplication.ErrSourceNotCredit]; more than is left is
// [creditapplication.ErrExceedsCredit]; a non-positive amount is [ErrInvalid].
// Like [OpeningPayable.ApplyPayment] it records no event: the credit application is the fact (ADR 0083; the
// reasoning is payment.Payment.UseCredit's).
func (o *OpeningPayable) UseCredit(amount int64, now time.Time) error {
	if err := checkUse(o, amount); err != nil {
		return err
	}
	o.applied += amount
	o.outstanding += amount
	o.touch(now)
	return nil
}

// checkUse is the refusal of [OpeningPayable.UseCredit], or nil: a pure guard, the same shape as the payment's.
func checkUse(o *OpeningPayable, amount int64) error {
	switch {
	case !o.IsCredit() || o.outstanding >= 0:
		return fmt.Errorf("%w: opening payable %s holds no credit (%d outstanding)", creditapplication.ErrSourceNotCredit, o.id, o.outstanding)
	case amount <= 0:
		return fmt.Errorf("%w: amount must be > 0", ErrInvalid)
	case amount > -o.outstanding:
		return fmt.Errorf("%w: %d of credit left, %d asked", creditapplication.ErrExceedsCredit, -o.outstanding, amount)
	}
	return nil
}

// RestoreCredit gives an opening credit back amount of what was applied from it, when that application is
// reversed. More than was applied is [ErrInvalid]. It records no event: the reversal is the fact (ADR 0083).
func (o *OpeningPayable) RestoreCredit(amount int64, now time.Time) error {
	if amount <= 0 || amount > o.applied {
		return fmt.Errorf("%w: %d given back of %d applied", ErrInvalid, amount, o.applied)
	}
	o.applied -= amount
	o.outstanding -= amount
	o.touch(now)
	return nil
}

// touch moves the version and the update time of a settlement change.
func (o *OpeningPayable) touch(now time.Time) {
	o.version++
	o.updatedAt = now.UTC()
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID               ID
	TenantID         tenancy.ID
	SupplierID       string
	Kind             Kind
	Number           string
	BillDate         time.Time
	DueOn            time.Time
	TermsDays        int
	BillAmountPaise  *int64
	OpenPaise        int64
	PaidPaise        int64
	AppliedPaise     int64
	OutstandingPaise int64
	ImportID         string
	Version          int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
	CreatedBy        memberid.ID
	OperatorPerson   string
	CancelledAt      time.Time
	CancelReason     string
	CancelledBy      memberid.ID
	CancelOperator   string
	// Origin is the import and key the entry landed under; nil when it carries no key.
	Origin *bulkimport.Origin
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *OpeningPayable {
	return &OpeningPayable{
		id: s.ID, tenantID: s.TenantID, supplierID: s.SupplierID, kind: s.Kind, number: s.Number,
		billDate: s.BillDate, dueOn: s.DueOn, termsDays: s.TermsDays, billAmountPaise: s.BillAmountPaise,
		openPaise: s.OpenPaise, paid: s.PaidPaise, applied: s.AppliedPaise, outstanding: s.OutstandingPaise, importID: s.ImportID,
		version: s.Version, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt, createdBy: s.CreatedBy,
		operatorPerson: s.OperatorPerson, origin: s.Origin,
		cancelledAt: s.CancelledAt, cancelReason: s.CancelReason, cancelledBy: s.CancelledBy, cancelOperator: s.CancelOperator,
	}
}

// IsCredit reports an advance paid to the supplier (OpenPaise < 0).
func (o *OpeningPayable) IsCredit() bool { return o.Balance().IsCredit() }

// ID returns the primary key.
func (o *OpeningPayable) ID() ID { return o.id }

// TenantID returns the owning company.
func (o *OpeningPayable) TenantID() tenancy.ID { return o.tenantID }

// SupplierID returns the supplier owed.
func (o *OpeningPayable) SupplierID() string { return o.supplierID }

// Kind returns bill, difference or on_account.
func (o *OpeningPayable) Kind() Kind { return o.kind }

// Number returns the supplier's bill or the voucher number ("" for a difference, maybe for a bill or an on-account payment).
func (o *OpeningPayable) Number() string { return o.number }

// BillDate returns the bill's date.
func (o *OpeningPayable) BillDate() time.Time { return o.billDate }

// DueOn returns the due date it ages by.
func (o *OpeningPayable) DueOn() time.Time { return o.dueOn }

// TermsDays returns the credit terms it was posted with.
func (o *OpeningPayable) TermsDays() int { return o.termsDays }

// BillAmountPaise returns a copy of the bill's full amount, or nil when the source had none.
func (o *OpeningPayable) BillAmountPaise() *int64 {
	if o.billAmountPaise == nil {
		return nil
	}
	v := *o.billAmountPaise
	return &v
}

// OpenPaise returns what was open at the cut-over (negative: an advance paid).
func (o *OpeningPayable) OpenPaise() int64 { return o.openPaise }

// PaidPaise returns what payments have taken off it since.
func (o *OpeningPayable) PaidPaise() int64 { return o.paid }

// AppliedPaise returns what was applied from an opening credit to the supplier's bills since.
func (o *OpeningPayable) AppliedPaise() int64 { return o.applied }

// OutstandingPaise returns what is still owed (open less paid, plus what was applied of a
// credit); negative for the credit left of an advance.
func (o *OpeningPayable) OutstandingPaise() int64 { return o.outstanding }

// ImportID returns the import that posted it.
func (o *OpeningPayable) ImportID() string { return o.importID }

// Version is the optimistic-concurrency token.
func (o *OpeningPayable) Version() int64 { return o.version }

// CreatedAt returns when it was posted.
func (o *OpeningPayable) CreatedAt() time.Time { return o.createdAt }

// UpdatedAt returns when its settlement last moved.
func (o *OpeningPayable) UpdatedAt() time.Time { return o.updatedAt }

// CreatedBy returns the member who posted it ("" when an operator did).
func (o *OpeningPayable) CreatedBy() memberid.ID { return o.createdBy }

// OperatorPersonID returns the LeadKart operator's person who posted it ("" when a member did).
func (o *OpeningPayable) OperatorPersonID() string { return o.operatorPerson }

// New posts an opening payable that no import landed (no origin): see [build] for the rules. It records
// [Registered]. No production code calls it today (opening payables arrive by import, [NewImported]); it is
// kept for the posting path of Task X3 or a manual entry, and for the domain's own tests.
func New(in NewInput) (*OpeningPayable, error) {
	o, err := build(in)
	if err != nil {
		return nil, err
	}
	o.record(Registered{PayableID: o.id, TenantID: o.tenantID, SupplierID: o.supplierID, OpenPaise: o.openPaise, At: o.createdAt})
	return o, nil
}

// NewImported posts the opening payable the import of origin landed from the row keyed by origin's key:
// the entry carries the import and the key, which is the claim that it landed (design §4.2.1). The input's
// ImportID is the origin's. It records [Registered] with the origin. An origin no key can hold is
// [ErrInvalid].
func NewImported(in NewInput, origin bulkimport.Origin) (*OpeningPayable, error) {
	if _, err := bulkimport.NewOrigin(origin.ImportID, origin.SourceKey); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	in.ImportID = origin.ImportID.String()
	o, err := build(in)
	if err != nil {
		return nil, err
	}
	o.origin = &origin
	recorded := origin // the event holds its own copy: the aggregate's provenance is not reachable through it
	o.record(Registered{PayableID: o.id, TenantID: o.tenantID, SupplierID: o.supplierID, OpenPaise: o.openPaise, Origin: &recorded, At: o.createdAt})
	return o, nil
}

// recordEvent notes a fact for the adapter to drain.
func (o *OpeningPayable) recordEvent(e Event) { o.events = append(o.events, e) }

// record is [OpeningPayable.recordEvent] under the name TestArch_ImportableAggregatesRecordRegistered
// looks for in a factory (record(Registered{…})); TestArch_MutatorsEmitEventsOnStateChange looks for
// recordEvent in a mutator. Both gates bind, so the aggregate answers to both names.
func (o *OpeningPayable) record(e Event) { o.recordEvent(e) }

// PullEvents drains the recorded domain events.
func (o *OpeningPayable) PullEvents() []Event {
	out := o.events
	o.events = nil
	return out
}

// Origin returns the import and row key the entry landed under; nil for one no import landed.
func (o *OpeningPayable) Origin() *bulkimport.Origin {
	if o.origin == nil {
		return nil
	}
	c := *o.origin
	return &c
}

// FieldBillNumber is the gap of a bill imported without its number (a MARG bill has none; owner 2026-12-14).
const FieldBillNumber = "bill_number"

// MissingFields is the entry's gaps (computed, never stored): a bill without its number misses it (the
// company fills it in later; nothing is made up). A difference has no number and an on-account entry's
// is optional, so neither misses it. Never nil; blocks nothing.
func (o *OpeningPayable) MissingFields() []completeness.Gap { return MissingFieldsOf(o.kind, o.number) }

// MissingFieldsOf is the gaps of an entry of kind with number (trimmed), as [OpeningPayable.MissingFields]
// answers them once it is posted: what an import foretells of a row it has not built.
func MissingFieldsOf(kind Kind, number string) []completeness.Gap {
	if kind == KindBill && number == "" {
		return completeness.GapsOf(completeness.KindOpeningPayable, []string{FieldBillNumber})
	}
	return []completeness.Gap{}
}

// ErrNotABill is a fill of the number of an entry that is not a bill.
var ErrNotABill = errors.New("openingpayable: only a bill's number is filled")

// FillNumber fills the number of a bill imported without one (owner 2026-12-14: an admin completes the
// imported gap), moving the version and the update time. The number is trimmed and held to the import's
// rules ([ErrInvalid]: empty, over [MaxNumberChars] or holding U+0000). It is fill-only: a bill that has a
// number keeps it (the old books' history), so another number is a [*completeness.AlreadySetError] and the
// same one again changes nothing (changed false). An entry that is not a bill is [ErrNotABill]. Whether
// the bill's (supplier, number, date) is free is the repository's to answer ([ErrDuplicate]).
func (o *OpeningPayable) FillNumber(number string, now time.Time) (changed bool, err error) {
	if o.kind != KindBill {
		return false, fmt.Errorf("%w: %s is a %s", ErrNotABill, o.id, o.kind)
	}
	if !o.cancelledAt.IsZero() {
		return false, fmt.Errorf("%w: opening payable %s", ErrCancelled, o.id)
	}
	number, err = fieldcheck.Text(ErrInvalid, "number", number, MaxNumberChars, false)
	if err != nil {
		return false, err
	}
	switch o.number {
	case number:
		return false, nil
	case "":
		o.number = number
		o.version++
		o.updatedAt = now.UTC()
		return true, nil
	}
	return false, &completeness.AlreadySetError{Kind: completeness.KindOpeningPayable, Fields: []string{FieldBillNumber}}
}
