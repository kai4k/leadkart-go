package cheque

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Event is the sealed marker every cheque domain event satisfies.
type Event interface{ isChequeEvent() }

// base is what every event carries.
type base struct {
	ChequeID       ID
	TenantID       tenancy.ID
	CustomerLeadID string
	At             time.Time
}

func (base) isChequeEvent() {}

// RecordedEvent fires when a cheque is logged.
type RecordedEvent struct {
	base
	AmountPaise int64
	PostDated   bool
}

// AllocatedEvent fires when the orders a cheque pays change.
type AllocatedEvent struct {
	base
	Allocations []Allocation
}

// DepositedEvent fires when a cheque is put to the bank (also on a re-presentation).
type DepositedEvent struct {
	base
	Presentation int
}

// ClearedEvent fires when a deposited cheque becomes money.
type ClearedEvent struct {
	base
	AmountPaise int64
}

// BouncedEvent fires when the bank returns a cheque. S138Eligible starts the legal clock.
// Presentation is the presentation that came back: with the cheque id it names this return's legal
// follow-ups, so a second bounce of the same cheque gets its own.
type BouncedEvent struct {
	base
	Presentation   int
	Reason         ReturnReason
	S138Eligible   bool
	AmountPaise    int64
	MemoReceivedOn time.Time
	// By recorded the return memo; AfterClearance is true when the cheque had cleared first.
	By             memberid.ID
	AfterClearance bool
}

// RepresentedEvent fires when a bounced cheque goes back into hand to be presented again. Presentation is
// the new presentation; BouncedPresentation is the one that came back (its legal follow-ups end here).
type RepresentedEvent struct {
	base
	Presentation        int
	BouncedPresentation int
	By                  memberid.ID
}

// ReturnedToDrawerEvent fires when an in-hand cheque is handed back.
type ReturnedToDrawerEvent struct {
	base
	Reason string
}

// NoticeSentEvent fires when the Section 138 demand notice is recorded.
type NoticeSentEvent struct {
	base
	Presentation int
	SentOn       time.Time
	ServedOn     *time.Time
	// By recorded the notice.
	By memberid.ID
}

// ComplaintFiledEvent fires when the Section 138 complaint of the bounce of Presentation is filed.
type ComplaintFiledEvent struct {
	base
	Presentation int
	FiledOn      time.Time
	By           memberid.ID
}

// SettledEvent fires when the drawer paid after the bounce of Presentation: its legal clock stops.
type SettledEvent struct {
	base
	Presentation int
	SettledOn    time.Time
	By           memberid.ID
}

// PullEvents drains and returns the recorded domain events.
func (c *Cheque) PullEvents() []Event {
	out := c.events
	c.events = nil
	return out
}

func (c *Cheque) stamp(at time.Time) base {
	return base{ChequeID: c.id, TenantID: c.tenantID, CustomerLeadID: c.customerLeadID, At: at}
}

// Accessors the integration mapping reads (the embedded base is unexported).

// Cheque is the cheque the event is about.
func (b base) Cheque() ID { return b.ChequeID }

// Tenant is the owning company.
func (b base) Tenant() tenancy.ID { return b.TenantID }

// Customer is the lead the cheque came from.
func (b base) Customer() string { return b.CustomerLeadID }

// OccurredAt is the day it happened.
func (b base) OccurredAt() time.Time { return b.At }

func (c *Cheque) recordEvent(e Event) { c.events = append(c.events, e) }

// DepositUndoneEvent fires when a deposit recorded by mistake is taken back.
type DepositUndoneEvent struct{ base }

// ClearanceUndoneEvent fires when a clearance recorded by mistake is taken back.
type ClearanceUndoneEvent struct{ base }

// SettlementUndoneEvent fires when a settlement recorded by mistake is taken back: the bounce of Return is
// open again.
type SettlementUndoneEvent struct {
	base
	Return Return
	By     memberid.ID
}
