package consignmentnote

import (
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// A correction changes what a person recorded wrongly, with a reason. It is not a step of the shipment: the
// goods do not move.

// AmendShipment corrects the carrier and docket number of goods that left. It reports whether either changed.
func (cn *ConsignmentNote) AmendShipment(carrierName, docketNumber, reason string) (bool, error) {
	if cn.dispatchedAt == nil {
		return false, fmt.Errorf("%w: only sent goods have a shipment to amend (note is %s)", ErrInvalidTransition, cn.status)
	}
	if err := parcel.ValidateCarrier(carrierName); err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := ValidateDocketNumber(docketNumber); err != nil {
		return false, err
	}
	why, err := correctionReason(reason)
	if err != nil {
		return false, err
	}
	carrier, docket := strings.TrimSpace(carrierName), strings.TrimSpace(docketNumber)
	if carrier == cn.carrierName && docket == cn.docketNumber {
		return false, nil
	}
	cn.carrierName, cn.docketNumber, cn.correctionReason = carrier, docket, why
	return true, nil
}

// CorrectStatus takes back the last status recorded on sent goods: in_transit returns to dispatched; delivered
// and failed return to in_transit, or to dispatched when no transit scan was recorded. from is the status the
// person saw, so a note that moved since is refused. The dispatch itself is not taken back (the stock and the
// invoice left with it).
func (cn *ConsignmentNote) CorrectStatus(from Status, reason string, actor memberid.ID, now time.Time) error {
	if err := cn.checkStatusCorrection(from); err != nil {
		return err
	}
	why, err := correctionReason(reason)
	if err != nil {
		return err
	}
	cn.correctionReason = why
	cn.stepBack(actor, now)
	return nil
}

func (cn *ConsignmentNote) checkStatusCorrection(from Status) error {
	if cn.status != from {
		return fmt.Errorf("%w: the note is %s, not %s", ErrInvalidTransition, cn.status, from)
	}
	switch {
	case cn.dispatchedAt == nil, from != StatusInTransit && from != StatusDelivered && from != StatusFailed:
		return fmt.Errorf("%w: status %s cannot be taken back", ErrInvalidTransition, from)
	}
	return nil
}

func (cn *ConsignmentNote) stepBack(actor memberid.ID, now time.Time) {
	switch cn.status {
	case StatusInTransit:
		cn.inTransitAt = nil
	case StatusDelivered:
		cn.deliveredAt = nil
		cn.recordEvent(DeliveryCorrectedEvent{ConsignmentNoteID: cn.id, TenantID: cn.tenantID, OrderID: cn.orderID, CorrectedBy: actor, CorrectedAt: now})
	case StatusFailed:
		cn.failedAt, cn.failureReason = nil, ""
	}
	cn.status = StatusDispatched
	if cn.inTransitAt != nil {
		cn.status = StatusInTransit
	}
}

func correctionReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return "", fmt.Errorf("%w: reason required", ErrInvalid)
	}
	if err := textlimit.Chars("reason", r, MaxFailureReasonChars); err != nil { // DB CHECK length() <= 1000
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return r, nil
}
