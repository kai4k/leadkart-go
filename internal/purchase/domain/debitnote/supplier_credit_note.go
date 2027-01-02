package debitnote

import (
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// CreditNote is the supplier's GST credit note answering a debit note. Its amount is the supplier's own figure,
// which may differ from the debit note's. Its date and its tax by rate are what reverse the input tax credit
// (GSTR-2B), not the debit note's.
type CreditNote struct {
	Ref         string
	Date        time.Time
	AmountPaise int64
	Tax         []CreditNoteTax
}

// CreditNoteTax is the supplier credit note's value and tax at one rate. ITCIneligible is set by the note, not
// by the caller.
type CreditNoteTax struct {
	GSTRateBps    int   `json:"gst_rate_bps"`
	TaxablePaise  int64 `json:"taxable_paise"`
	CGSTPaise     int64 `json:"cgst_paise"`
	SGSTPaise     int64 `json:"sgst_paise"`
	IGSTPaise     int64 `json:"igst_paise"`
	ITCIneligible bool  `json:"itc_ineligible"`
}

// roundOffPaise is how far a credit note's total may stand from its rows, and its tax above its rate.
const roundOffPaise = 100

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
	tax, err := d.creditNoteTax(c.Tax, c.AmountPaise)
	if err != nil {
		return err
	}
	next := CreditNote{Ref: ref, Date: date, AmountPaise: c.AmountPaise, Tax: tax}
	was := d.creditNote
	if was.Ref == next.Ref && was.Date.Equal(next.Date) && was.AmountPaise == next.AmountPaise && slices.Equal(was.Tax, next.Tax) {
		return nil
	}
	d.creditNote = next
	d.version++
	d.recordEvent(CreditNoteRecorded{NoteID: d.id, TenantID: d.tenantID, SupplierID: d.supplierID, At: now.UTC()})
	return nil
}

// creditNoteTax checks the credit note's rows against its total and the note's rates (goods keep the rate they
// were billed at), then parts each rate's ineligible share, by taxable value, from the rest.
func (d *DebitNote) creditNoteTax(rows []CreditNoteTax, total int64) ([]CreditNoteTax, error) {
	refuse := func(code, msg string) ([]CreditNoteTax, error) {
		return nil, fieldcheck.Invalid(ErrInvalid, "tax", code, "%s", msg)
	}
	var out []CreditNoteTax
	var sum int64
	seen := map[int]bool{}
	for _, r := range rows {
		var all, blocked int64
		var lines, blockedLines int
		for _, l := range d.lines {
			if l.GSTRateBps != r.GSTRateBps {
				continue
			}
			lines, all = lines+1, all+l.TaxablePaise
			if l.ITCIneligible {
				blockedLines, blocked = blockedLines+1, blocked+l.TaxablePaise
			}
		}
		tax := r.CGSTPaise + r.SGSTPaise + r.IGSTPaise
		switch {
		case lines == 0:
			return refuse("not_on_note", "the credit note has a GST rate the debit note does not")
		case seen[r.GSTRateBps]:
			return refuse("duplicate", "a GST rate is given twice")
		case min(r.TaxablePaise, r.CGSTPaise, r.SGSTPaise, r.IGSTPaise) < 0:
			return refuse("invalid", "an amount is negative")
		case r.IGSTPaise > 0 && r.CGSTPaise+r.SGSTPaise > 0:
			return refuse("invalid", "a rate has IGST or CGST and SGST, not both")
		case tax > r.TaxablePaise*int64(r.GSTRateBps)/10_000+roundOffPaise:
			return refuse("above_rate", "the tax is more than the rate allows")
		}
		seen[r.GSTRateBps] = true
		sum += r.TaxablePaise + tax
		if all == 0 { // only free goods at this rate
			all, blocked = int64(lines), int64(blockedLines)
		}
		share := func(v int64) int64 { return (v*blocked + all/2) / all }
		no := CreditNoteTax{GSTRateBps: r.GSTRateBps, TaxablePaise: share(r.TaxablePaise), CGSTPaise: share(r.CGSTPaise),
			SGSTPaise: share(r.SGSTPaise), IGSTPaise: share(r.IGSTPaise), ITCIneligible: true}
		yes := CreditNoteTax{GSTRateBps: r.GSTRateBps, TaxablePaise: r.TaxablePaise - no.TaxablePaise, CGSTPaise: r.CGSTPaise - no.CGSTPaise,
			SGSTPaise: r.SGSTPaise - no.SGSTPaise, IGSTPaise: r.IGSTPaise - no.IGSTPaise}
		for _, part := range []CreditNoteTax{yes, no} {
			if part.TaxablePaise+part.CGSTPaise+part.SGSTPaise+part.IGSTPaise > 0 {
				out = append(out, part)
			}
		}
	}
	if len(out) == 0 {
		return refuse("required", "the credit note's tax by rate is required")
	}
	if max(sum-total, total-sum) > roundOffPaise {
		return refuse("total_mismatch", "the rows do not add up to the credit note's total")
	}
	return out, nil
}

// SupplierCreditTax returns the supplier credit note's value and tax by rate, eligible and ineligible apart.
func (d *DebitNote) SupplierCreditTax() []CreditNoteTax { return slices.Clone(d.creditNote.Tax) }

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
