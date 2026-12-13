package login

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// Refusal is the answer of a registered sign-in attempt that opens no session: the lock when every
// login it was tried on is locked, else the failed count the countdown is read from.
type Refusal struct {
	// LockedUntil is the earliest reopening among the locked logins; non-zero only when every
	// login is locked.
	LockedUntil time.Time
	// Failed is the highest failure count among the logins not locked (the fewest tries left).
	Failed int
}

// Locked reports whether the attempt is answered as locked.
func (r Refusal) Locked() bool { return !r.LockedUntil.IsZero() }

// RefusalOf is the refusal of a registered attempt that opens no session, from what its
// registration wrote on each login: locked when every login is locked (the earliest to reopen),
// else the fewest tries left among those not locked. A right password that cannot become a session
// answers the same, so the answer never says which it was. With one login it is exactly the single
// counter's answer. No outcome at all (every login gone since the resolve) is an address's first
// attempt.
func RefusalOf(outs map[membership.ID]person.LockoutOutcome, now time.Time) Refusal {
	var until time.Time
	failed, open := 0, false
	for _, o := range outs {
		if o.LockedAt(now) {
			if until.IsZero() || o.LockedUntil.Before(until) {
				until = o.LockedUntil
			}
			continue
		}
		open = true
		failed = max(failed, o.FailedCount)
	}
	switch {
	case open:
		return Refusal{Failed: failed}
	case !until.IsZero():
		return Refusal{LockedUntil: until}
	}
	return Refusal{Failed: 1}
}
