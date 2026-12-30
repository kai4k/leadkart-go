package openingpayable

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// Cancel takes a wrongly imported entry out of the books: nothing is owed or on account any more, and the
// imported values stay as history. Only an entry no money has moved on can be cancelled ([ErrSettled]).
// Cancelling a cancelled entry changes nothing and keeps the first reason.
func (o *OpeningPayable) Cancel(reason string, actor memberid.ID, operatorPersonID string, now time.Time) (bool, error) {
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
	if o.paid != 0 || o.applied != 0 {
		return false, fmt.Errorf("%w: opening payable %s (%d paid, %d used)", ErrSettled, o.id, o.paid, o.applied)
	}
	o.outstanding = 0
	o.cancelledAt, o.cancelReason, o.cancelledBy, o.cancelOperator = now.UTC(), reason, actor, operatorPersonID
	o.touch(now)
	o.recordEvent(Cancelled{PayableID: o.id, TenantID: o.tenantID, SupplierID: o.supplierID, OpenPaise: o.openPaise, Reason: reason, At: o.cancelledAt})
	return true, nil
}

// CancelledAt returns when the entry was cancelled; zero while it stands.
func (o *OpeningPayable) CancelledAt() time.Time { return o.cancelledAt }

// CancelReason returns why it was cancelled.
func (o *OpeningPayable) CancelReason() string { return o.cancelReason }

// CancelledBy returns the member who cancelled it ("" when an operator did).
func (o *OpeningPayable) CancelledBy() memberid.ID { return o.cancelledBy }

// CancelOperatorPersonID returns the LeadKart operator's person who cancelled it ("" when a member did).
func (o *OpeningPayable) CancelOperatorPersonID() string { return o.cancelOperator }
