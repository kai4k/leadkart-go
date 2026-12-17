package mfatest

import (
	"context"
	"maps"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// FakeCodeCounts is an in-memory [mfa.CodeCounts] honouring identitytest.MfaCodeCountsContract, as the Postgres
// one does. Single owner, like [FakeRepository]: concurrency is pinned on Postgres alone.
type FakeCodeCounts struct {
	counts map[string]mfa.CodeCount
}

// NewFakeCodeCounts returns an empty count: every person is at zero.
func NewFakeCodeCounts() *FakeCodeCounts {
	return &FakeCodeCounts{counts: map[string]mfa.CodeCount{}}
}

var _ mfa.CodeCounts = (*FakeCodeCounts)(nil)

// Get satisfies [mfa.CodeCounts].
func (f *FakeCodeCounts) Get(_ context.Context, personID string) (mfa.CodeCount, error) {
	return f.counts[personID], nil
}

// Register satisfies [mfa.CodeCounts].
func (f *FakeCodeCounts) Register(_ context.Context, personID string, p mfa.CodeLockPolicy, now time.Time) (mfa.CodeAttempt, error) {
	a := f.counts[personID].Register(p, now)
	if a.Counted {
		f.counts[personID] = mfa.CodeCount{Failed: a.Failed, LockedUntil: a.LockedUntil}
	}
	return a, nil
}

// Clear satisfies [mfa.CodeCounts].
func (f *FakeCodeCounts) Clear(_ context.Context, personID string, own, now time.Time) (bool, time.Time, error) {
	c := f.counts[personID]
	if !c.ClearableBy(own, now) {
		return false, c.LockedUntil, nil
	}
	delete(f.counts, personID)
	return true, time.Time{}, nil
}

// Reset satisfies [mfa.CodeCounts].
func (f *FakeCodeCounts) Reset(_ context.Context, personID string) error {
	delete(f.counts, personID)
	return nil
}

// Snapshot answers a function that puts the counts back as they are now: what a unit of work's rollback does.
func (f *FakeCodeCounts) Snapshot() (restore func()) {
	was := maps.Clone(f.counts)
	return func() { f.counts = was }
}
