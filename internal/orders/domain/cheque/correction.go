package cheque

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// Step is a recorded step of a cheque's life that can be taken back.
type Step string

// The steps that can be undone.
const (
	StepDeposit    Step = "deposit"
	StepClearance  Step = "clearance"
	StepSettlement Step = "settlement"
)

// Limits on why a step is undone, in characters.
const (
	MinCorrectionReasonChars = 10
	MaxCorrectionReasonChars = 1000
)

// Correction is one undone step; the list only grows.
type Correction struct {
	Step         Step
	Presentation int
	// UndoneDate is the date the undone step had been given.
	UndoneDate time.Time
	Reason     string
	By         memberid.ID
	At         time.Time
}

// Corrections returns the undone steps, oldest first.
func (c *Cheque) Corrections() []Correction { return append([]Correction(nil), c.corrections...) }

// UndoDeposit takes back a deposit recorded by mistake: the cheque is in hand again.
func (c *Cheque) UndoDeposit(reason string, by memberid.ID, at time.Time) error {
	if err := c.requireState(StateDeposited, "undo the deposit of"); err != nil {
		return err
	}
	fix, err := NewCorrection(StepDeposit, c.presentations, c.depositedOn, reason, by, at)
	if err != nil {
		return err
	}
	c.corrections = append(c.corrections, fix)
	c.state, c.depositedOn = StateInHand, nil
	c.recordEvent(DepositUndoneEvent{base: c.stamp(at)})
	return nil
}

// UndoClearance takes back a clearance recorded by mistake: the cheque is deposited again. The caller
// reverses the payments the clearance wrote.
func (c *Cheque) UndoClearance(reason string, by memberid.ID, at time.Time) error {
	if err := c.requireState(StateCleared, "undo the clearance of"); err != nil {
		return err
	}
	fix, err := NewCorrection(StepClearance, c.presentations, c.clearedOn, reason, by, at)
	if err != nil {
		return err
	}
	c.corrections = append(c.corrections, fix)
	c.state, c.clearedOn = StateDeposited, nil
	c.recordEvent(ClearanceUndoneEvent{base: c.stamp(at)})
	return nil
}

// UndoSettlement takes back "the drawer paid": the cheque is an open bounce again.
func (c *Cheque) UndoSettlement(reason string, by memberid.ID, at time.Time) error {
	if err := c.requireState(StateSettled, "undo the settlement of"); err != nil {
		return err
	}
	r := &c.returns[len(c.returns)-1] // only Settle reaches the settled state, and it settles the last return
	fix, err := NewCorrection(StepSettlement, c.presentations, r.SettledOn, reason, by, at)
	if err != nil {
		return err
	}
	c.corrections = append(c.corrections, fix)
	c.state, r.SettledOn = StateBounced, nil
	c.recordEvent(SettlementUndoneEvent{base: c.stamp(at), Return: *r, By: by})
	return nil
}

// NewCorrection is the record of one step taken back; undone is the date that step had been recorded with.
func NewCorrection(step Step, presentation int, undone *time.Time, reason string, by memberid.ID, at time.Time) (Correction, error) {
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < MinCorrectionReasonChars || n > MaxCorrectionReasonChars {
		return Correction{}, invalid("a reason of %d to %d characters is required", MinCorrectionReasonChars, MaxCorrectionReasonChars)
	}
	if by == "" || undone == nil {
		return Correction{}, invalid("the member and the step's date are required")
	}
	return Correction{Step: step, Presentation: presentation, UndoneDate: *undone, Reason: reason, By: by, At: at}, nil
}
