package debitnote

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// An issued note entered wrongly is cancelled, never edited or deleted: it keeps its number and its lines, and
// the books show it in its own period with a dated reversal in the period it was cancelled.
var (
	// ErrNotIssued — only an issued note is cancelled; a pending one is abandoned (409).
	ErrNotIssued = errors.New("debitnote: the note is not issued")
	// ErrCancelled — the note is cancelled (409).
	ErrCancelled = errors.New("debitnote: the note is cancelled")
	// ErrCreditApplied — credit of the note is applied to a bill: that application is reversed first (409).
	ErrCreditApplied = errors.New("debitnote: its credit is applied to a bill")
)

// Cancellation is who cancelled a note, when and why; zero while it stands.
type Cancellation struct {
	At     time.Time
	Reason string
	By     memberid.ID
}

// Cancel cancels an issued note none of whose credit is applied. The goods of a return come back into
// quarantine; the caller restores what the note took off its bill.
func (d *DebitNote) Cancel(reason string, by memberid.ID, now time.Time) error {
	switch {
	case d.status == StatusCancelled:
		return ErrCancelled
	case d.status != StatusIssued:
		return fmt.Errorf("%w: it is %s", ErrNotIssued, d.status)
	case d.unapplied != d.creditOnIssue():
		return ErrCreditApplied
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", by.String()); err != nil {
		return err
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, 500, false)
	if err != nil {
		return err
	}
	at := now.UTC()
	d.status, d.unapplied = StatusCancelled, 0
	d.cancellation = Cancellation{At: at, Reason: reason, By: by}
	d.version++
	var returns []Return
	if d.reason.ReturnsGoods() {
		returns = d.recorded(at).Returns
	}
	d.recordEvent(Cancelled{NoteID: d.id, TenantID: d.tenantID, NumberSeq: d.numberSeq, SupplierID: d.supplierID, Returns: returns,
		CancelledBy: by, At: at})
	return nil
}

// Cancellation returns who cancelled the note, when and why.
func (d *DebitNote) Cancellation() Cancellation { return d.cancellation }
