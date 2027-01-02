// Package debitnote owns the [DebitNote] aggregate (DN-0001): what the company sends back or
// claims from a supplier. Reasons: expired and damaged (goods go back, taken from quarantine through
// Inventory's return_to_maker), short (the supplier billed more than it sent) and rate_difference
// (billed above the agreed rate); the last two have no stock lines.
//
// A debit note is a commercial document. It lowers the outstanding amount of the bill it names. The
// ITC reversal follows the supplier's own GST credit note, whose number is recorded on this note
// when the supplier sends it ([DebitNote.RecordCreditNote]).
package debitnote

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// Errors of the aggregate.
var (
	// ErrInvalid is the sentinel for constructor and mutator invariant violations (422).
	ErrInvalid = errors.New("debitnote: invalid")
	// ErrNotPending — the note is no longer waiting for Inventory's answer (409 not_pending): it was issued, or
	// failed, and either is final.
	ErrNotPending = errors.New("debitnote: the note is not pending")
	// ErrFailed — a failed note takes no supplier credit note (409 debit_note_failed).
	ErrFailed = errors.New("debitnote: the note failed")
)

// MaxLines bounds a document.
const MaxLines = 100

// ID is the debit note primary key (UUIDv7).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Reason is why the note is issued.
type Reason string

// The closed set of reasons; they match the CHECK of purchase.debit_notes.reason.
const (
	ReasonExpired        Reason = "expired"
	ReasonDamaged        Reason = "damaged"
	ReasonShort          Reason = "short"
	ReasonRateDifference Reason = "rate_difference"
)

// IsValid reports whether r is in the closed set.
func (r Reason) IsValid() bool {
	return r == ReasonExpired || r == ReasonDamaged || r == ReasonShort || r == ReasonRateDifference
}

// ReturnsGoods reports whether the reason sends stock back to the maker.
func (r Reason) ReturnsGoods() bool { return r == ReasonExpired || r == ReasonDamaged }

// Line is one debited item. Everything but the quantity (and, for a rate difference, the rate) is
// stamped by the handler: a goods line from the receipt line its batch came in on, a short or
// rate-difference line from the bill line it names. The tax heads are worked out by the handler with
// common/gsttax between the supplier's and the company's state (none for a supplier without a GSTIN).
type Line struct {
	LineNo      int    `json:"line_no"`
	ProductID   string `json:"product_id,omitempty"`
	BatchID     string `json:"batch_id,omitempty"`
	GRNID       string `json:"grn_id,omitempty"`
	GRNLineNo   int    `json:"grn_line_no,omitempty"`
	BillLineNo  int    `json:"bill_line_no,omitempty"`
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	GSTRateBps  int    `json:"gst_rate_bps"`
	Qty         int64  `json:"qty"`
	RatePaise   int64  `json:"rate_paise"`
	// TaxablePaise is the line's value before GST: its share of the billed line's exact value, which the
	// unit rate times the quantity only approximates.
	TaxablePaise int64 `json:"taxable_paise"`
	CGSTPaise    int64 `json:"cgst_paise"`
	SGSTPaise    int64 `json:"sgst_paise"`
	IGSTPaise    int64 `json:"igst_paise"`
	// ITCIneligible: the bill the units were drawn from claimed no input credit, so the note reverses none.
	ITCIneligible bool `json:"itc_ineligible,omitempty"`
}

// Taxable is the amount before GST.
func (l Line) Taxable() int64 { return l.TaxablePaise }

// Tax is the GST of the line, all heads.
func (l Line) Tax() int64 { return l.CGSTPaise + l.SGSTPaise + l.IGSTPaise }

// Total is the amount with GST.
func (l Line) Total() int64 { return l.Taxable() + l.Tax() }

// LineInput is the stamped line the handler passes in.
type LineInput = Line

// ErrCreditNoteRecorded — the supplier's credit note is already recorded with another number (409).
var ErrCreditNoteRecorded = errors.New("debitnote: the supplier's credit note is already recorded")

// NewInput is the constructor input.
type NewInput struct {
	ID         ID
	TenantID   tenancy.ID
	NumberSeq  int64
	Actor      memberid.ID
	SupplierID string
	// BillID is the bill whose outstanding amount the note lowers; empty for none.
	BillID string
	Reason Reason
	Lines  []LineInput
	// RoundOffPaise is the bill's invoice round-off the note carries, when it debits the bill's last units.
	RoundOffPaise int64
	// OverBillPaise is what the named bill no longer owes of the note's amount: it becomes credit.
	OverBillPaise int64
	Parties       company.Parties
	Now           time.Time
}

// DebitNote is the aggregate root.
type DebitNote struct {
	parties           company.Parties
	id                ID
	tenantID          tenancy.ID
	numberSeq         int64
	supplierID        string
	billID            string
	reason            Reason
	supplierCreditRef string
	status            Status
	failure           Failure
	failedAt          time.Time
	// requestedAt is when the request to Inventory was last sent: the issue, or a resend.
	requestedAt time.Time
	lines       []Line
	// unapplied is the credit of an issued note not yet applied to the supplier's bills: that of a note which
	// names no bill, or of the part its bill no longer owed.
	unapplied    int64
	cancellation Cancellation
	overBill     int64
	roundOff     int64 // the bill's invoice round-off, on the note that debits its last units
	version      int64
	createdAt    time.Time
	createdBy    memberid.ID
	events       []Event
}

// Status is where the note stands in the debit-note return saga (design X4E §4).
type Status string

// The closed set of statuses; they match the CHECK of purchase.debit_notes.status. A goods return is pending
// until Inventory sends the units back, then issued (cancellable, see [DebitNote.Cancel]) or failed (final: it keeps its number and its
// reason, and the bill's outstanding is restored). A short or rate-difference note is issued at once.
const (
	StatusPending   Status = "pending"
	StatusIssued    Status = "issued"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// FailureCode is why Inventory refused a return: its closed list of reasons.
type FailureCode string

// The reasons a pending note fails with (Inventory's codes, design X4E §4).
const (
	// FailureAbandoned: a member gave up waiting before Inventory decided.
	FailureAbandoned      FailureCode = "abandoned"
	FailureBatchNotFound  FailureCode = "batch_not_found"
	FailureNotQuarantined FailureCode = "not_quarantined"
)

// IsValid reports whether c is in the closed list.
func (c FailureCode) IsValid() bool {
	return c == FailureBatchNotFound || c == FailureNotQuarantined || c == FailureAbandoned
}

// ParseFailureCode answers the code a wire reason names, or ErrInvalid for one outside the list.
func ParseFailureCode(s string) (FailureCode, error) {
	c := FailureCode(s)
	if !c.IsValid() {
		return "", fmt.Errorf("%w: failure reason %q is unknown", ErrInvalid, s)
	}
	return c, nil
}

// Failure is why a note failed: the code and the batch Inventory refused.
type Failure struct {
	Code    FailureCode
	BatchID string
}

// checkAmounts bounds a line's value and tax: a stated value is within a unit's rounding of quantity times rate at most.
func checkAmounts(pre string, l LineInput) error {
	if l.TaxablePaise < 0 || l.TaxablePaise > l.Qty*(l.RatePaise+1) {
		return fmt.Errorf("%w: %s: taxable value out of range", ErrInvalid, pre)
	}
	if !commercepolicy.IsGSTSlab(l.GSTRateBps) {
		return fmt.Errorf("%w: %s: gst_rate_bps must be a GST slab %v", ErrInvalid, pre, commercepolicy.GSTSlabsBps())
	}
	if l.CGSTPaise < 0 || l.SGSTPaise < 0 || l.IGSTPaise < 0 || (l.CGSTPaise+l.SGSTPaise+l.IGSTPaise)*10000 > l.TaxablePaise*commercepolicy.MaxGSTRateBps+10000 {
		return fmt.Errorf("%w: %s: tax heads out of range", ErrInvalid, pre)
	}
	return nil
}

func buildLines(reason Reason, in []LineInput) ([]Line, error) {
	if len(in) == 0 || len(in) > MaxLines {
		return nil, fmt.Errorf("%w: between 1 and %d lines are required", ErrInvalid, MaxLines)
	}
	out := make([]Line, 0, len(in))
	for i, l := range in {
		pre := fmt.Sprintf("lines[%d]", i)
		if err := validate.Qty(ErrInvalid, pre+".qty", l.Qty, 1); err != nil {
			return nil, err
		}
		if err := validate.Rate(ErrInvalid, pre+".rate_paise", l.RatePaise); err != nil {
			return nil, err
		}
		if l.RatePaise == 0 && !reason.ReturnsGoods() { // goods nobody billed go back at no money
			return nil, fmt.Errorf("%w: %s: a line debits a positive rate", ErrInvalid, pre)
		}
		if l.TaxablePaise == 0 { // an unstated value is quantity times rate
			l.TaxablePaise = l.Qty * l.RatePaise
		}
		if err := checkAmounts(pre, l); err != nil {
			return nil, err
		}
		desc, err := fieldcheck.Text(ErrInvalid, pre+".description", l.Description, 200, reason != ReasonRateDifference && reason != ReasonShort)
		if err != nil {
			return nil, err
		}
		if reason.ReturnsGoods() {
			if err := fieldcheck.UUID(ErrInvalid, pre+".product_id", l.ProductID); err != nil {
				return nil, err
			}
			if err := fieldcheck.UUID(ErrInvalid, pre+".batch_id", l.BatchID); err != nil {
				return nil, err
			}
		} else if l.BatchID != "" {
			return nil, fmt.Errorf("%w: %s: a %s note has no stock lines", ErrInvalid, pre, reason)
		}
		out = append(out, Line{LineNo: i + 1, ProductID: l.ProductID, BatchID: l.BatchID, GRNID: l.GRNID, GRNLineNo: l.GRNLineNo,
			BillLineNo: l.BillLineNo, Description: desc, HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: l.Qty, RatePaise: l.RatePaise, TaxablePaise: l.TaxablePaise,
			CGSTPaise: l.CGSTPaise, SGSTPaise: l.SGSTPaise, IGSTPaise: l.IGSTPaise, ITCIneligible: l.ITCIneligible})
	}
	return out, nil
}

// checkRoundOff bounds the carried round-off: only units of a named bill carry one, and the note still
// takes something off it.
func (d *DebitNote) checkRoundOff() error {
	if d.roundOff == 0 {
		return nil
	}
	if d.billID == "" || d.reason == ReasonRateDifference || d.roundOff < -validate.MaxRoundOffPaise || d.roundOff > validate.MaxRoundOffPaise || d.Amount() <= 0 {
		return fmt.Errorf("%w: round_off_paise %d", ErrInvalid, d.roundOff)
	}
	return nil
}

// New constructs a debit note.
func New(in NewInput) (*DebitNote, error) {
	if err := fieldcheck.UUID(ErrInvalid, "id", in.ID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "tenant_id", in.TenantID.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", in.Actor.String()); err != nil {
		return nil, err
	}
	if err := fieldcheck.UUID(ErrInvalid, "supplier_id", in.SupplierID); err != nil {
		return nil, err
	}
	if in.BillID != "" {
		if err := fieldcheck.UUID(ErrInvalid, "bill_id", in.BillID); err != nil {
			return nil, err
		}
	}
	if in.NumberSeq <= 0 || !in.Reason.IsValid() {
		return nil, fmt.Errorf("%w: number_seq and a known reason are required", ErrInvalid)
	}
	lines, err := buildLines(in.Reason, in.Lines)
	if err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	d := &DebitNote{parties: in.Parties, id: in.ID, tenantID: in.TenantID, numberSeq: in.NumberSeq, supplierID: in.SupplierID, billID: in.BillID,
		reason: in.Reason, status: StatusIssued, lines: lines, roundOff: in.RoundOffPaise, overBill: in.OverBillPaise, createdAt: now, createdBy: in.Actor, requestedAt: now}
	if err := d.checkRoundOff(); err != nil {
		return nil, err
	}
	if d.overBill < 0 || d.overBill > d.Amount() || (d.overBill > 0 && d.billID == "") {
		return nil, fmt.Errorf("%w: over_bill_paise %d", ErrInvalid, d.overBill)
	}
	if in.Reason.ReturnsGoods() {
		d.status = StatusPending
		d.recordEvent(d.recorded(now))
		return d, nil
	}
	d.unapplied = d.creditOnIssue()
	d.recordEvent(Issued{NoteID: d.id, TenantID: d.tenantID, SupplierID: d.supplierID, At: now})
	return d, nil
}

// recorded is the request to Inventory: the units to send back, summed per batch, in batch id order (the order
// Inventory locks them in).
func (d *DebitNote) recorded(at time.Time) Recorded {
	perBatch := map[string]int64{}
	for _, l := range d.lines {
		perBatch[l.BatchID] += l.Qty
	}
	returns := make([]Return, 0, len(perBatch))
	for id, q := range perBatch {
		returns = append(returns, Return{BatchID: id, Quantity: q})
	}
	slices.SortFunc(returns, func(a, b Return) int { return strings.Compare(a.BatchID, b.BatchID) })
	return Recorded{NoteID: d.id, TenantID: d.tenantID, NumberSeq: d.numberSeq, SupplierID: d.supplierID, Returns: returns,
		RecordedBy: d.createdBy, At: at}
}

// Issue settles a pending note as issued: Inventory sent the goods back. A note that names no bill holds its
// amount as credit to apply from then on ([DebitNote.UnappliedPaise]). A note that is not pending is
// [ErrNotPending].
func (d *DebitNote) Issue(now time.Time) error {
	if d.status != StatusPending {
		return fmt.Errorf("%w: it is %s", ErrNotPending, d.status)
	}
	d.status = StatusIssued
	d.unapplied = d.creditOnIssue()
	d.version++
	d.recordEvent(Issued{NoteID: d.id, TenantID: d.tenantID, SupplierID: d.supplierID, At: now.UTC()})
	return nil
}

// creditOnIssue is the credit a note holds once issued: its amount when it names no bill, else what the bill
// it names did not owe (the bill was lowered by the rest already).
func (d *DebitNote) creditOnIssue() int64 {
	if d.billID != "" {
		return d.overBill
	}
	return d.Amount()
}

// UseCredit applies amount of the credit of an issued note to the supplier's bills. A note
// that is not issued or whose bill took all of it holds none ([creditapplication.ErrSourceNotCredit]); more than it holds is
// [creditapplication.ErrExceedsCredit]; a non-positive amount is [ErrInvalid]. It records no event: the
// credit application is the fact (ADR 0083; the reasoning is payment.Payment.UseCredit's).
func (d *DebitNote) UseCredit(amount int64, _ time.Time) error {
	if err := checkUse(d, amount); err != nil {
		return err
	}
	d.unapplied -= amount
	d.version++
	return nil
}

// checkUse is the refusal of [DebitNote.UseCredit], or nil: a pure guard, the same shape as the payment's.
func checkUse(d *DebitNote, amount int64) error {
	switch {
	case d.status != StatusIssued || d.creditOnIssue() == 0:
		return fmt.Errorf("%w: debit note %s is %s with bill %q", creditapplication.ErrSourceNotCredit, d.id, d.status, d.billID)
	case amount <= 0:
		return fmt.Errorf("%w: amount must be > 0", ErrInvalid)
	case amount > d.unapplied:
		return fmt.Errorf("%w: %d unapplied, %d asked", creditapplication.ErrExceedsCredit, d.unapplied, amount)
	}
	return nil
}

// RestoreCredit gives the note back amount of its credit when an application of it is reversed. Only an issued
// note holds credit, and never more than it held when issued ([ErrInvalid]). It records no event: the
// reversal is the fact (ADR 0083).
func (d *DebitNote) RestoreCredit(amount int64, _ time.Time) error {
	if d.status != StatusIssued || amount <= 0 || d.unapplied+amount > d.creditOnIssue() {
		return fmt.Errorf("%w: %d given back to %d unapplied of %d", ErrInvalid, amount, d.unapplied, d.creditOnIssue())
	}
	d.unapplied += amount
	d.version++
	return nil
}

// Fail settles a pending note as failed: Inventory refused and nothing was sent back. The note is final and
// keeps its number and the reason. A note that is not pending is [ErrNotPending]; a code outside the closed
// list is [ErrInvalid].
func (d *DebitNote) Fail(f Failure, now time.Time) error {
	if d.status != StatusPending {
		return fmt.Errorf("%w: it is %s", ErrNotPending, d.status)
	}
	if !f.Code.IsValid() {
		return fmt.Errorf("%w: failure reason %q is unknown", ErrInvalid, f.Code)
	}
	d.status, d.failure, d.failedAt = StatusFailed, f, now.UTC()
	d.version++
	d.recordEvent(Failed{NoteID: d.id, TenantID: d.tenantID, NumberSeq: d.numberSeq, Failure: f, RequestedBy: d.createdBy, At: d.failedAt})
	return nil
}

// Resend asks Inventory again, with the same request: only while the note is pending ([ErrNotPending]
// otherwise). Inventory answers a request it already decided from its ledger, so nothing acts twice.
func (d *DebitNote) Resend(now time.Time) error {
	if d.status != StatusPending {
		return fmt.Errorf("%w: it is %s", ErrNotPending, d.status)
	}
	d.requestedAt = now.UTC()
	d.version++
	d.recordEvent(d.recorded(d.requestedAt))
	return nil
}

// Abandon asks Inventory to refuse the request of a pending note ([ErrNotPending] otherwise). The note stays
// pending until Inventory answers: refused as abandoned, or as it had already decided.
func (d *DebitNote) Abandon(by memberid.ID, now time.Time) error {
	if d.status != StatusPending {
		return fmt.Errorf("%w: it is %s", ErrNotPending, d.status)
	}
	d.version++
	d.recordEvent(Abandoned{NoteID: d.id, TenantID: d.tenantID, RequestedBy: by, At: now.UTC()})
	return nil
}

// RecordCreditNote notes the supplier's GST credit-note number against this debit note.
func (d *DebitNote) RecordCreditNote(ref string, now time.Time) error {
	if d.status == StatusFailed {
		return fmt.Errorf("%w: a failed note takes no supplier credit note", ErrFailed)
	}
	if d.status == StatusCancelled {
		return ErrCancelled
	}
	r, err := fieldcheck.Text(ErrInvalid, "supplier_credit_ref", ref, 100, false)
	if err != nil {
		return err
	}
	// one credit note answers one debit note: an earlier number is never overwritten silently
	if d.supplierCreditRef != "" && d.supplierCreditRef != r {
		return fmt.Errorf("%w: %s", ErrCreditNoteRecorded, d.supplierCreditRef)
	}
	if d.supplierCreditRef == r {
		return nil
	}
	d.supplierCreditRef = r
	d.version++
	d.recordEvent(CreditNoteRecorded{NoteID: d.id, TenantID: d.tenantID, SupplierID: d.supplierID, At: now.UTC()})
	return nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                ID
	TenantID          tenancy.ID
	NumberSeq         int64
	SupplierID        string
	BillID            string
	Reason            Reason
	SupplierCreditRef string
	Status            Status
	Failure           Failure
	FailedAt          time.Time
	RequestedAt       time.Time
	Lines             []Line
	UnappliedPaise    int64
	RoundOffPaise     int64
	OverBillPaise     int64
	Version           int64
	CreatedAt         time.Time
	CreatedBy         memberid.ID
	Parties           company.Parties
	Cancellation      Cancellation
}

// UnmarshalFromDB rehydrates without validating or emitting events.
func UnmarshalFromDB(s Snapshot) *DebitNote {
	return &DebitNote{parties: s.Parties, id: s.ID, tenantID: s.TenantID, numberSeq: s.NumberSeq, supplierID: s.SupplierID, billID: s.BillID,
		reason: s.Reason, supplierCreditRef: s.SupplierCreditRef, status: s.Status, failure: s.Failure, failedAt: s.FailedAt, requestedAt: s.RequestedAt, lines: s.Lines, roundOff: s.RoundOffPaise, unapplied: s.UnappliedPaise, overBill: s.OverBillPaise, version: s.Version, createdAt: s.CreatedAt, createdBy: s.CreatedBy, cancellation: s.Cancellation}
}

// Parties are the company and supplier the note was issued with.
func (d *DebitNote) Parties() company.Parties { return d.parties }

// Version is the optimistic-concurrency token.
func (d *DebitNote) Version() int64 { return d.version }

// Taxable is the value of the note before GST.
func (d *DebitNote) Taxable() int64 {
	var t int64
	for _, l := range d.lines {
		t += l.Taxable()
	}
	return t
}

// Heads is the GST of the note by head: CGST, SGST, IGST.
func (d *DebitNote) Heads() (cgst, sgst, igst int64) {
	for _, l := range d.lines {
		cgst, sgst, igst = cgst+l.CGSTPaise, sgst+l.SGSTPaise, igst+l.IGSTPaise
	}
	return cgst, sgst, igst
}

// ID returns the primary key.
func (d *DebitNote) ID() ID { return d.id }

// TenantID returns the owning company.
func (d *DebitNote) TenantID() tenancy.ID { return d.tenantID }

// NumberSeq is the sequence value of the display number (DN-0001).
func (d *DebitNote) NumberSeq() int64 { return d.numberSeq }

// SupplierID returns the supplier debited.
func (d *DebitNote) SupplierID() string { return d.supplierID }

// BillID returns the bill the note lowers, or "".
func (d *DebitNote) BillID() string { return d.billID }

// Reason returns why the note was issued.
func (d *DebitNote) Reason() Reason { return d.reason }

// Status returns where the note stands: pending, issued or failed.
func (d *DebitNote) Status() Status { return d.status }

// Failure returns why the note failed; the zero Failure unless it did.
func (d *DebitNote) Failure() Failure { return d.failure }

// FailedAt returns when the note failed; the zero time unless it did.
func (d *DebitNote) FailedAt() time.Time { return d.failedAt }

// RequestedAt returns when the request to Inventory was last sent.
func (d *DebitNote) RequestedAt() time.Time { return d.requestedAt }

// SupplierCreditRef returns the supplier's credit-note number, or "".
func (d *DebitNote) SupplierCreditRef() string { return d.supplierCreditRef }

// Lines returns a copy of the lines.
func (d *DebitNote) Lines() []Line { return append([]Line(nil), d.lines...) }

// UnappliedPaise is the credit an issued note still holds to apply to the supplier's bills.
func (d *DebitNote) UnappliedPaise() int64 { return d.unapplied }

// OverBillPaise is what the named bill no longer owed of the amount; 0 for a note that names none.
func (d *DebitNote) OverBillPaise() int64 { return d.overBill }

// RoundOff is the share of the bill's invoice round-off the note carries (signed; 0 for all but the note that
// debits the last units of its bill).
func (d *DebitNote) RoundOff() int64 { return d.roundOff }

// Amount is what the note debits: the value of the note with GST, and its round-off.
func (d *DebitNote) Amount() int64 {
	t := d.roundOff
	for _, l := range d.lines {
		t += l.Total()
	}
	return t
}

// CreatedAt returns the creation instant.
func (d *DebitNote) CreatedAt() time.Time { return d.createdAt }

// CreatedBy returns the member that issued the note.
func (d *DebitNote) CreatedBy() memberid.ID { return d.createdBy }

// PullEvents drains the recorded domain events.
func (d *DebitNote) PullEvents() []Event {
	out := d.events
	d.events = nil
	return out
}

func (d *DebitNote) recordEvent(e Event) { d.events = append(d.events, e) }
