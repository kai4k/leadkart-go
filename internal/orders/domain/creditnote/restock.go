package creditnote

import (
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// ErrNoRestockPending refuses a retry of a restock that has its answer.
var ErrNoRestockPending = errors.New("creditnote: no restock is pending")

// ErrRestockPending refuses the reversal of a note whose goods Inventory has not yet received.
var ErrRestockPending = errors.New("creditnote: the returned goods are not yet received")

// ErrReversalPending refuses a second request while Inventory has not answered the first.
var ErrReversalPending = errors.New("creditnote: a reversal of this note is already waiting")

// ErrNoReversalPending refuses to retry or abandon a reversal that waits for nothing.
var ErrNoReversalPending = errors.New("creditnote: no reversal is waiting")

// Reversal is the request to take a note's goods out of stock again so the note can be reversed. Refusal is
// Inventory's answer when the stock has moved on; zero when never asked.
type Reversal struct {
	// RequestID names the attempt, so an answer to an earlier one changes nothing.
	RequestID   string
	RequestedBy memberid.ID
	// OperatorPersonID is LeadKart's operator person when staff asked, else "".
	OperatorPersonID string
	Reason           string
	RequestedAt      time.Time
	Refusal          string
}

// Waiting reports a request Inventory has not answered.
func (rv Reversal) Waiting() bool { return !rv.RequestedAt.IsZero() && rv.Refusal == "" }

// Restock tracks the goods a note takes back until inventory answers.
type Restock struct {
	requestedAt time.Time
	restockedAt time.Time
	reversal    Reversal
}

// NewRestock is a wait begun at the given time.
func NewRestock(at time.Time) *Restock { return &Restock{requestedAt: at} }

// RestockFromDB rebuilds a stored restock; a zero restockedAt is still pending.
func RestockFromDB(requestedAt, restockedAt time.Time, reversal Reversal) *Restock {
	return &Restock{requestedAt: requestedAt, restockedAt: restockedAt, reversal: reversal}
}

// Reversal is the latest request to take the goods out again.
func (r *Restock) Reversal() Reversal { return r.reversal }

// RequestReversal asks Inventory for the goods back. A refused request may be asked again.
func (r *Restock) RequestReversal(ask Reversal) error {
	switch {
	case !r.Done():
		return ErrRestockPending
	case r.reversal.Waiting():
		return ErrReversalPending
	}
	r.reversal = ask
	return nil
}

// RefuseReversal records that Inventory kept the goods; false means no request was waiting.
func (r *Restock) RefuseReversal(requestID, refusal string) bool {
	if r.reversal.RequestID != requestID || !r.reversal.Waiting() {
		return false
	}
	r.reversal.Refusal = refusal
	return true
}

// RequestedAt is when the goods were last asked of Inventory.
func (r *Restock) RequestedAt() time.Time { return r.requestedAt }

// RestockedAt is when Inventory received them; zero while pending.
func (r *Restock) RestockedAt() time.Time { return r.restockedAt }

// Done reports whether Inventory has answered.
func (r *Restock) Done() bool { return !r.restockedAt.IsZero() }

// MarkRestocked records inventory's answer; false means it was already recorded.
func (r *Restock) MarkRestocked(at time.Time) bool {
	if r.Done() {
		return false
	}
	r.restockedAt = at
	return true
}

// Resend restarts the stall clock of a pending restock.
func (r *Restock) Resend(at time.Time) error {
	if r.Done() {
		return ErrNoRestockPending
	}
	r.requestedAt = at
	return nil
}

// ResendReversal restarts the stall clock of a waiting request.
func (r *Restock) ResendReversal(at time.Time) error {
	if !r.reversal.Waiting() {
		return ErrNoReversalPending
	}
	r.reversal.RequestedAt = at
	return nil
}

// FinishReversal ends the waiting request once the goods are out; false means requestID is not the one waiting.
func (r *Restock) FinishReversal(requestID string) bool {
	if r.reversal.RequestID != requestID || !r.reversal.Waiting() {
		return false
	}
	r.reversal = Reversal{}
	return true
}
