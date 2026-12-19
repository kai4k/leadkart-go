package bill

import (
	"errors"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// A bill nothing settled can be cancelled: it owes nothing from then on, takes no payment and no debit,
// and the receipts it billed take their quantities back (by event). Nothing is deleted: a cancelled bill
// keeps its number and lines, and the supplier's invoice number is free to be entered again.

// Status is whether the bill stands.
type Status string

// The two states; they match the CHECK of purchase.bills.status.
const (
	StatusLive      Status = "live"
	StatusCancelled Status = "cancelled"
)

// MaxCancelReasonChars bounds the reason a member gives for cancelling.
const MaxCancelReasonChars = 500

// Refusals of the cancellation.
var (
	// ErrHasSettlements — a payment or a debit note stands against the bill; undo it first (409).
	ErrHasSettlements = errors.New("bill: payments or debit notes are set against it")
	// ErrAlreadyCancelled — the bill is cancelled (409).
	ErrAlreadyCancelled = errors.New("bill: already cancelled")
	// ErrCancelled — a cancelled bill takes nothing and changes no more (409).
	ErrCancelled = errors.New("bill: cancelled")
)

// Cancellation is who cancelled the bill, when and why; the zero value of a live bill.
type Cancellation struct {
	Reason string
	By     membership.ID
	At     time.Time
}

// ReleasedQty is the quantity a bill had taken of one receipt line.
type ReleasedQty struct {
	LineNo int
	Qty    int64
}

// ReceiptRelease is what one receipt takes back from a cancelled bill.
type ReceiptRelease struct {
	ReceiptID string
	Lines     []ReleasedQty
}

// Cancel cancels a bill nothing has settled.
func (b *Bill) Cancel(reason string, by membership.ID, now time.Time) error {
	if b.status == StatusCancelled {
		return ErrAlreadyCancelled
	}
	if b.paid > 0 || b.debited > 0 {
		return ErrHasSettlements
	}
	text, err := fieldcheck.Text(ErrInvalid, "reason", reason, MaxCancelReasonChars, false)
	if err != nil {
		return err
	}
	if err := fieldcheck.UUID(ErrInvalid, "actor", by.String()); err != nil {
		return err
	}
	b.status = StatusCancelled
	b.outstanding = 0
	b.touch(now)
	b.cancellation = Cancellation{Reason: text, By: by, At: b.updatedAt}
	b.recordEvent(Cancelled{BillID: b.id, TenantID: b.tenantID, SupplierID: b.supplierID, NumberSeq: b.numberSeq, InvoiceNo: b.invoiceNo,
		Reason: text, By: by, At: b.updatedAt, Receipts: b.ReceiptReleases()})
	return nil
}

// ReceiptReleases groups the lines by the receipt they billed, in the order the receipts first appear.
func (b *Bill) ReceiptReleases() []ReceiptRelease {
	var out []ReceiptRelease
	for _, l := range b.lines {
		i := slices.IndexFunc(out, func(r ReceiptRelease) bool { return r.ReceiptID == l.GRNID })
		if i < 0 {
			i, out = len(out), append(out, ReceiptRelease{ReceiptID: l.GRNID})
		}
		out[i].Lines = append(out[i].Lines, ReleasedQty{LineNo: l.GRNLineNo, Qty: l.Qty})
	}
	return out
}

// Status returns whether the bill stands.
func (b *Bill) Status() Status { return b.status }

// Cancellation returns who cancelled the bill, when and why.
func (b *Bill) Cancellation() Cancellation { return b.cancellation }
