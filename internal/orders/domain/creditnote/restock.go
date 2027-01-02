package creditnote

import (
	"errors"
	"time"
)

// ErrNoRestockPending refuses a retry of a restock that has its answer.
var ErrNoRestockPending = errors.New("creditnote: no restock is pending")

// Restock tracks the goods a note takes back until inventory answers.
type Restock struct {
	requestedAt time.Time
	restockedAt time.Time
}

// NewRestock is a wait begun at the given time.
func NewRestock(at time.Time) *Restock { return &Restock{requestedAt: at} }

// RestockFromDB rebuilds a stored restock; a zero restockedAt is still pending.
func RestockFromDB(requestedAt, restockedAt time.Time) *Restock {
	return &Restock{requestedAt: requestedAt, restockedAt: restockedAt}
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
