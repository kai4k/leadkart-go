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
// two), and its trust rows are a map. It counts the calls it receives, so a test can assert that every
// kind of attempt costs the same queries. Not safe for concurrent use: one test owns it.
type FakeDeviceCounts struct {
	rows  map[deviceRow]*login.Counter
	trust map[deviceRow]trustRow
	// calls counts every statement any browser's counter ran; trustCalls the trust reads and writes.
	calls      int
	trustCalls int
}

type deviceRow struct {
	id     membership.ID
	device login.DeviceDigest
}

type trustRow struct {
	passwordSetAt time.Time
	at            time.Time
}

// NewFakeDeviceCounts returns an empty fake.
func NewFakeDeviceCounts() *FakeDeviceCounts {
	return &FakeDeviceCounts{rows: make(map[deviceRow]*login.Counter), trust: make(map[deviceRow]trustRow)}
}

var _ login.DeviceCountProvider = (*FakeDeviceCounts)(nil)

// On is the counter of the browser d.
func (f *FakeDeviceCounts) On(d login.DeviceDigest) login.AttemptCounter {
	return &fakeDeviceCounter{f: f, d: d}
}

// Trusted is the password epoch d is trusted at on each of ids it is trusted on.
func (f *FakeDeviceCounts) Trusted(_ context.Context, d login.DeviceDigest, ids []membership.ID, now time.Time) (map[membership.ID]time.Time, error) {
	f.trustCalls++
	out := make(map[membership.ID]time.Time, len(ids))
	for _, id := range ids {
		if t, ok := f.trust[deviceRow{id, d}]; ok && !t.at.Before(now.Add(-login.DeviceTrustTTL)) {
			out[id] = t.passwordSetAt
		}
	}
	return out, nil
}

// Trust records d as trusted on each login of grants at now.
func (f *FakeDeviceCounts) Trust(_ context.Context, d login.DeviceDigest, grants []login.TrustGrant, now time.Time) error {
	f.trustCalls++
	for _, g := range grants {
		f.trust[deviceRow{g.Login, d}] = trustRow{passwordSetAt: g.PasswordSetAt, at: now}
	}
	return nil
}

// TrustedAt is the password epoch d is trusted at on login id (zero: not trusted).
func (f *FakeDeviceCounts) TrustedAt(id membership.ID, d login.DeviceDigest) time.Time {
	return f.trust[deviceRow{id, d}].passwordSetAt
}

// TrustRows is how many (login, browser) trust rows exist.
func (f *FakeDeviceCounts) TrustRows() int { return len(f.trust) }

// Calls is how many statements the browsers' counters ran.
func (f *FakeDeviceCounts) Calls() int {
	return f.calls
}

// TrustCalls is how many trust reads and writes ran.
func (f *FakeDeviceCounts) TrustCalls() int { return f.trustCalls }

// State is the counter of browser d on login id as stored (zero when it has no row).
func (f *FakeDeviceCounts) State(id membership.ID, d login.DeviceDigest) person.LockoutState {
	if c := f.rows[deviceRow{id, d}]; c != nil {
		return c.State()
	}
	return person.LockoutState{}
}

// Rows is how many (login, browser) counter rows exist.
func (f *FakeDeviceCounts) Rows() int {
	return len(f.rows)
}

// ClearLogin deletes every browser's counter row of login id, as the admin reset does in the adapter.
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

// UpdateByIDOnSuccessfulLogin deletes the row (a counter, not a record) unless another attempt's lock stands.
func (c *fakeDeviceCounter) UpdateByIDOnSuccessfulLogin(_ context.Context, id membership.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	c.f.calls++
	row := c.f.rows[deviceRow{id, c.d}]
	if row == nil {
		return person.LockoutClear{Cleared: true}, nil
	}
	if row.IsLocked(now) && !row.LockedUntil().Equal(ownLock) {
		return person.LockoutClear{LockedUntil: row.LockedUntil()}, nil
	}
	delete(c.f.rows, deviceRow{id, c.d})
	return person.LockoutClear{Cleared: true}, nil
}

// UpdateByIDOnAcceptedElsewhere reverts the attempt's count, and deletes a row it leaves empty.
func (c *fakeDeviceCounter) UpdateByIDOnAcceptedElsewhere(_ context.Context, id membership.ID, registered person.LockoutOutcome, at time.Time) error {
	c.f.calls++
	if row := c.f.rows[deviceRow{id, c.d}]; row != nil {
		row.Revert(registered, at)
		if row.Failed() == 0 && row.LockedUntil().IsZero() {
			delete(c.f.rows, deviceRow{id, c.d})
		}
	}
	return nil
}

func (c *fakeDeviceCounter) AddLockEvents(context.Context, map[membership.ID]person.LockoutOutcome, time.Time) error {
	c.f.calls++
	return nil
}
