package mfa

import "time"

// The codes' own lockout (production lane B round 4; NIST 800-63B §5.2.2). A person's wrong codes of the factor
// they hold are counted until a right one is accepted or LeadKart staff reset the factor: there is no window to
// wait out. Every [CodesPerLock]th locks the person's codes, not their password, for twice as long as the lock
// before. The count is the person's, shared by every route that takes a code, every company they sign in to and
// both kinds of code.

const (
	// CodesPerLock is how many wrong codes in a row lock the codes.
	CodesPerLock = 10
	// FirstCodeLock is how long the first lock since the last right code lasts.
	FirstCodeLock = 15 * time.Minute
	// MaxCodeLock caps a code lock.
	MaxCodeLock = 24 * time.Hour
	// WrongCodesTold is how many wrong codes that set no lock are told when a right one ends the count; fewer are
	// a person mistyping.
	WrongCodesTold = 5
)

// CodeLockFor is how long a code lock lasts after streak consecutive locks: base, doubled per lock in the
// streak, at most [MaxCodeLock] (15 min, 30, 60, 120, ...).
func CodeLockFor(base time.Duration, streak int) time.Duration {
	d := base
	for range max(streak, 0) {
		if d >= MaxCodeLock {
			break
		}
		d *= 2
	}
	return min(d, MaxCodeLock)
}

// CodeLockPolicy is when the codes lock and for how long: every PerLock wrong codes in a row, the nth lock for
// Locks[n-1], the last one repeating. The domain builds it ([StandardCodeLockPolicy]) and hands it to the
// store's one statement, which has no numbers of its own, so [CodeCount.Register] and the SQL cannot drift
// apart (identitytest.MfaCodeCountsContract replays both).
type CodeLockPolicy struct {
	PerLock int
	Locks   []time.Duration
}

// StandardCodeLockPolicy is the one policy: every [CodesPerLock] codes, [FirstCodeLock] doubling to [MaxCodeLock].
func StandardCodeLockPolicy() CodeLockPolicy {
	p := CodeLockPolicy{PerLock: CodesPerLock}
	for streak := 0; ; streak++ {
		d := CodeLockFor(FirstCodeLock, streak)
		p.Locks = append(p.Locks, d)
		if d == MaxCodeLock {
			return p
		}
	}
}

// CodeCount is a person's stored count: the wrong codes since the last right one and the lock (zero: none).
type CodeCount struct {
	Failed      int
	LockedUntil time.Time
}

// LockedAt reports whether the codes are locked at now.
func (c CodeCount) LockedAt(now time.Time) bool { return now.Before(c.LockedUntil) }

// Register counts one code given at now, before it is checked: one given while an earlier lock stands is
// refused and not counted; a counted one that makes the count a multiple of p.PerLock locks.
func (c CodeCount) Register(p CodeLockPolicy, now time.Time) CodeAttempt {
	if c.LockedAt(now) {
		return CodeAttempt{Failed: c.Failed, LockedUntil: c.LockedUntil}
	}
	a := CodeAttempt{Counted: true, Failed: c.Failed + 1}
	if a.Failed%p.PerLock == 0 {
		a.LockedUntil = now.Add(p.Locks[min(a.Failed/p.PerLock, len(p.Locks))-1])
	}
	return a
}

// ClearableBy reports whether a right code may clear the count at now: no lock stands, or the one that does is
// own, the lock its own attempt set. Another attempt's lock is never lifted.
func (c CodeCount) ClearableBy(own, now time.Time) bool {
	return !c.LockedAt(now) || c.LockedUntil.Equal(own)
}

// Untold is how many wrong codes the count holds that no lock told, when a right code, counted itself, ends it,
// and whether a lock came before them (each lock tells the p.PerLock codes up to it).
func (c CodeCount) Untold(p CodeLockPolicy) (wrong int, afterLock bool) {
	all := max(c.Failed-1, 0)
	return all % p.PerLock, all >= p.PerLock
}

// CodeAttempt is what registering one code answered. Counted false: an earlier lock stands until LockedUntil
// and the code must not be checked. Counted: the code may be checked, once; a LockedUntil is the lock this
// very code set, lifted only if it is right.
type CodeAttempt struct {
	Counted     bool
	Failed      int
	LockedUntil time.Time
}

// LocksCodes reports whether this attempt set the lock.
func (a CodeAttempt) LocksCodes() bool { return a.Counted && !a.LockedUntil.IsZero() }

// OwnLock is the lock this attempt set, zero when it set none.
func (a CodeAttempt) OwnLock() time.Time {
	if !a.LocksCodes() {
		return time.Time{}
	}
	return a.LockedUntil
}

// Left is how many wrong codes may follow this one before the next lock.
func (a CodeAttempt) Left(p CodeLockPolicy) int { return p.PerLock - a.Failed%p.PerLock }

// Streak is how many code locks in a row the count holds.
func (a CodeAttempt) Streak(p CodeLockPolicy) int { return a.Failed / p.PerLock }
