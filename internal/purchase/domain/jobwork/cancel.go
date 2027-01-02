package jobwork

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// A challan or a receipt entered wrongly is cancelled, never edited or deleted: it keeps its number, its
// figures, and who cancelled it, when and why. Cancelled entries count in no balance, alert or ITC-04 return.
var (
	// ErrCancelled — the challan is cancelled (409).
	ErrCancelled = errors.New("jobwork: challan is cancelled")
	// ErrHasReceipts — a challan is cancelled only after its receipts are (409).
	ErrHasReceipts = errors.New("jobwork: cancel the challan's receipts first")
	// ErrReceiptNotFound — the challan has no receipt of that number (404).
	ErrReceiptNotFound = errors.New("jobwork: receipt not found")
	// ErrReceiptCancelled — the receipt is already cancelled (409).
	ErrReceiptCancelled = errors.New("jobwork: receipt is already cancelled")
)

// Cancellation is who cancelled a challan, when and why; zero while it stands.
type Cancellation struct {
	At     time.Time
	Reason string
	By     memberid.ID
}

// Cancel cancels a challan nothing has come back on: the material never left.
func (c *Challan) Cancel(reason string, by memberid.ID, now time.Time) error {
	if c.state == StateCancelled {
		return ErrCancelled
	}
	if slices.ContainsFunc(c.receipts, func(r Receipt) bool { return r.CancelledAt == nil }) {
		return ErrHasReceipts
	}
	reason, err := cancelReason(reason, by)
	if err != nil {
		return err
	}
	c.state = StateCancelled
	c.cancellation = Cancellation{At: now.UTC(), Reason: reason, By: by}
	c.version++
	c.updatedAt = now.UTC()
	c.recordEvent(Cancelled{ChallanID: c.id, TenantID: c.tenantID, JobWorkerID: c.jobWorkerID, At: c.updatedAt})
	return nil
}

// CancelReceipt cancels one receipt: its quantities are with the job worker again and the challan reopens.
func (c *Challan) CancelReceipt(receiptNo int, reason string, by memberid.ID, now time.Time) error {
	if receiptNo < 1 || receiptNo > len(c.receipts) {
		return ErrReceiptNotFound
	}
	receipts := slices.Clone(c.receipts)
	r := &receipts[receiptNo-1]
	if r.CancelledAt != nil {
		return ErrReceiptCancelled
	}
	reason, err := cancelReason(reason, by)
	if err != nil {
		return err
	}
	at := now.UTC()
	r.CancelledAt, r.CancelReason, r.CancelledBy = &at, reason, by.String()
	lines := slices.Clone(c.lines)
	for _, l := range r.Lines {
		if l.LineNo < 1 || l.LineNo > len(lines) {
			return fmt.Errorf("%w: receipt %d names a line the challan does not have", ErrInvalid, receiptNo)
		}
		line := &lines[l.LineNo-1]
		line.QtyReturned -= l.QtyReturned
		line.QtyConsumed -= l.QtyConsumed
		line.QtyLost -= l.QtyLost
	}
	c.lines, c.receipts, c.state = lines, receipts, StateOpen
	c.version++
	c.updatedAt = at
	c.recordEvent(ReceiptCancelled{ChallanID: c.id, TenantID: c.tenantID, JobWorkerID: c.jobWorkerID, At: at})
	return nil
}

func cancelReason(reason string, by memberid.ID) (string, error) {
	if err := fieldcheck.UUID(ErrInvalid, "actor", by.String()); err != nil {
		return "", err
	}
	return fieldcheck.Text(ErrInvalid, "reason", reason, 500, false)
}

// Cancellation returns who cancelled the challan, when and why.
func (c *Challan) Cancellation() Cancellation { return c.cancellation }
