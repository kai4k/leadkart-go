package mfa_test

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// Round 4: the domain's numbers, which the store's one statement takes as arguments.
func TestStandardCodeLockPolicy_LocksEveryTenthDoublingToADay(t *testing.T) {
	t.Parallel()
	p := mfa.StandardCodeLockPolicy()
	want := []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour}
	if p.PerLock != 10 || !slices.Equal(p.Locks, want) {
		t.Fatalf("policy %+v, want a lock every 10 of %v (the last one repeating)", p, want)
	}
}

func TestCodeCount_Register(t *testing.T) {
	t.Parallel()
	p := mfa.StandardCodeLockPolicy()
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		from mfa.CodeCount
		want mfa.CodeAttempt
	}{
		{"the first", mfa.CodeCount{}, mfa.CodeAttempt{Counted: true, Failed: 1}},
		{"the ninth", mfa.CodeCount{Failed: 8}, mfa.CodeAttempt{Counted: true, Failed: 9}},
		{"the tenth locks", mfa.CodeCount{Failed: 9}, mfa.CodeAttempt{Counted: true, Failed: 10, LockedUntil: now.Add(15 * time.Minute)}},
		{"one while locked is not counted", mfa.CodeCount{Failed: 10, LockedUntil: now.Add(time.Second)}, mfa.CodeAttempt{Failed: 10, LockedUntil: now.Add(time.Second)}},
		{"one after the lock is", mfa.CodeCount{Failed: 10, LockedUntil: now}, mfa.CodeAttempt{Counted: true, Failed: 11}},
		{"the twentieth locks for twice as long", mfa.CodeCount{Failed: 19, LockedUntil: now.Add(-time.Hour)}, mfa.CodeAttempt{Counted: true, Failed: 20, LockedUntil: now.Add(30 * time.Minute)}},
		{"the thousandth for a day", mfa.CodeCount{Failed: 999}, mfa.CodeAttempt{Counted: true, Failed: 1000, LockedUntil: now.Add(24 * time.Hour)}},
	} {
		if got := tc.from.Register(p, now); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestCodeAttempt_LeftStreakAndLock(t *testing.T) {
	t.Parallel()
	p := mfa.StandardCodeLockPolicy()
	for failed, want := range map[int]struct{ left, streak int }{1: {9, 0}, 9: {1, 0}, 10: {10, 1}, 11: {9, 1}, 19: {1, 1}, 20: {10, 2}} {
		a := mfa.CodeAttempt{Counted: true, Failed: failed}
		if a.Left(p) != want.left || a.Streak(p) != want.streak {
			t.Errorf("%d failed: %d left, streak %d; want %+v", failed, a.Left(p), a.Streak(p), want)
		}
	}
	until := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	if own := (mfa.CodeAttempt{Counted: true, LockedUntil: until}); !own.LocksCodes() || !own.OwnLock().Equal(until) {
		t.Error("the attempt that counted and locked set the lock")
	}
	if others := (mfa.CodeAttempt{LockedUntil: until}); others.LocksCodes() || !others.OwnLock().IsZero() {
		t.Error("a refused attempt set no lock")
	}
}

// A lock is lifted by the attempt that set it, or once it is over; never by another attempt.
func TestCodeCount_ClearableBy(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	lock := now.Add(time.Minute)
	for _, tc := range []struct {
		name string
		c    mfa.CodeCount
		own  time.Time
		want bool
	}{
		{"no lock", mfa.CodeCount{Failed: 3}, time.Time{}, true},
		{"a lock that is over", mfa.CodeCount{LockedUntil: now}, time.Time{}, true},
		{"its own lock", mfa.CodeCount{LockedUntil: lock}, lock, true},
		{"another attempt's lock", mfa.CodeCount{LockedUntil: lock}, time.Time{}, false},
		{"another attempt's lock, with one of its own before", mfa.CodeCount{LockedUntil: lock}, now, false},
	} {
		if got := tc.c.ClearableBy(tc.own, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
