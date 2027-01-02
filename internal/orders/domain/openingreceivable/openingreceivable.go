// Package openingreceivable owns the [OpeningReceivable]: what a customer owed the company on the day
// it moved to LeadKart, imported from its old books (workbook importer, spec "Opening balances"). One
// row per open customer bill, plus one "difference" entry where the customer's ledger total differs
// from the sum of its open bills. An on-account receipt (money the customer paid that the old books
// never set against a bill) is a third kind: a credit on its account, never a bill, never paid.
//
// It counts like an invoice in receivables, ageing, the customer's balance and the credit exposure. It is
// settled only by credit applications (apply-credit spec, plan 2): a receipt, an opening credit or an overpaid
// invoice of the same customer applied to it; it never takes a payment of its own. A negative open amount is an
// opening credit, an advance the customer paid, and an on-account receipt is one too: each is credit to apply
// (it nets the customer's balance, is never aged and is never listed as owed) and a source of applications. A
// credit covers a bill only once it is applied to it; until then every bill ages and is alerted whole. The
// supplier side keeps the same rule for opening payables (package openingpayable).
//
// A released bill keeps its imported values: its missing number is filled once, and a wrong entry is
// cancelled, never edited ([OpeningReceivable.Cancel]). What is still owed is the receivables
// projection's stored settlement (open less the credit applied to it, plus its own credit applied to other
// bills), never a field of this aggregate.
package openingreceivable

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrInvalid is the sentinel of a constructor refusal (422).
var ErrInvalid = errors.New("openingreceivable: invalid")

// Limits mirroring the CHECK constraints of orders.opening_receivables.
const (
	// MaxNumberChars bounds the old system's bill number.
	MaxNumberChars = 100
	// MaxTermsDays bounds the credit terms a missing due date is worked out from (a customer
	// account's terms are 0 to 365 days).
	MaxTermsDays = 365
)

// ID is the primary key (a UUID).
type ID string

// String returns the UUID string.
func (id ID) String() string { return string(id) }

// Kind says what the entry stands for.
type Kind string

// The closed set of kinds (the CHECK of orders.opening_receivables.kind).
const (
	// KindBill is one open bill of the old books; it carries the bill's number, or misses it
	// ([OpeningReceivable.MissingFields]).
	KindBill Kind = "bill"
	// KindDifference is the gap between the customer's ledger total and its open bills; it has no
	// number.
	KindDifference Kind = "difference"
	// KindOnAccount is an on-account receipt: money the customer paid that the old books never set against
	// a bill (MARG's `*` bill of invoice type O; owner 2026-12-14). It is a credit on the customer's
	// account, never a bill: never due, never aged, never paid. Its number is the voucher's, optional.
	KindOnAccount Kind = "on_account"
	// KindBounceCharge is the customer's bounce charge on an order cancelled without a bill: owed like a bill,
	// posted by the cheque return, never imported or typed in.
	KindBounceCharge Kind = "bounce_charge"
)

// IsValid reports whether k is in the closed set.
func (k Kind) IsValid() bool {
	return k == KindBill || k == KindDifference || k == KindOnAccount || k == KindBounceCharge
}

// NewInput is the constructor input.
type NewInput struct {
	ID             ID
	TenantID       tenancy.ID
	CustomerLeadID string
	Kind           Kind
	Number         string
	// BillDate is the bill's date in the old books; DueOn its due date, zero for "work it out":
	// BillDate plus TermsDays.
	BillDate, DueOn time.Time
	TermsDays       int
	// BillAmountPaise is the bill's full amount when the source has it (information only).
	BillAmountPaise *int64
	// OpenPaise is what was still open at the cut-over: positive is owed, negative an advance received.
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

// OpeningReceivable is the aggregate root.
type OpeningReceivable struct {
	id              ID
	tenantID        tenancy.ID
	customerLeadID  string
	kind            Kind
	number          string
	billDate        time.Time
	dueOn           time.Time
	termsDays       int
	billAmountPaise *int64
	openPaise       int64
	importID        string
	createdAt       time.Time
	createdBy       memberid.ID
	operatorPerson  string
	origin          bulkimport.Origin
	events          []Registered

	cancelledAt    time.Time
	cancelReason   string
	cancelledBy    memberid.ID
	cancelOperator string
	cancellation   *Cancelled
}

// New posts an opening receivable by hand and records it [Registered] (source manual). A zero DueOn is
// BillDate plus TermsDays; OpenPaise is never zero; any entry may have no Number (a bill without one is
// incomplete: [OpeningReceivable.MissingFields]). Dates are calendar dates: the wall-clock date of the time given, kept at
// midnight UTC.
func New(in NewInput) (*OpeningReceivable, error) {
	o, err := build(in)
	if err != nil {
		return nil, err
	}
	o.record(Registered{TenantID: o.tenantID, ReceivableID: o.id, LeadID: o.customerLeadID, OpenPaise: o.openPaise, Source: SourceManual})
	return o, nil
}

// NewImported posts an opening receivable a workbook import landed, carrying the row's
// [bulkimport.Origin] (the import and the row's source key) and recording it [Registered] (source
// import). The origin's import replaces in.ImportID. Stored with [Repository.AddMany].
func NewImported(in NewInput, origin bulkimport.Origin) (*OpeningReceivable, error) {
	if origin.ImportID == uuid.Nil || origin.SourceKey == "" {
		return nil, fmt.Errorf("%w: an imported entry carries its import and source key", ErrInvalid)
	}
	in.ImportID = origin.ImportID.String()
	o, err := build(in)
	if err != nil {
		return nil, err
	}
	o.origin = origin
	o.record(Registered{TenantID: o.tenantID, ReceivableID: o.id, LeadID: o.customerLeadID, OpenPaise: o.openPaise,
		Source: SourceImport, Origin: origin})
	return o, nil
}

// build checks the entry's rules and makes it, recording nothing.
func build(in NewInput) (*OpeningReceivable, error) {
	for _, f := range [...]struct{ name, v string }{
		{"id", in.ID.String()}, {"tenant_id", in.TenantID.String()}, {"customer_lead_id", in.CustomerLeadID},
		{"import_id", in.ImportID},
	} {
		if _, err := uuid.Parse(f.v); err != nil {
			return nil, fmt.Errorf("%w: %s must be a uuid", ErrInvalid, f.name)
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
	number := strings.TrimSpace(in.Number)
	if err := textlimit.Chars("number", number, MaxNumberChars); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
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
	return &OpeningReceivable{
		id: in.ID, tenantID: in.TenantID, customerLeadID: in.CustomerLeadID, kind: in.Kind, number: number,
		billDate: billDate, dueOn: dueOn, termsDays: in.TermsDays, billAmountPaise: amount, openPaise: in.OpenPaise,
		importID: in.ImportID, createdAt: in.Now, createdBy: in.Actor, operatorPerson: in.OperatorPersonID,
	}, nil
}

// checkOnAccount holds the rules of an on-account receipt: a credit (open below zero) with no due date,
// no terms and no bill amount; it is never due, so its due date is its own date.
func checkOnAccount(in NewInput) error {
	switch {
	case in.Kind != KindOnAccount:
		return nil
	case in.OpenPaise >= 0:
		return fmt.Errorf("%w: an on-account receipt is a credit: open_paise must be below zero", ErrInvalid)
	case !in.DueOn.IsZero() || in.TermsDays != 0 || in.BillAmountPaise != nil:
		return fmt.Errorf("%w: an on-account receipt has no due date, terms or bill amount", ErrInvalid)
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
	if _, err := uuid.Parse(author); err != nil {
		return fmt.Errorf("%w: the author must be a uuid", ErrInvalid)
	}
	return nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID              ID
	TenantID        tenancy.ID
	CustomerLeadID  string
	Kind            Kind
	Number          string
	BillDate        time.Time
	DueOn           time.Time
	TermsDays       int
	BillAmountPaise *int64
	OpenPaise       int64
	ImportID        string
	CreatedAt       time.Time
	CreatedBy       memberid.ID
	OperatorPerson  string
	Origin          bulkimport.Origin

	CancelledAt    time.Time
	CancelReason   string
	CancelledBy    memberid.ID
	CancelOperator string
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *OpeningReceivable {
	return &OpeningReceivable{
		id: s.ID, tenantID: s.TenantID, customerLeadID: s.CustomerLeadID, kind: s.Kind, number: s.Number,
		billDate: s.BillDate, dueOn: s.DueOn, termsDays: s.TermsDays, billAmountPaise: s.BillAmountPaise,
		openPaise: s.OpenPaise, importID: s.ImportID, createdAt: s.CreatedAt, createdBy: s.CreatedBy,
		operatorPerson: s.OperatorPerson, origin: s.Origin,
		cancelledAt: s.CancelledAt, cancelReason: s.CancelReason, cancelledBy: s.CancelledBy, cancelOperator: s.CancelOperator,
	}
}

// IsCredit reports an opening credit (OpenPaise < 0): an advance received.
func (o *OpeningReceivable) IsCredit() bool { return o.openPaise < 0 }

// ID returns the primary key.
func (o *OpeningReceivable) ID() ID { return o.id }

// TenantID returns the owning company.
func (o *OpeningReceivable) TenantID() tenancy.ID { return o.tenantID }

// CustomerLeadID returns the customer (a CRM lead) who owes it.
func (o *OpeningReceivable) CustomerLeadID() string { return o.customerLeadID }

// Kind returns bill, difference or on_account.
func (o *OpeningReceivable) Kind() Kind { return o.kind }

// Number returns the old system's bill or voucher number ("" for a difference, maybe for a bill or an on-account receipt).
func (o *OpeningReceivable) Number() string { return o.number }

// BillDate returns the bill's date.
func (o *OpeningReceivable) BillDate() time.Time { return o.billDate }

// DueOn returns the due date it ages by.
func (o *OpeningReceivable) DueOn() time.Time { return o.dueOn }

// TermsDays returns the credit terms it was posted with.
func (o *OpeningReceivable) TermsDays() int { return o.termsDays }

// BillAmountPaise returns a copy of the bill's full amount, or nil when the source had none.
func (o *OpeningReceivable) BillAmountPaise() *int64 {
	if o.billAmountPaise == nil {
		return nil
	}
	v := *o.billAmountPaise
	return &v
}

// OpenPaise returns what was open at the cut-over (negative: an advance received).
func (o *OpeningReceivable) OpenPaise() int64 { return o.openPaise }

// ImportID returns the import that posted it.
func (o *OpeningReceivable) ImportID() string { return o.importID }

// CreatedAt returns when it was posted.
func (o *OpeningReceivable) CreatedAt() time.Time { return o.createdAt }

// CreatedBy returns the member who posted it ("" when an operator did).
func (o *OpeningReceivable) CreatedBy() memberid.ID { return o.createdBy }

// OperatorPersonID returns the LeadKart operator's person who posted it ("" when a member did).
func (o *OpeningReceivable) OperatorPersonID() string { return o.operatorPerson }

// Origin returns the import and source key it landed under; zero for an entry posted by hand.
func (o *OpeningReceivable) Origin() bulkimport.Origin { return o.origin }

// FieldBillNumber is the gap of a bill imported without its number (a MARG bill has none; owner 2026-12-14).
const FieldBillNumber = "bill_number"

// MissingFields is the entry's gaps (computed, never stored): a bill without its number misses it (the
// company fills it in later; nothing is made up). A difference has no number and an on-account entry's
// is optional, so neither misses it. Never nil; blocks nothing.
func (o *OpeningReceivable) MissingFields() []completeness.Gap {
	return MissingFieldsOf(o.kind, o.number)
}

// MissingFieldsOf is the gaps of an entry of kind with number (trimmed), as [OpeningReceivable.MissingFields]
// answers them once it is posted: what an import foretells of a row it has not built.
func MissingFieldsOf(kind Kind, number string) []completeness.Gap {
	if kind == KindBill && number == "" {
		return completeness.GapsOf(completeness.KindOpeningReceivable, []string{FieldBillNumber})
	}
	return []completeness.Gap{}
}

// ErrNotABill is a fill of the number of an entry that is not a bill.
var ErrNotABill = errors.New("openingreceivable: only a bill's number is filled")

// FillNumber fills the number of a bill imported without one (owner 2026-12-14: an admin completes the
// imported gap). The number is trimmed and held to the import's rules ([ErrInvalid]: empty, over
// [MaxNumberChars] or holding U+0000). It is fill-only: a bill that has a number keeps it (the old books'
// history), so another number is a [*completeness.AlreadySetError] and the same one again changes nothing
// (changed false). An entry that is not a bill is [ErrNotABill]. Whether the bill's (customer, number,
// date) is free is the repository's to answer ([ErrDuplicate]).
func (o *OpeningReceivable) FillNumber(number string) (changed bool, err error) {
	if o.kind != KindBill {
		return false, fmt.Errorf("%w: %s is a %s", ErrNotABill, o.id, o.kind)
	}
	if !o.cancelledAt.IsZero() {
		return false, fmt.Errorf("%w: %s", ErrCancelled, o.id)
	}
	number = strings.TrimSpace(number)
	if number == "" {
		return false, fmt.Errorf("%w: number required", ErrInvalid)
	}
	if err := textlimit.Chars("number", number, MaxNumberChars); err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	switch o.number {
	case number:
		return false, nil
	case "":
		o.number = number
		return true, nil
	}
	return false, &completeness.AlreadySetError{Kind: completeness.KindOpeningReceivable, Fields: []string{FieldBillNumber}}
}
