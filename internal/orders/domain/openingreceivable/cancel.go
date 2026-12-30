package openingreceivable

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// MaxReasonChars bounds why an entry was cancelled (the CHECK of orders.opening_receivables.cancel_reason).
const MaxReasonChars = 500

// Refusals of a cancel, and of a change to a cancelled entry.
var (
	// ErrSettled: customer credit or a credit note has moved on the entry.
	ErrSettled = errors.New("openingreceivable: money has moved on this entry")
	// ErrCancelled: the entry was cancelled; it is history.
	ErrCancelled = errors.New("openingreceivable: the entry is cancelled")
)

// Cancelled is recorded when a wrongly imported entry is taken out of the books.
type Cancelled struct {
	ReceivableID ID
	TenantID     tenancy.ID
	LeadID       string
	OpenPaise    int64
	Reason       string
	At           time.Time
}

// Cancel takes a wrongly imported entry out of the books: nothing is owed or on account any more, and the
// imported values stay as history. movedPaise is what credit applications and credit notes have moved on
// it (read under the customer's money lock); any makes it [ErrSettled]. Cancelling a cancelled entry
// changes nothing and keeps the first reason.
func (o *OpeningReceivable) Cancel(reason string, actor memberid.ID, operatorPersonID string, now time.Time, movedPaise int64) (bool, error) {
	if !o.cancelledAt.IsZero() {
		return false, nil
	}
	reason, err := fieldcheck.Text(ErrInvalid, "reason", reason, MaxReasonChars, false)
	if err != nil {
		return false, err
	}
	if err := checkAuthor(actor, operatorPersonID); err != nil {
		return false, err
	}
	if movedPaise != 0 {
		return false, fmt.Errorf("%w: opening receivable %s (%d moved)", ErrSettled, o.id, movedPaise)
	}
	o.cancelledAt, o.cancelReason, o.cancelledBy, o.cancelOperator = now.UTC(), reason, actor, operatorPersonID
	o.cancellation = &Cancelled{ReceivableID: o.id, TenantID: o.tenantID, LeadID: o.customerLeadID, OpenPaise: o.openPaise, Reason: reason, At: o.cancelledAt}
	return true, nil
}

// PullCancellation returns the recorded cancel, once.
func (o *OpeningReceivable) PullCancellation() (Cancelled, bool) {
	c := o.cancellation
	o.cancellation = nil
	if c == nil {
		return Cancelled{}, false
	}
	return *c, true
}

// CancelledAt returns when the entry was cancelled; zero while it stands.
func (o *OpeningReceivable) CancelledAt() time.Time { return o.cancelledAt }

// CancelReason returns why it was cancelled.
func (o *OpeningReceivable) CancelReason() string { return o.cancelReason }

// CancelledBy returns the member who cancelled it ("" when an operator did).
func (o *OpeningReceivable) CancelledBy() memberid.ID { return o.cancelledBy }

// CancelOperatorPersonID returns the LeadKart operator's person who cancelled it ("" when a member did).
func (o *OpeningReceivable) CancelOperatorPersonID() string { return o.cancelOperator }
