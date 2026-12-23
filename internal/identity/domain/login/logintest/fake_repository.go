// Package logintest provides the in-memory FakeRepository implementing [login.Repository] for
// app-layer handler tests. Single-test-owner: each test builds its own; no sync.
package logintest

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// FakeRepository is the in-memory [login.Repository]. Construct with [NewFakeRepository].
type FakeRepository struct {
	rows map[memberid.ID]*login.Login
	// Events collects every drained event, in order, so tests can assert what reached the outbox.
	Events []login.Event
	// announced is the lock of each login whose AccountLockedEvent was recorded (the adapter's
	// lock_announced_until).
	announced map[memberid.ID]time.Time
	// counterCalls counts the statements of the [login.AttemptCounter] methods, for a test that asserts every
	// kind of attempt costs the same.
	counterCalls int
	// stamps numbers the security stamps the fake mints for logins it creates.
	stamps uint64
}

// CounterCalls is how many [login.AttemptCounter] statements the repository ran.
func (f *FakeRepository) CounterCalls() int { return f.counterCalls }

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: make(map[memberid.ID]*login.Login), announced: make(map[memberid.ID]time.Time)}
}

// nextStamp is the stamp of the next login the fake creates: distinct, deterministic.
func (f *FakeRepository) nextStamp() person.SecurityStamp {
	f.stamps++
	var st person.SecurityStamp
	binary.BigEndian.PutUint64(st[8:], f.stamps)
	return st
}

var _ login.Repository = (*FakeRepository)(nil)

// GetByID returns a copy of the stored login, or [login.ErrNotFound].
func (f *FakeRepository) GetByID(_ context.Context, id memberid.ID) (*login.Login, error) {
	l, ok := f.rows[id]
	if !ok {
		return nil, login.ErrNotFound
	}
	return clone(l), nil
}

// GetByIDForShare is GetByID (the fake has no locks).
func (f *FakeRepository) GetByIDForShare(ctx context.Context, id memberid.ID) (*login.Login, error) {
	return f.GetByID(ctx, id)
}

// UpdateByID mutates the stored login (or a new one for an owner with none) and keeps it on
// (true, nil). A stored login of another owner is [login.ErrNotFound], as the adapter answers a
// membership that moved.
func (f *FakeRepository) UpdateByID(_ context.Context, owner login.Owner, updateFn func(*login.Login) (bool, error)) error {
	cur, ok := f.rows[owner.MembershipID]
	if ok && cur.Owner() != owner {
		return login.ErrNotFound
	}
	if !ok {
		var err error
		if cur, err = login.New(owner, f.nextStamp()); err != nil {
			return err
		}
	} else {
		cur = clone(cur)
	}
	keep, err := updateFn(cur)
	if err != nil || !keep {
		return err
	}
	f.Events = append(f.Events, cur.PullEvents()...)
	f.rows[owner.MembershipID] = cur
	return nil
}

// UpdateByIDsOnFailedLogins applies the aggregate's own lockout policy to each stored login of ids, the
// in-memory twin of the adapter's atomic statement (an integration parity test pins the two).
func (f *FakeRepository) UpdateByIDsOnFailedLogins(_ context.Context, ids []memberid.ID, p login.LockoutPolicy, now time.Time) (map[memberid.ID]person.LockoutOutcome, error) {
	f.counterCalls++
	out := make(map[memberid.ID]person.LockoutOutcome, len(ids))
	for _, id := range ids {
		l, ok := f.rows[id]
		if !ok {
			continue
		}
		was := l.IsLocked(now)
		before := person.LockoutState{FailedCount: l.FailedLoginCount(), LastFailedAt: l.LastFailedLoginAt(), LockedUntil: l.LockedUntil()}
		l.RegisterFailedLoginUnder(p, now)
		_ = l.PullEvents() // a lock is announced once the attempt's outcome is known (AddLockEvents)
		out[id] = person.LockoutOutcome{FailedCount: l.FailedLoginCount(), LockedUntil: l.LockedUntil(), JustLocked: !was && l.IsLocked(now), Before: before}
	}
	return out, nil
}

// UpdateByIDOnSuccessfulLogin applies the aggregate's own success rule, refusing to clear a lock in
// force that is not ownLock: the in-memory twin of the adapter's conditional statement.
func (f *FakeRepository) UpdateByIDOnSuccessfulLogin(_ context.Context, id memberid.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	f.counterCalls++
	l, ok := f.rows[id]
	if !ok {
		return person.LockoutClear{}, login.ErrNotFound
	}
	if l.IsLocked(now) && !l.LockedUntil().Equal(ownLock) {
		return person.LockoutClear{LockedUntil: l.LockedUntil()}, nil
	}
	l.RegisterSuccessfulLogin(now)
	f.Events = append(f.Events, l.PullEvents()...)
	return person.LockoutClear{Cleared: true}, nil
}

// UpdateByIDOnAcceptedElsewhere applies the aggregate's own revert rule: the in-memory twin of the
// adapter's atomic statement.
func (f *FakeRepository) UpdateByIDOnAcceptedElsewhere(_ context.Context, id memberid.ID, registered person.LockoutOutcome, at time.Time) error {
	f.counterCalls++
	l, ok := f.rows[id]
	if !ok {
		return login.ErrNotFound
	}
	l.RevertFailedLogin(registered, at)
	f.Events = append(f.Events, l.PullEvents()...)
	return nil
}

// AddLockEvents records the lock event of each login outs says the attempt locked whose lock still
// stands and was not announced yet, as the adapter does. Like the adapter, which cannot open a
// transaction on a cancelled context, it fails when ctx is done.
func (f *FakeRepository) AddLockEvents(ctx context.Context, outs map[memberid.ID]person.LockoutOutcome, at time.Time) error {
	f.counterCalls++
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(outs)) {
		o, l := outs[id], f.rows[id]
		if !o.JustLocked || l == nil || !l.LockedUntil().Equal(o.LockedUntil) || f.announced[id].Equal(o.LockedUntil) {
			continue
		}
		f.announced[id] = o.LockedUntil
		f.Events = append(f.Events, login.AccountLockedEvent{Owner: l.Owner(), LockedUntil: o.LockedUntil, FailedCount: o.FailedCount, At: at})
	}
	return nil
}

// Logins returns a copy of every stored login, in no particular order (test assertions).
func (f *FakeRepository) Logins() []*login.Login {
	out := make([]*login.Login, 0, len(f.rows))
	for _, l := range f.rows {
		out = append(out, clone(l))
	}
	return out
}

// Seed stores l as it is, no event (test setup: a login that already exists).
func (f *FakeRepository) Seed(l *login.Login) { f.rows[l.MembershipID()] = clone(l) }

// Move re-keys the stored login of membership id to a new owner, as the adapter's join reads it
// after the membership moved to another person (tests of an email change).
func (f *FakeRepository) Move(id memberid.ID, to login.Owner) {
	if l, ok := f.rows[id]; ok {
		f.rows[id] = login.UnmarshalFromDB(snapshot(l, to))
	}
}

func clone(l *login.Login) *login.Login { return login.UnmarshalFromDB(snapshot(l, l.Owner())) }

func snapshot(l *login.Login, owner login.Owner) login.Snapshot {
	return login.Snapshot{
		Owner: owner, PasswordHash: l.PasswordHash(), SecurityStamp: l.SecurityStamp(),
		MustChangePassword: l.MustChangePassword(), TemporaryPasswordExpiresAt: l.TemporaryPasswordExpiresAt(),
		FailedLoginCount: l.FailedLoginCount(), LockedUntil: l.LockedUntil(), LastFailedLoginAt: l.LastFailedLoginAt(),
		PasswordSetAt: l.PasswordSetAt(),
	}
}
