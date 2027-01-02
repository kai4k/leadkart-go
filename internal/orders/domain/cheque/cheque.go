// Package cheque owns the [Cheque] aggregate: an instrument with a life before it is money
// (design cheque-deposits-design.md, approach B). It is kept beside orders.payments: a payment
// row is written only when the cheque CLEARS, one per allocation, so "received" stays real money.
//
// States: in_hand -> deposited -> cleared | bounced; bounced -> in_hand (re-presented) | settled (the
// drawer paid after the bounce); in_hand -> returned (handed back to the drawer). Nothing is deleted.
//
// Rules: a cheque is valid for three months from its date (RBI, 2012), so it cannot be deposited
// or re-presented after that (ErrStale) and cannot be deposited before its date (ErrNotDue).
// Its allocations (the orders it pays) sum to at most its amount. A bounce stores facts only;
// the Section 138 NI Act clock is DERIVED from them by [ClockOf], never stored.
package cheque

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrInvalid is the sentinel for a refused value or rule. Map to HTTP 422.
var ErrInvalid = errors.New("cheque: invalid")

// ErrNotFound is the answer for no cheque with that id in the caller's tenant and scope. Map to HTTP 404.
var ErrNotFound = errors.New("cheque: not found")

// ErrDuplicate is returned when an active cheque of the same bank already carries the number. Map to 409.
var ErrDuplicate = errors.New("cheque: duplicate number for that bank")

// ErrStale is returned for a cheque more than three months past its date (RBI). Map to 422.
var ErrStale = errors.New("cheque: stale, more than three months after its date")

// ErrNotDue is returned for a cheque whose date has not arrived. Map to 422.
var ErrNotDue = errors.New("cheque: not due, its date has not arrived")

// ErrInvalidTransition is returned when a step is not allowed from the cheque's state. Map to 409.
var ErrInvalidTransition = errors.New("cheque: invalid state transition")

// ErrAllocationExceeds is returned when the allocations add up to more than the cheque. Map to 422.
var ErrAllocationExceeds = errors.New("cheque: allocations exceed the cheque amount")

// ID is a UUIDv7.
type ID string

// String returns the UUID text.
func (id ID) String() string { return string(id) }

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// State is the cheque's place in its life.
type State string

// The closed set.
const (
	StateInHand    State = "in_hand"
	StateDeposited State = "deposited"
	StateCleared   State = "cleared"
	StateBounced   State = "bounced"
	StateReturned  State = "returned"
	// StateSettled is a bounced cheque whose drawer paid after the bounce: the legal clock stopped and
	// the cheque is no longer open.
	StateSettled State = "settled"
)

// IsValid reports whether s is a known state.
func (s State) IsValid() bool {
	switch s {
	case StateInHand, StateDeposited, StateCleared, StateBounced, StateReturned, StateSettled:
		return true
	}
	return false
}

// ReturnReason is why the bank returned a cheque.
type ReturnReason string

// The closed list. Technical returns are not Section 138 eligible.
const (
	ReasonInsufficientFunds  ReturnReason = "insufficient_funds"
	ReasonExceedsArrangement ReturnReason = "exceeds_arrangement"
	ReasonPaymentStopped     ReturnReason = "payment_stopped"
	ReasonAccountClosed      ReturnReason = "account_closed"
	ReasonSignatureMismatch  ReturnReason = "signature_mismatch"
	ReasonTechnical          ReturnReason = "technical"
)

// IsValid reports whether r is on the closed list.
func (r ReturnReason) IsValid() bool {
	switch r {
	case ReasonInsufficientFunds, ReasonExceedsArrangement, ReasonPaymentStopped,
		ReasonAccountClosed, ReasonSignatureMismatch, ReasonTechnical:
		return true
	}
	return false
}

// S138Eligible reports whether a return for this reason can found a Section 138 complaint.
func (r ReturnReason) S138Eligible() bool { return r.IsValid() && r != ReasonTechnical }

// Allocation is the part of a cheque that pays one order (a token or the balance; the kind is derived
// at clearance from the order's state).
type Allocation struct {
	OrderID     string
	AmountPaise int64
	// By is the member who allocated this line (kept while the line is unchanged).
	By memberid.ID
}

// Return is one bounce of a cheque. Facts only; see [ClockOf] for the derived deadlines.
type Return struct {
	Presentation        int
	Reason              ReturnReason
	S138Eligible        bool
	MemoReceivedOn      time.Time
	BankChargePaise     int64
	CustomerChargePaise int64
	// ChargedOrderID is the order whose receivable owes CustomerChargePaise, fixed when the bounce is
	// recorded (a later change of the allocations never moves or drops it); "" when there is no charge.
	ChargedOrderID   string
	NoticeSentOn     *time.Time
	NoticeServedOn   *time.Time
	SettledOn        *time.Time
	ComplaintFiledOn *time.Time
	RecordedAt       time.Time
	// RecordedBy is the member who recorded the return memo.
	RecordedBy memberid.ID
}

var (
	numberRE = regexp.MustCompile(`^[0-9]{6}$`)
	ifscRE   = regexp.MustCompile(`^[A-Z]{4}0[A-Z0-9]{6}$`)
	micrRE   = regexp.MustCompile(`^[0-9]{9}$`)
)

// Cheque is the aggregate root.
type Cheque struct {
	id             ID
	tenantID       tenancy.ID
	customerLeadID string
	number         string
	draweeBank     string
	draweeIFSC     string
	draweeMICR     string
	drawerName     string
	amountPaise    int64
	chequeDate     time.Time
	receivedOn     time.Time
	state          State
	presentations  int
	depositedOn    *time.Time
	clearedOn      *time.Time
	bouncedOn      *time.Time
	returnedOn     *time.Time
	returnedReason string
	notes          string
	allocations    []Allocation
	returns        []Return
	corrections    []Correction
	createdBy      memberid.ID
	recordedAt     time.Time
	events         []Event
}

// NewInput carries the fields of [New]. Dates are calendar dates (midnight UTC).
type NewInput struct {
	ID             ID
	TenantID       tenancy.ID
	CustomerLeadID string
	Number         string
	DraweeBank     string
	DraweeIFSC     string
	DraweeMICR     string
	DrawerName     string
	AmountPaise    int64
	ChequeDate     time.Time
	ReceivedOn     time.Time
	Notes          string
	Allocations    []Allocation
	CreatedBy      memberid.ID
	Now            time.Time
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// New records a cheque as in hand.
func New(in NewInput) (*Cheque, error) {
	switch {
	case in.ID.IsZero() || in.TenantID == "" || in.CustomerLeadID == "" || in.CreatedBy == "":
		return nil, invalid("id, tenant, customer and recorder are required")
	case !numberRE.MatchString(in.Number):
		return nil, invalid("cheque number must be 6 digits")
	case strings.TrimSpace(in.DraweeBank) == "" || len([]rune(in.DraweeBank)) > 100:
		return nil, invalid("drawee bank is required (at most 100 characters)")
	case in.DraweeIFSC != "" && !ifscRE.MatchString(in.DraweeIFSC):
		return nil, invalid("IFSC must look like HDFC0001234")
	case in.DraweeMICR != "" && !micrRE.MatchString(in.DraweeMICR):
		return nil, invalid("MICR must be 9 digits")
	case strings.TrimSpace(in.DrawerName) == "" || len([]rune(in.DrawerName)) > 150:
		return nil, invalid("drawer name is required (at most 150 characters)")
	case in.AmountPaise <= 0:
		return nil, invalid("amount must be positive")
	case in.ChequeDate.IsZero() || in.ReceivedOn.IsZero():
		return nil, invalid("cheque date and received date are required")
	case len([]rune(in.Notes)) > 500:
		return nil, invalid("notes are at most 500 characters")
	}
	if in.ReceivedOn.After(in.ChequeDate.AddDate(0, 3, 0)) {
		return nil, ErrStale // received after it already went stale: nothing can be deposited
	}
	c := &Cheque{
		id: in.ID, tenantID: in.TenantID, customerLeadID: in.CustomerLeadID, number: in.Number,
		draweeBank: strings.TrimSpace(in.DraweeBank), draweeIFSC: in.DraweeIFSC, draweeMICR: in.DraweeMICR,
		drawerName: strings.TrimSpace(in.DrawerName), amountPaise: in.AmountPaise, chequeDate: in.ChequeDate,
		receivedOn: in.ReceivedOn, state: StateInHand, presentations: 1, notes: strings.TrimSpace(in.Notes),
		createdBy: in.CreatedBy, recordedAt: in.Now,
	}
	if err := c.Allocate(in.Allocations, in.CreatedBy); err != nil {
		return nil, err
	}
	c.events = nil // the recorded event below says it all
	c.recordEvent(RecordedEvent{base: c.stamp(in.Now), AmountPaise: c.amountPaise, PostDated: c.IsPostDated()})
	return c, nil
}

// DraweeKey is the bank name as the duplicate guard compares it (case and spacing folded).
func (c *Cheque) DraweeKey() string { return DraweeKey(c.draweeBank) }

// DraweeKey folds a bank name for the unique (bank, number) guard.
func DraweeKey(bank string) string { return strings.ToLower(strings.Join(strings.Fields(bank), " ")) }

// IsPostDated reports whether the cheque was dated after the day it was received.
func (c *Cheque) IsPostDated() bool { return c.chequeDate.After(c.receivedOn) }

// StaleOn is the last day the cheque can be presented: three months from its date.
func (c *Cheque) StaleOn() time.Time { return staleOn(c.chequeDate) }

func staleOn(chequeDate time.Time) time.Time { return chequeDate.AddDate(0, 3, 0) }

// FreshFrom is the earliest cheque date still presentable on day today: a cheque dated before it is
// stale. The register's "to deposit" lists and counters keep cheque_date >= FreshFrom(today), so the
// SQL never re-implements the month arithmetic (Go's AddDate normalises 31 Jan + 3 months to 1 May,
// Postgres clamps it to 30 Apr).
func FreshFrom(today time.Time) time.Time {
	d := today.AddDate(0, -3, 0)
	for staleOn(d).Before(today) {
		d = d.AddDate(0, 0, 1)
	}
	for prev := d.AddDate(0, 0, -1); !staleOn(prev).Before(today); prev = d.AddDate(0, 0, -1) {
		d = prev
	}
	return d
}

// ErrClearedLineFixed is returned when an allocation change would lower, raise or remove a line of a
// cheque that already cleared: that line's payment is written. Map to 422.
var ErrClearedLineFixed = errors.New("cheque: a cleared cheque's allocated lines are fixed; only its unallocated rest can go to other orders")

// Allocate replaces the orders this cheque pays, as member by. Any line may change until the cheque
// clears. After clearance only the UNALLOCATED REST can be allocated: every existing line must stay as
// it is ([ErrClearedLineFixed]) and new lines name other orders; the caller writes the payment of each
// new line at once ([Cheque.AddedLines]). A handed-back or settled cheque's allocations are fixed. The sum
// may not exceed the amount (the rest is unallocated and can be allocated later).
func (c *Cheque) Allocate(allocs []Allocation, by memberid.ID) error {
	if c.state == StateReturned || c.state == StateSettled {
		return fmt.Errorf("%w: a %s cheque's allocations are fixed", ErrInvalidTransition, c.state)
	}
	held := make(map[string]Allocation, len(c.allocations))
	for _, a := range c.allocations {
		held[a.OrderID] = a
	}
	var sum int64
	seen := map[string]bool{}
	out := make([]Allocation, 0, len(allocs))
	for _, a := range allocs {
		if a.OrderID == "" || a.AmountPaise <= 0 {
			return invalid("each allocation needs an order and a positive amount")
		}
		if seen[a.OrderID] {
			return invalid("an order appears twice in the allocations")
		}
		seen[a.OrderID] = true
		sum += a.AmountPaise
		a.By = by
		if old, ok := held[a.OrderID]; ok && old.AmountPaise == a.AmountPaise {
			a.By = old.By // an unchanged line keeps who allocated it
		} else if ok && c.state == StateCleared {
			return ErrClearedLineFixed
		}
		out = append(out, a)
	}
	if c.state == StateCleared {
		for order := range held {
			if !seen[order] {
				return ErrClearedLineFixed
			}
		}
	}
	if sum > c.amountPaise {
		return ErrAllocationExceeds
	}
	c.allocations = out
	c.recordEvent(AllocatedEvent{base: c.stamp(c.recordedAt), Allocations: c.Allocations()})
	return nil
}

// AddedLines is the lines of the cheque that were not among before (by order): after an allocation of
// a cleared cheque's rest, the lines whose payments are still to be written.
func (c *Cheque) AddedLines(before []Allocation) []Allocation {
	var out []Allocation
	for _, a := range c.allocations {
		if !slices.ContainsFunc(before, func(b Allocation) bool { return b.OrderID == a.OrderID }) {
			out = append(out, a)
		}
	}
	return out
}

func (c *Cheque) requireState(want State, to string) error {
	if c.state != want {
		return fmt.Errorf("%w: cannot %s a %s cheque", ErrInvalidTransition, to, c.state)
	}
	return nil
}

// presentable checks the date rules for putting the cheque to the bank on day today.
func (c *Cheque) presentable(today time.Time) error {
	if today.Before(c.chequeDate) {
		return ErrNotDue
	}
	if today.After(c.StaleOn()) {
		return ErrStale
	}
	return nil
}

// notBefore refuses a step dated before the fact it follows (a deposit before the cheque arrived, a
// notice before the return memo): the Section 138 clocks run from these dates.
func notBefore(on time.Time, after *time.Time, what string) error {
	if after != nil && on.Before(*after) {
		return invalid("%s", what)
	}
	return nil
}

// Deposit puts an in-hand cheque to the bank on day on (the business date).
func (c *Cheque) Deposit(on time.Time) error {
	if err := c.requireState(StateInHand, "deposit"); err != nil {
		return err
	}
	if err := notBefore(on, &c.receivedOn, "deposited before it was received"); err != nil {
		return err
	}
	if err := c.presentable(on); err != nil {
		return err
	}
	c.state, c.depositedOn = StateDeposited, &on
	c.recordEvent(DepositedEvent{base: c.stamp(on), Presentation: c.presentations})
	return nil
}

// Clear marks a deposited cheque as money. The caller writes one payment per allocation.
func (c *Cheque) Clear(on time.Time) error {
	if err := c.requireState(StateDeposited, "clear"); err != nil {
		return err
	}
	if err := notBefore(on, c.depositedOn, "cleared before it was deposited"); err != nil {
		return err
	}
	c.state, c.clearedOn = StateCleared, &on
	c.recordEvent(ClearedEvent{base: c.stamp(on), AmountPaise: c.amountPaise})
	return nil
}

// BounceInput is what the bank's return memo says.
type BounceInput struct {
	On                  time.Time
	Reason              ReturnReason
	MemoReceivedOn      time.Time
	BankChargePaise     int64
	CustomerChargePaise int64
	// ChargedOrderID is the order that owes the customer charge: one of the cheque's allocated orders, or
	// (a cheque that pays no order) any order of the customer the caller checked. Required when
	// CustomerChargePaise > 0 ([ErrChargeNeedsOrder]); ignored when there is no charge.
	ChargedOrderID string
	Now            time.Time
	// By is the member who recorded the return memo (Tasks gives the follow-up to them).
	By memberid.ID
}

// ErrChargeNeedsOrder is returned for a customer bounce charge with no order to owe it on. Map to 422.
var ErrChargeNeedsOrder = errors.New("cheque: a customer bounce charge needs an order to be owed on")

// Bounce records the bank's return of a deposited cheque, or of a CLEARED one whose return memo came
// late (a bounce after clearance: the caller then reverses the payments the clearance wrote, see
// [Cheque.WasCleared] on the event).
func (c *Cheque) Bounce(in BounceInput) error {
	afterClearance := c.state == StateCleared
	if !afterClearance {
		if err := c.requireState(StateDeposited, "bounce"); err != nil {
			return err
		}
	}
	switch {
	case !in.Reason.IsValid():
		return invalid("return reason is not on the list")
	case in.MemoReceivedOn.IsZero():
		return invalid("the return memo date is required")
	case in.BankChargePaise < 0 || in.CustomerChargePaise < 0:
		return invalid("charges cannot be negative")
	}
	for _, rule := range []struct {
		on    time.Time
		after *time.Time
		what  string
	}{
		{in.On, c.depositedOn, "bounced before it was deposited"},
		{in.MemoReceivedOn, c.depositedOn, "the return memo is dated before the deposit"},
		{in.On, c.clearedOnIf(afterClearance), "returned after clearance before the day it cleared"},
	} {
		if err := notBefore(rule.on, rule.after, rule.what); err != nil {
			return err
		}
	}
	charged, err := chargedOrderOf(c.allocations, in)
	if err != nil {
		return err
	}
	c.state, c.bouncedOn = StateBounced, &in.On
	c.returns = append(c.returns, Return{
		Presentation: c.presentations, Reason: in.Reason, S138Eligible: in.Reason.S138Eligible(),
		MemoReceivedOn: in.MemoReceivedOn, BankChargePaise: in.BankChargePaise,
		CustomerChargePaise: in.CustomerChargePaise, ChargedOrderID: charged, RecordedAt: in.Now, RecordedBy: in.By,
	})
	c.recordEvent(BouncedEvent{
		base: c.stamp(in.On), Presentation: c.presentations, Reason: in.Reason, S138Eligible: in.Reason.S138Eligible(), AmountPaise: c.amountPaise,
		MemoReceivedOn: in.MemoReceivedOn, By: in.By, AfterClearance: afterClearance,
	})
	return nil
}

// chargedOrderOf is the order the customer charge is fixed on: none without a charge; with one, the
// order named, which must be one of the allocated orders when the cheque pays any.
func chargedOrderOf(allocs []Allocation, in BounceInput) (string, error) {
	switch {
	case in.CustomerChargePaise == 0:
		return "", nil
	case in.ChargedOrderID == "":
		return "", ErrChargeNeedsOrder
	case len(allocs) > 0 && !slices.ContainsFunc(allocs, func(a Allocation) bool { return a.OrderID == in.ChargedOrderID }):
		return "", invalid("the bounce charge goes on one of the orders the cheque pays")
	}
	return in.ChargedOrderID, nil
}

func (c *Cheque) clearedOnIf(cleared bool) *time.Time {
	if !cleared {
		return nil
	}
	return c.clearedOn
}

// Represent takes a bounced cheque back into hand to present it again (if it is not stale).
func (c *Cheque) Represent(today time.Time, by memberid.ID) error {
	if err := c.requireState(StateBounced, "re-present"); err != nil {
		return err
	}
	if err := notBefore(today, c.bouncedOn, "re-presented before the bounce"); err != nil {
		return err
	}
	if today.After(c.StaleOn()) {
		return ErrStale
	}
	c.state, c.presentations, c.bouncedOn = StateInHand, c.presentations+1, nil
	c.recordEvent(RepresentedEvent{base: c.stamp(today), Presentation: c.presentations, BouncedPresentation: c.presentations - 1, By: by})
	return nil
}

// ReturnToDrawer hands an in-hand cheque back with a reason. The (bank, number) is free again.
func (c *Cheque) ReturnToDrawer(on time.Time, reason string) error {
	if err := c.requireState(StateInHand, "hand back"); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > 300 {
		return invalid("a reason is required (at most 300 characters)")
	}
	if err := notBefore(on, &c.receivedOn, "handed back before it was received"); err != nil {
		return err
	}
	c.state, c.returnedOn, c.returnedReason = StateReturned, &on, reason
	c.recordEvent(ReturnedToDrawerEvent{base: c.stamp(on), Reason: reason})
	return nil
}

func (c *Cheque) openReturn(action string) (*Return, error) {
	if c.state != StateBounced || len(c.returns) == 0 {
		return nil, fmt.Errorf("%w: cannot %s a cheque that is %s", ErrInvalidTransition, action, c.state)
	}
	return &c.returns[len(c.returns)-1], nil
}

// SendNotice records the day the Section 138 demand notice was sent, and optionally the day it
// was served on the drawer (the 15 days run from service).
func (c *Cheque) SendNotice(sentOn time.Time, servedOn *time.Time, by memberid.ID) error {
	r, err := c.openReturn("send a notice for")
	if err != nil {
		return err
	}
	if !r.S138Eligible {
		return invalid("a %s return is not eligible for a Section 138 notice", r.Reason)
	}
	if servedOn != nil && servedOn.Before(sentOn) {
		return invalid("the notice cannot be served before it was sent")
	}
	if err := notBefore(sentOn, &r.MemoReceivedOn, "the notice cannot be sent before the return memo"); err != nil {
		return err
	}
	r.NoticeSentOn, r.NoticeServedOn = &sentOn, servedOn
	c.recordEvent(NoticeSentEvent{base: c.stamp(sentOn), Presentation: r.Presentation, SentOn: sentOn, ServedOn: servedOn, By: by})
	return nil
}

// FileComplaint records the day the Section 138 complaint was filed (s.142): the legal clock stops at
// "complaint filed" instead of lapsing. It needs a served notice and cannot be filed before the complaint
// window opens (the day after the drawer's 15 days); a late filing (condonation of delay) is recorded.
func (c *Cheque) FileComplaint(on time.Time, by memberid.ID) error {
	r, err := c.openReturn("record a complaint for")
	if err != nil {
		return err
	}
	switch {
	case !r.S138Eligible:
		return invalid("a %s return is not eligible for a Section 138 complaint", r.Reason)
	case r.NoticeServedOn == nil:
		return invalid("a complaint follows a served demand notice: record the service date first")
	}
	opens := r.NoticeServedOn.AddDate(0, 0, 16)
	if on.Before(opens) {
		return invalid("the complaint window opens on %s", opens.Format(time.DateOnly))
	}
	r.ComplaintFiledOn = &on
	c.recordEvent(ComplaintFiledEvent{base: c.stamp(on), Presentation: r.Presentation, FiledOn: on, By: by})
	return nil
}

// Settle records that the drawer paid after the bounce: the legal clock stops and the cheque leaves
// the open bounces (bounced to settled, a terminal state).
func (c *Cheque) Settle(on time.Time, by memberid.ID) error {
	r, err := c.openReturn("settle")
	if err != nil {
		return err
	}
	if err := notBefore(on, c.bouncedOn, "settled before the bounce"); err != nil {
		return err
	}
	r.SettledOn, c.state = &on, StateSettled
	c.recordEvent(SettledEvent{base: c.stamp(on), Presentation: r.Presentation, SettledOn: on, By: by})
	return nil
}

// Getters.

// ID returns the identity.
func (c *Cheque) ID() ID { return c.id }

// TenantID returns the owning tenant.
func (c *Cheque) TenantID() tenancy.ID { return c.tenantID }

// CustomerLeadID is the customer the cheque came from.
func (c *Cheque) CustomerLeadID() string { return c.customerLeadID }

// Number is the 6-digit cheque number.
func (c *Cheque) Number() string { return c.number }

// DraweeBank is the bank the cheque is drawn on.
func (c *Cheque) DraweeBank() string { return c.draweeBank }

// DraweeIFSC is the optional IFSC.
func (c *Cheque) DraweeIFSC() string { return c.draweeIFSC }

// DraweeMICR is the optional MICR.
func (c *Cheque) DraweeMICR() string { return c.draweeMICR }

// DrawerName is the person or firm that signed it.
func (c *Cheque) DrawerName() string { return c.drawerName }

// AmountPaise is the face value.
func (c *Cheque) AmountPaise() int64 { return c.amountPaise }

// ChequeDate is the date written on it.
func (c *Cheque) ChequeDate() time.Time { return c.chequeDate }

// ReceivedOn is the day it reached the company.
func (c *Cheque) ReceivedOn() time.Time { return c.receivedOn }

// State is where it is in its life.
func (c *Cheque) State() State { return c.state }

// Presentations counts how many times it has been put to the bank (1 for the first).
func (c *Cheque) Presentations() int { return c.presentations }

// DepositedOn is the day it was last deposited, or nil.
func (c *Cheque) DepositedOn() *time.Time { return c.depositedOn }

// ClearedOn is the day it cleared, or nil.
func (c *Cheque) ClearedOn() *time.Time { return c.clearedOn }

// BouncedOn is the day of the current bounce, or nil.
func (c *Cheque) BouncedOn() *time.Time { return c.bouncedOn }

// ReturnedOn is the day it was handed back, or nil.
func (c *Cheque) ReturnedOn() *time.Time { return c.returnedOn }

// ReturnedReason is why it was handed back.
func (c *Cheque) ReturnedReason() string { return c.returnedReason }

// Notes is the free-form note.
func (c *Cheque) Notes() string { return c.notes }

// CreatedBy is the membership that recorded it.
func (c *Cheque) CreatedBy() memberid.ID { return c.createdBy }

// RecordedAt is when it was recorded.
func (c *Cheque) RecordedAt() time.Time { return c.recordedAt }

// Allocations returns a copy of the allocations.
func (c *Cheque) Allocations() []Allocation { return append([]Allocation(nil), c.allocations...) }

// Returns returns a copy of the bounces, oldest first.
func (c *Cheque) Returns() []Return { return append([]Return(nil), c.returns...) }

// UnallocatedPaise is the part of the cheque that pays no order yet.
func (c *Cheque) UnallocatedPaise() int64 {
	rest := c.amountPaise
	for _, a := range c.allocations {
		rest -= a.AmountPaise
	}
	return rest
}

// Snapshot is the persistence form consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID             ID
	TenantID       tenancy.ID
	CustomerLeadID string
	Number         string
	DraweeBank     string
	DraweeIFSC     string
	DraweeMICR     string
	DrawerName     string
	AmountPaise    int64
	ChequeDate     time.Time
	ReceivedOn     time.Time
	State          State
	Presentations  int
	DepositedOn    *time.Time
	ClearedOn      *time.Time
	BouncedOn      *time.Time
	ReturnedOn     *time.Time
	ReturnedReason string
	Notes          string
	Allocations    []Allocation
	Returns        []Return
	Corrections    []Correction
	CreatedBy      memberid.ID
	RecordedAt     time.Time
}

// UnmarshalFromDB rehydrates the aggregate without validating it.
func UnmarshalFromDB(s Snapshot) *Cheque {
	return &Cheque{
		id: s.ID, tenantID: s.TenantID, customerLeadID: s.CustomerLeadID, number: s.Number,
		draweeBank: s.DraweeBank, draweeIFSC: s.DraweeIFSC, draweeMICR: s.DraweeMICR, drawerName: s.DrawerName,
		amountPaise: s.AmountPaise, chequeDate: s.ChequeDate, receivedOn: s.ReceivedOn, state: s.State,
		presentations: s.Presentations, depositedOn: s.DepositedOn, clearedOn: s.ClearedOn, bouncedOn: s.BouncedOn,
		returnedOn: s.ReturnedOn, returnedReason: s.ReturnedReason, notes: s.Notes,
		allocations: append([]Allocation(nil), s.Allocations...), returns: append([]Return(nil), s.Returns...),
		corrections: append([]Correction(nil), s.Corrections...),
		createdBy:   s.CreatedBy, recordedAt: s.RecordedAt,
	}
}
