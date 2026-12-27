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

// Round 5, F1b: what a right code ends: the wrong ones no lock told.
func TestCodeCount_Untold(t *testing.T) {
	t.Parallel()
	p := mfa.StandardCodeLockPolicy()
	for failed, want := range map[int]struct {
		wrong     int
		afterLock bool
	}{0: {}, 4: {wrong: 4}, 5: {wrong: 5}, 9: {wrong: 9}, 10: {afterLock: true}, 15: {wrong: 5, afterLock: true}, 19: {wrong: 9, afterLock: true}} {
		if wrong, after := (mfa.CodeCount{Failed: failed}).Untold(p); wrong != want.wrong || after != want.afterLock {
			t.Errorf("%d counted: %d untold, after a lock %v; want %+v", failed, wrong, after, want)
		}
	}
}

// The bound ADR 0088 states for a person who does sign in: each right code starts the count again, so what a
// thief with the password may try between two of them is 4 codes nobody is told of, 9 with a notice and no
// lock, or one short of a lock at the last opening, with a notice at every lock before it.
func TestCodeCount_WhatMayBeTriedBetweenTwoRightCodes(t *testing.T) {
	t.Parallel()
	p := mfa.StandardCodeLockPolicy()
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		every         time.Duration // between two right codes
		stopAt        int           // the thief stops after this many; 0: goes on as long as the right code is not kept out
		tried, untold int
		locks         int
	}{
		{"quiet", 8 * time.Hour, mfa.WrongCodesTold - 1, 4, 4, 0},
		{"no lock", 8 * time.Hour, p.PerLock - 1, 9, 9, 0},
		{"three sign-ins a day", 8 * time.Hour, 0, 59, 9, 5},
		{"one sign-in a day", 24 * time.Hour, 0, 69, 9, 6},
	} {
		var c mfa.CodeCount
		now, end, tried, locks := start, start.Add(tc.every), 0, 0
		for tc.stopAt == 0 || tried < tc.stopAt {
			a := c.Register(p, now)
			if a.LocksCodes() && !a.LockedUntil.Before(end) {
				break // would lock the person out of the sign-in that starts the count again
			}
			c = mfa.CodeCount{Failed: a.Failed, LockedUntil: a.LockedUntil}
			tried++
			if a.LocksCodes() {
				locks++
				now = a.LockedUntil
			}
		}
		right := c.Register(p, end)
		untold, _ := c.Untold(p)
		if !right.Counted || tried != tc.tried || untold != tc.untold || locks != tc.locks {
			t.Errorf("%s: %d tried, %d after the last lock, %d locks; want %+v", tc.name, tried, untold, locks, tc)
		}
	}
}
