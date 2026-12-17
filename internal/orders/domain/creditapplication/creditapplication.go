// Package creditapplication owns the customer credit application (apply-credit spec 2026-12-14): one entry setting a
// customer's credit against what the customer owes the company. A source holds the credit: a receipt's money on
// account, an opening credit (an opening receivable below zero) or an overpaid invoice. A target owes: an invoice or
// an opening bill. Both sides are of one customer and a source never applies to itself.
//
// The entries are written once and never changed or deleted (ADR 0071): an application's net effect is +amount, and
// it is undone by a reversal, a new entry naming it (ReversesID) with the same party, source, target and amount, a
// reason, and a net effect of -amount. An application is reversed at most once and a reversal never.
//
// A [Batch] is what one write adds: the applications of one source ([NewBatch]) or one reversal ([NewReversal]).
// This package checks the entries' own shape and, in [CheckLines], the lines against the balances the caller read
// under the customer's money lock; the credit a source holds is the source aggregate's business, moved under its row
// lock in the transaction that adds the batch. They answer this package's sentinels, so the refusal of an
// application is spelled once.
package creditapplication

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Sentinels: the refusals of applying and reversing credit (the apply-credit vocabulary, settlement.Code*).
var (
	// ErrInvalid — an entry of the wrong shape (422).
	ErrInvalid = errors.New("creditapplication: invalid")
	// ErrExceedsCredit — more than the source holds (409 exceeds_credit).
	ErrExceedsCredit = errors.New("creditapplication: more than the source's credit")
	// ErrExceedsOutstanding — more than the target owes (409 exceeds_outstanding).
	ErrExceedsOutstanding = errors.New("creditapplication: more than the target's outstanding amount")
	// ErrNotSameParty — the source or a target is of another customer (422 not_same_party).
	ErrNotSameParty = errors.New("creditapplication: not of the same customer")
	// ErrTargetNotOpen — the target owes nothing it may be settled for: paid, or an opening
	// that is a credit itself (409 target_not_open).
	ErrTargetNotOpen = errors.New("creditapplication: the target is not open")
	// ErrOrderSettling — an invoice of an order that is cancelled and whose settlement has not run yet: frozen, neither a
	// source nor a target, and no application in or out of it is reversed (409 order_settling, re-review N2): the
	// settlement alone decides that money, on the figures the cancel showed.
	ErrOrderSettling = errors.New("creditapplication: the invoice's order is cancelled and its settlement has not run yet")
	// ErrSourceNotCredit — the source holds no credit to apply: a receipt cancelled, pending or held for an order, an invoice
	// or opening that is not below zero (409 source_not_credit).
	ErrSourceNotCredit = errors.New("creditapplication: the source holds no credit")
	// ErrAlreadyReversed — the application has its reversal (409 already_reversed).
	ErrAlreadyReversed = errors.New("creditapplication: already reversed")
	// ErrNotReversible — the entry is a reversal, never reversed itself (409 reversal_not_reversible).
	ErrNotReversible = errors.New("creditapplication: a reversal is not reversible")
	// ErrAppliedBeforeDocument — applied before the source's or a target's document date (422
	// applied_before_document).
	ErrAppliedBeforeDocument = errors.New("creditapplication: applied before the document's date")
)

// MaxReasonChars bounds a reversal's reason (the CHECK of orders.credit_applications.reason).
const MaxReasonChars = 500

// ID is the primary key of an application (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// SourceKind is what holds the credit.
type SourceKind string

// The closed set of sources; they match the CHECK of orders.credit_applications.source_kind.
const (
	SourceReceipt SourceKind = "receipt"
	SourceOpening SourceKind = "opening"
	SourceInvoice SourceKind = "invoice"
)

// IsValid reports whether k is in the closed set.
func (k SourceKind) IsValid() bool {
	return k == SourceReceipt || k == SourceOpening || k == SourceInvoice
}

// TargetKind is what owes.
type TargetKind string

// The closed set of targets; they match the CHECK of orders.credit_applications.target_kind.
const (
	TargetInvoice TargetKind = "invoice"
	TargetOpening TargetKind = "opening"
)

// IsValid reports whether k is in the closed set.
func (k TargetKind) IsValid() bool { return k == TargetInvoice || k == TargetOpening }

// Line is one application asked for: an amount set against one target.
type Line struct {
	TargetKind  TargetKind
	TargetID    string
	AmountPaise int64
}

// Author is who wrote the entry: a member of the company, or LeadKart's operator person when staff work inside
// the company's operator scope without a membership there (ADR 0080). Exactly one is set.
type Author struct {
	MembershipID     membership.ID
	OperatorPersonID string
}

// Check refuses an author that is not exactly one uuid, a member or the operator person, with the caller's
// invalid sentinel (an application's [ErrInvalid], a receipt cancellation's own): the rule is this type's, the
// refusal the writer's.
func (a Author) Check(invalid error) error {
	id := a.MembershipID.String()
	if (id == "") == (a.OperatorPersonID == "") {
		return fmt.Errorf("%w: exactly one of the member and the operator person", invalid)
	}
	if id == "" {
		id = a.OperatorPersonID
	}
	return fieldcheck.UUID(invalid, "author", id)
}

// Application is one entry: an application of credit, or the reversal of one.
type Application struct {
	id           ID
	tenantID     tenant.ID
	partyID      string
	sourceKind   SourceKind
	sourceID     string
	targetKind   TargetKind
	targetID     string
	amount       int64
	reversesID   ID
	reason       string
	appliedOn    time.Time
	createdAt    time.Time
	author       Author
	reversedByID ID
}

// NewInput is the input of [NewBatch]. AppliedOn is a calendar date (its wall-clock date is kept); NewID mints
// each application's id.
type NewInput struct {
	TenantID   tenant.ID
	PartyID    string
	SourceKind SourceKind
	SourceID   string
	AppliedOn  time.Time
	Lines      []Line
	Author     Author
	Now        time.Time
	NewID      func() ID
}

// Batch is what one write adds: the applications of one source, or one reversal.
type Batch struct {
	apps   []*Application
	events []Event
}

// NewBatch makes the applications of one source: 1 to settlement.MaxApplications lines, each a known target
// kind, a uuid other than the source and a positive amount, no target twice (an invoice and an opening of one id
// are two targets), and exactly one author. Anything else is [ErrInvalid]. It records one [Applied] with the
// items in line order.
func NewBatch(in NewInput) (*Batch, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	appliedOn := fieldcheck.CalendarDate(in.AppliedOn)
	now := in.Now.UTC()
	b := &Batch{apps: make([]*Application, 0, len(in.Lines))}
	items := make([]AppliedItem, 0, len(in.Lines))
	for _, l := range in.Lines {
		id := in.NewID()
		if err := fieldcheck.UUID(ErrInvalid, "id", id.String()); err != nil {
			return nil, err
		}
		b.apps = append(b.apps, &Application{id: id, tenantID: in.TenantID, partyID: in.PartyID, sourceKind: in.SourceKind,
			sourceID: in.SourceID, targetKind: l.TargetKind, targetID: l.TargetID, amount: l.AmountPaise, appliedOn: appliedOn,
			createdAt: now, author: in.Author})
		items = append(items, AppliedItem{ApplicationID: id, TargetKind: l.TargetKind, TargetID: l.TargetID, AmountPaise: l.AmountPaise})
	}
	b.recordEvent(Applied{TenantID: in.TenantID, PartyID: in.PartyID, SourceKind: in.SourceKind, SourceID: in.SourceID, Items: items, At: now})
	return b, nil
}

// check holds the shape of a batch.
func (in NewInput) check() error {
	for _, f := range [...]struct{ name, v string }{
		{"tenant_id", in.TenantID.String()}, {"party_id", in.PartyID}, {"source_id", in.SourceID},
	} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return err
		}
	}
	if !in.SourceKind.IsValid() {
		return fieldcheck.Invalid(ErrInvalid, "source_kind", "invalid", "source_kind %q is not receipt, opening or invoice", in.SourceKind)
	}
	if in.AppliedOn.IsZero() || in.Now.IsZero() || in.NewID == nil {
		return fmt.Errorf("%w: applied_on, now and an id factory are required", ErrInvalid)
	}
	if err := in.Author.Check(ErrInvalid); err != nil {
		return err
	}
	if len(in.Lines) == 0 || len(in.Lines) > settlement.MaxApplications {
		code := "required"
		if len(in.Lines) > 0 {
			code = "too_many"
		}
		return fieldcheck.Invalid(ErrInvalid, "applications", code, "between 1 and %d applications", settlement.MaxApplications)
	}
	type target struct {
		kind TargetKind
		id   string
	}
	seen := make(map[target]bool, len(in.Lines))
	for i, l := range in.Lines {
		if err := l.check(i, in.SourceID); err != nil {
			return err
		}
		key := target{l.TargetKind, l.TargetID}
		if seen[key] {
			return fieldcheck.Invalid(ErrInvalid, fmt.Sprintf("applications[%d].target_id", i), "duplicate", "applications[%d]: %s %s is applied to twice", i, l.TargetKind, l.TargetID)
		}
		seen[key] = true
	}
	return nil
}

// check holds the shape of line i of a batch from sourceID.
func (l Line) check(i int, sourceID string) error {
	pre := fmt.Sprintf("applications[%d]", i)
	if !l.TargetKind.IsValid() {
		return fieldcheck.Invalid(ErrInvalid, pre+".target_kind", "invalid", "%s: target_kind %q is not invoice or opening", pre, l.TargetKind)
	}
	if err := fieldcheck.UUID(ErrInvalid, pre+".target_id", l.TargetID); err != nil {
		return err
	}
	if l.TargetID == sourceID {
		return fieldcheck.Invalid(ErrInvalid, pre+".target_id", "not_allowed", "%s: a source never applies to itself", pre)
	}
	return fieldcheck.Positive(ErrInvalid, pre+".amount_paise", l.AmountPaise)
}

// NewReversal undoes the application of: an entry with the same party, source, target and amount, naming it,
// with the reason (trimmed, 1 to [MaxReasonChars] characters) and author given. Its applied_on is the calendar
// date appliedOn (its wall-clock date: the caller passes the company's business day) and its created_at the instant
// now; both are required. A reversal is [ErrNotReversible]; an application already reversed is
// [ErrAlreadyReversed] (the repository rehydrates ReversedByID and its unique key is the backstop of a race). It
// records [Reversed].
func NewReversal(of *Application, reason string, author Author, appliedOn, now time.Time, id ID) (*Batch, error) {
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
	if appliedOn.IsZero() || now.IsZero() {
		return nil, fmt.Errorf("%w: applied_on and now are required", ErrInvalid)
	}
	r := &Application{id: id, tenantID: of.tenantID, partyID: of.partyID, sourceKind: of.sourceKind, sourceID: of.sourceID,
		targetKind: of.targetKind, targetID: of.targetID, amount: of.amount, reversesID: of.id, reason: reason,
		appliedOn: fieldcheck.CalendarDate(appliedOn), createdAt: now.UTC(), author: author}
	b := &Batch{apps: []*Application{r}}
	b.recordEvent(Reversed{TenantID: r.tenantID, ApplicationID: of.id, ReversalID: r.id, PartyID: r.partyID, SourceKind: r.sourceKind,
		SourceID: r.sourceID, TargetKind: r.targetKind, TargetID: r.targetID, AmountPaise: r.amount, Reason: r.reason, At: r.createdAt})
	return b, nil
}

// NewReversals reverses applications of one company in one batch, each as [NewReversal] would (same reason, author
// and dates; one id from newID per entry), its entries and [Reversed] events in the order given: one write for a
// source undone whole (a receipt cancelled). None, two companies or one application twice is [ErrInvalid]; any
// entry NewReversal refuses refuses the batch.
func NewReversals(of []*Application, reason string, author Author, appliedOn, now time.Time, newID func() ID) (*Batch, error) {
	if len(of) == 0 {
		return nil, fmt.Errorf("%w: nothing to reverse", ErrInvalid)
	}
	out := &Batch{apps: make([]*Application, 0, len(of))}
	seen := make(map[ID]bool, len(of))
	for i, a := range of {
		if a == nil { // checked before of[0] is read: a nil entry is refused, never dereferenced
			return nil, fmt.Errorf("%w: entry %d: nothing to reverse", ErrInvalid, i)
		}
		if a.tenantID != of[0].tenantID {
			return nil, fmt.Errorf("%w: applications of two companies", ErrInvalid)
		}
		if seen[a.id] {
			return nil, fmt.Errorf("%w: %s twice", ErrInvalid, a.id)
		}
		one, err := NewReversal(a, reason, author, appliedOn, now, newID())
		if err != nil {
			return nil, err
		}
		seen[a.id] = true
		out.apps = append(out.apps, one.apps...)
		out.events = append(out.events, one.events...)
	}
	return out, nil
}

// Applications returns the batch's entries in line order. An entry is immutable once made.
func (b *Batch) Applications() []*Application { return append([]*Application(nil), b.apps...) }

// TotalPaise is the sum of the entries' amounts: what the batch takes from (or gives back to) its source.
func (b *Batch) TotalPaise() int64 {
	var sum int64
	for _, a := range b.apps {
		sum += a.amount
	}
	return sum
}

// PullEvents drains the recorded domain events.
func (b *Batch) PullEvents() []Event {
	out := b.events
	b.events = nil
	return out
}

func (b *Batch) recordEvent(e Event) { b.events = append(b.events, e) }

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID          ID
	TenantID    tenant.ID
	PartyID     string
	SourceKind  SourceKind
	SourceID    string
	TargetKind  TargetKind
	TargetID    string
	AmountPaise int64
	ReversesID  ID
	Reason      string
	AppliedOn   time.Time
	CreatedAt   time.Time
	Author      Author
	// ReversedByID is the id of the entry reversing this one, or "" (read from the reversal's row).
	ReversedByID ID
}

// UnmarshalFromDB rehydrates an entry without validating.
func UnmarshalFromDB(s Snapshot) *Application {
	return &Application{id: s.ID, tenantID: s.TenantID, partyID: s.PartyID, sourceKind: s.SourceKind, sourceID: s.SourceID,
		targetKind: s.TargetKind, targetID: s.TargetID, amount: s.AmountPaise, reversesID: s.ReversesID, reason: s.Reason,
		appliedOn: s.AppliedOn, createdAt: s.CreatedAt, author: s.Author, reversedByID: s.ReversedByID}
}

// ID returns the primary key.
func (a *Application) ID() ID { return a.id }

// TenantID returns the owning company.
func (a *Application) TenantID() tenant.ID { return a.tenantID }

// PartyID returns the customer both sides belong to.
func (a *Application) PartyID() string { return a.partyID }

// SourceKind returns what held the credit.
func (a *Application) SourceKind() SourceKind { return a.sourceKind }

// SourceID returns the receipt, opening receivable or invoice that held the credit.
func (a *Application) SourceID() string { return a.sourceID }

// TargetKind returns what owed.
func (a *Application) TargetKind() TargetKind { return a.targetKind }

// TargetID returns the invoice or opening receivable that owed.
func (a *Application) TargetID() string { return a.targetID }

// AmountPaise returns the amount applied (or, for a reversal, given back).
func (a *Application) AmountPaise() int64 { return a.amount }

// ReversesID returns the application this entry reverses, or "" for an application.
func (a *Application) ReversesID() ID { return a.reversesID }

// Reason returns why a reversal was made ("" for an application).
func (a *Application) Reason() string { return a.reason }

// AppliedOn returns the business day of the entry.
func (a *Application) AppliedOn() time.Time { return a.appliedOn }

// CreatedAt returns when the entry was written.
func (a *Application) CreatedAt() time.Time { return a.createdAt }

// Author returns who wrote the entry.
func (a *Application) Author() Author { return a.author }

// ReversedByID returns the entry reversing this one, or "" while it stands.
func (a *Application) ReversedByID() ID { return a.reversedByID }
