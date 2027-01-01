// Package activity is the rep activity read model: insert-only facts taken from events, and the pure
// fold that turns them into per-member, per-day counts. The same facts in any order, any number of
// times, give the same counts.
package activity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Kind is what a fact records. Stored; never rename a value.
type Kind string

// The kinds. A kind the fold does not read is recorded for later metrics.
const (
	KindCall                  Kind = "call"                    // Ref lead, Detail DetailConnected or empty
	KindStageTouch            Kind = "stage_touch"             // Ref lead
	KindAssigned              Kind = "lead_assigned"           // Member assignee, Ref and Party the lead
	KindRegistered            Kind = "lead_registered"         // Ref and Party the lead, Detail source
	KindConverted             Kind = "lead_converted"          // Ref lead
	KindLost                  Kind = "lead_lost"               // Ref lead
	KindReminder              Kind = "reminder_created"        // Ref reminder, Member assignee, At the due instant
	KindReminderReassigned    Kind = "reminder_reassigned"     // At and Amount the change instant
	KindReminderRescheduled   Kind = "reminder_rescheduled"    // At the new due, Amount the change instant
	KindReminderDone          Kind = "reminder_done"           // Ref reminder
	KindReminderCancelled     Kind = "reminder_cancelled"      // Ref reminder
	KindTaskDone              Kind = "task_done"               // Ref work item
	KindQuotation             Kind = "quotation"               // Ref quotation, Party customer
	KindOrderBooked           Kind = "order_booked"            // Member seller, Ref order, Amount grand total
	KindOrderReopened         Kind = "order_reopened"          // Key of the booking it undoes
	KindOrderCancelled        Kind = "order_cancelled"         // Ref order
	KindOrderPacked           Kind = "order_packed"            // Ref order
	KindOrderDispatched       Kind = "order_dispatched"        // Ref order
	KindInvoice               Kind = "invoice"                 // Ref order, Party customer, Amount taxable
	KindCreditNote            Kind = "credit_note"             // Ref order, Amount taxable
	KindReceipt               Kind = "receipt"                 // Ref order (may be empty), Party customer
	KindReceiptCancelled      Kind = "receipt_cancelled"       // Key the receipt's
	KindChequePaid            Kind = "cheque_paid"             // Ref order
	KindChequeReturned        Kind = "cheque_returned"         // Key the cheque_paid's
	KindAdvanceRefunded       Kind = "advance_refunded"        // Ref order
	KindAdvanceRefundReversed Kind = "advance_refund_reversed" // Key the refund reversal
	KindCreditApplied         Kind = "credit_applied"          // Ref the target
	KindCreditReversed        Kind = "credit_reversed"         // Key the reversal
	KindLeadPurchased         Kind = "lead_purchased"          // Ref purchase, Amount paise, Detail tier
	KindPurchaseAttached      Kind = "purchase_attached"       // Ref purchase, Party lead
)

// DetailTransfer marks a receipt that moves money between orders: it is not a collection.
const DetailTransfer = "transfer"

// DetailConnected marks a call that reached the person.
const DetailConnected = "connected"

// Fact is one thing that happened. (tenant, Kind, Key) is the source record's identity: recording it
// again changes nothing. Empty ids mean "none".
type Fact struct {
	Kind     Kind
	Key      string
	At       time.Time
	MemberID string
	RefID    string
	PartyID  string
	Amount   int64
	Detail   string
}

// ErrInvalidFact is a fact with no kind, source key or time: it could be neither deduplicated nor
// counted on a day.
var ErrInvalidFact = errors.New("activity: invalid fact")

// Validate answers [ErrInvalidFact].
func (f Fact) Validate() error {
	if f.Kind == "" || f.Key == "" || f.At.IsZero() {
		return fmt.Errorf("%w: kind %q key %q", ErrInvalidFact, f.Kind, f.Key)
	}
	return nil
}

// Store keeps the facts.
type Store interface {
	// AddMany inserts the facts; one already stored is left as it is.
	AddMany(ctx context.Context, tenantID tenancy.ID, facts []Fact) error
	// ListByWindow returns the facts in [from, to), and the facts of any date sharing a ref or party id
	// with them that [Tally] looks up: all it needs to count that window.
	ListByWindow(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]Fact, error)
	// GetEarliestAt is the oldest fact's time, zero when there is none.
	GetEarliestAt(ctx context.Context, tenantID tenancy.ID) (time.Time, error)
	// CountOpenOverdue counts each member's follow-ups that are neither done nor cancelled and were due
	// before asOf; a member with none is absent.
	CountOpenOverdue(ctx context.Context, tenantID tenancy.ID, members []string, asOf time.Time) (map[string]int64, error)
}
