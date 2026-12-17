package logintest

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// FakeDeviceCounts is the in-memory [login.DeviceCountProvider]: every browser's counter of every login is a
// [login.Counter], the rule the adapter's statements implement (an integration parity test pins the
// two). It counts the calls it receives, so a test can assert that every kind of attempt costs the same
// queries. Not safe for concurrent use: one test owns it.
type FakeDeviceCounts struct {
	rows map[deviceRow]*login.Counter
	// Calls counts every statement any browser's counter ran.
	calls int
}

type deviceRow struct {
	id     membership.ID
	device login.DeviceDigest
}

// NewFakeDeviceCounts returns an empty fake.
func NewFakeDeviceCounts() *FakeDeviceCounts {
	return &FakeDeviceCounts{rows: make(map[deviceRow]*login.Counter)}
}

var _ login.DeviceCountProvider = (*FakeDeviceCounts)(nil)

// On is the counter of the browser d.
func (f *FakeDeviceCounts) On(d login.DeviceDigest) login.AttemptCounter {
	return &fakeDeviceCounter{f: f, d: d}
}

// Calls is how many statements the browsers' counters ran.
func (f *FakeDeviceCounts) Calls() int {
	return f.calls
}

// State is the counter of browser d on login id as stored (zero when it has no row).
func (f *FakeDeviceCounts) State(id membership.ID, d login.DeviceDigest) person.LockoutState {
	if c := f.rows[deviceRow{id, d}]; c != nil {
		return c.State()
	}
	return person.LockoutState{}
}

// Rows is how many (login, browser) rows exist.
func (f *FakeDeviceCounts) Rows() int {
	return len(f.rows)
}

// ClearLogin deletes every browser's row of login id, as the admin reset does in the adapter.
func (f *FakeDeviceCounts) ClearLogin(id membership.ID) {
	for k := range f.rows {
		if k.id == id {
			delete(f.rows, k)
		}
	}
}

type fakeDeviceCounter struct {
	f *FakeDeviceCounts
	d login.DeviceDigest
}

func (c *fakeDeviceCounter) UpdateByIDsOnFailedLogins(_ context.Context, ids []membership.ID, p login.LockoutPolicy, now time.Time) (map[membership.ID]person.LockoutOutcome, error) {
	c.f.calls++
	out := make(map[membership.ID]person.LockoutOutcome, len(ids))
	for _, id := range ids {
		row := c.f.rows[deviceRow{id, c.d}]
		if row == nil {
			row = &login.Counter{}
			c.f.rows[deviceRow{id, c.d}] = row
		}
		before := row.State()
		justLocked := row.Register(p, now)
		out[id] = person.LockoutOutcome{FailedCount: row.Failed(), LockedUntil: row.LockedUntil(), JustLocked: justLocked, Before: before}
	}
	return out, nil
}

func (c *fakeDeviceCounter) UpdateByIDOnSuccessfulLogin(_ context.Context, id membership.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	c.f.calls++
	row := c.f.rows[deviceRow{id, c.d}]
	if row == nil {
		return person.LockoutClear{Cleared: true}, nil
	}
	if row.IsLocked(now) && !row.LockedUntil().Equal(ownLock) {
		return person.LockoutClear{LockedUntil: row.LockedUntil()}, nil
	}
	row.Clear()
	return person.LockoutClear{Cleared: true}, nil
}

func (c *fakeDeviceCounter) UpdateByIDOnAcceptedElsewhere(_ context.Context, id membership.ID, registered person.LockoutOutcome, at time.Time) error {
	c.f.calls++
	if row := c.f.rows[deviceRow{id, c.d}]; row != nil {
		row.Revert(registered, at)
	}
	return nil
}

func (c *fakeDeviceCounter) AddLockEvents(context.Context, map[membership.ID]person.LockoutOutcome, time.Time) error {
	c.f.calls++
	return nil
}
