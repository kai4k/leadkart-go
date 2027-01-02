package debitnote

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// CreditNote is the supplier's GST credit note answering a debit note. Its amount is the supplier's own figure,
// which may differ from the debit note's.
type CreditNote struct {
	Ref         string
	Date        time.Time
	AmountPaise int64
}

// RecordCreditNote records the supplier's credit note, or corrects the one recorded: the row history keeps what
// was there before.
func (d *DebitNote) RecordCreditNote(c CreditNote, now time.Time) error {
	if d.status == StatusFailed {
		return fmt.Errorf("%w: a failed note takes no supplier credit note", ErrFailed)
	}
	if d.status == StatusCancelled {
		return ErrCancelled
	}
	ref, err := fieldcheck.Text(ErrInvalid, "supplier_credit_ref", c.Ref, 100, false)
	if err != nil {
		return err
	}
	if c.Date.IsZero() {
		return fieldcheck.Invalid(ErrInvalid, "credit_note_date", "required", "the credit note's date is required")
	}
	date := fieldcheck.CalendarDate(c.Date)
	if date.After(company.BusinessDay(now)) {
		return fieldcheck.Invalid(ErrInvalid, "credit_note_date", "in_future", "the credit note's date is ahead of today")
	}
	if err := fieldcheck.Positive(ErrInvalid, "amount_paise", c.AmountPaise); err != nil {
		return err
	}
	next := CreditNote{Ref: ref, Date: date, AmountPaise: c.AmountPaise}
	if d.creditNote == next {
		return nil
	}
	d.creditNote = next
	d.version++
	d.recordEvent(CreditNoteRecorded{NoteID: d.id, TenantID: d.tenantID, SupplierID: d.supplierID, At: now.UTC()})
	return nil
}

// SupplierCreditRef returns the supplier's credit-note number, or "".
func (d *DebitNote) SupplierCreditRef() string { return d.creditNote.Ref }

// SupplierCreditDate returns the supplier's credit-note date, or zero.
func (d *DebitNote) SupplierCreditDate() time.Time { return d.creditNote.Date }

// SupplierCreditPaise returns the amount of the supplier's credit note, or zero.
func (d *DebitNote) SupplierCreditPaise() int64 { return d.creditNote.AmountPaise }

// noteDay is the day a new note is dated: today unless one is given, never ahead of today nor before its bill.
func noteDay(given, billDate, now time.Time) (time.Time, error) {
	today := company.BusinessDay(now)
	if given.IsZero() {
		return today, nil
	}
	day := fieldcheck.CalendarDate(given)
	if day.After(today) {
		return time.Time{}, fieldcheck.Invalid(ErrInvalid, "note_date", "in_future", "the note's date is ahead of today")
	}
	if !billDate.IsZero() && day.Before(fieldcheck.CalendarDate(billDate)) {
		return time.Time{}, fieldcheck.Invalid(ErrInvalid, "note_date", "before_bill_date", "the note is dated before its bill")
	}
	return day, nil
}
