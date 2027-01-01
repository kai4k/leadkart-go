package consignmentnote

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// EwayThresholdPaise is the value limit: goods over ₹50,000 need an e-way bill to move (CGST rule 138).
const EwayThresholdPaise = 5_000_000

const maxTransporterNameChars = 120

// The e-way refusals, all 409.
var (
	// ErrEwayBillRequired: the company blocks a dispatch over the threshold that has no e-way bill.
	ErrEwayBillRequired = errors.New("consignmentnote: an e-way bill is required before dispatch")
	// ErrInvoicePending: the company blocks, and the order's invoice (the value the rule reads) has not arrived yet.
	ErrInvoicePending = errors.New("consignmentnote: the invoice is not issued yet")
	// ErrNoteClosed: an e-way bill cannot be recorded on a delivered, failed or withdrawn note.
	ErrNoteClosed = errors.New("consignmentnote: the note is closed")
)

var (
	ewayNumberShape    = regexp.MustCompile(`^[0-9]{12}$`)
	vehicleNumberShape = regexp.MustCompile(`^[A-Z0-9]{4,15}$`)
	transporterIDShape = regexp.MustCompile(`^[0-9A-Z]{15}$`)
)

// EwayBill is the bill generated on the government portal, as recorded on the note. Date and ValidUntil are calendar
// days; the vehicle and the transporter are optional.
type EwayBill struct {
	Number          string
	Date            time.Time
	ValidUntil      time.Time
	VehicleNumber   string
	TransporterID   string
	TransporterName string
	RecordedAt      time.Time
	RecordedBy      memberid.ID
}

// normalized trims the fields, drops the spaces of the codes and refuses what the columns would.
func (b EwayBill) normalized() (EwayBill, error) {
	code := func(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), "")) }
	b.Number, b.VehicleNumber, b.TransporterID = code(b.Number), code(b.VehicleNumber), code(b.TransporterID)
	b.TransporterName = strings.TrimSpace(b.TransporterName)
	bad := func(what string) (EwayBill, error) { return EwayBill{}, fmt.Errorf("%w: %s", ErrInvalid, what) }
	switch {
	case !ewayNumberShape.MatchString(b.Number):
		return bad("the e-way bill number is 12 digits")
	case b.Date.IsZero() || b.ValidUntil.IsZero():
		return bad("the e-way bill's date and validity are required")
	case b.ValidUntil.Before(b.Date):
		return bad("the e-way bill cannot be valid until a day before its date")
	case b.VehicleNumber != "" && !vehicleNumberShape.MatchString(b.VehicleNumber):
		return bad("the vehicle number is 4 to 15 letters and digits")
	case b.TransporterID != "" && !transporterIDShape.MatchString(b.TransporterID):
		return bad("the transporter id is 15 letters and digits")
	case utf8.RuneCountInString(b.TransporterName) > maxTransporterNameChars:
		return bad("the transporter name is at most 120 characters")
	}
	return b, nil
}

// RecordEwayBill records or replaces the note's e-way bill. A bill dated after the business day at now, or no longer
// valid on it, is refused.
func (cn *ConsignmentNote) RecordEwayBill(b EwayBill, by memberid.ID, now time.Time) error {
	switch cn.status {
	case StatusDelivered, StatusFailed, StatusWithdrawn:
		return ErrNoteClosed
	}
	if err := validateUUID("actor", by.String()); err != nil {
		return err
	}
	b, err := b.normalized()
	if err != nil {
		return err
	}
	today := expiry.BusinessDay(now, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
	switch {
	case b.Date.After(today):
		return fmt.Errorf("%w: the e-way bill is dated in the future", ErrInvalid)
	case b.ValidUntil.Before(today):
		return fmt.Errorf("%w: the e-way bill has expired", ErrInvalid)
	}
	b.RecordedAt, b.RecordedBy = now, by
	cn.ewayBill = &b
	return nil
}

// InvoiceNumber is the order's invoice; empty until it is issued.
func (cn *ConsignmentNote) InvoiceNumber() string { return cn.invoiceNumber }

// EwayValuePaise is the invoice's value of goods for the e-way rule.
func (cn *ConsignmentNote) EwayValuePaise() int64 { return cn.ewayValuePaise }

// EwayBill is the recorded bill; nil when none.
func (cn *ConsignmentNote) EwayBill() *EwayBill {
	if cn.ewayBill == nil {
		return nil
	}
	b := *cn.ewayBill
	return &b
}

// EwayNeeded reports goods over the threshold with no bill recorded.
func (cn *ConsignmentNote) EwayNeeded() bool {
	return cn.ewayBill == nil && cn.ewayValuePaise > EwayThresholdPaise
}

// CheckEway refuses a new dispatch attempt under a blocking company: an over-threshold note without a bill, and a
// note whose value is not known yet. A warning company is never refused; its screens read EwayNeeded.
func (cn *ConsignmentNote) CheckEway(block bool) error {
	switch {
	case !block || cn.ewayBill != nil:
		return nil
	case cn.invoiceNumber == "":
		return ErrInvoicePending
	case cn.EwayNeeded():
		return ErrEwayBillRequired
	}
	return nil
}

// InvoiceRepository keeps the value of each order's invoice (dispatch.order_invoices) and copies it onto the order's
// note. Called under the order's note lock, in the transaction on ctx (required).
type InvoiceRepository interface {
	// Add keeps the first value recorded for the order.
	Add(ctx context.Context, tenantID tenancy.ID, orderID OrderID, invoiceNumber string, ewayValuePaise int64) error
}
