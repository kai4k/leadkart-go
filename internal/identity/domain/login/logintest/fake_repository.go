// Package logintest provides the in-memory FakeRepository implementing [login.Repository] for
// app-layer handler tests. Single-test-owner: each test builds its own; no sync.
package logintest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// FakeRepository is the in-memory [login.Repository]. Construct with [NewFakeRepository].
type FakeRepository struct {
	rows map[membership.ID]*login.Login
	// Events collects every drained event, in order, so tests can assert what reached the outbox.
	Events []login.Event
}

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: make(map[membership.ID]*login.Login)}
}

var _ login.Repository = (*FakeRepository)(nil)

// GetByID returns a copy of the stored login, or [login.ErrNotFound].
func (f *FakeRepository) GetByID(_ context.Context, id membership.ID) (*login.Login, error) {
	l, ok := f.rows[id]
	if !ok {
		return nil, login.ErrNotFound
	}
	return clone(l), nil
}

// GetByIDForShare is GetByID (the fake has no locks).
func (f *FakeRepository) GetByIDForShare(ctx context.Context, id membership.ID) (*login.Login, error) {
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
		if cur, err = login.New(owner); err != nil {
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

// Seed stores l as it is, no event (test setup: a login that already exists).
func (f *FakeRepository) Seed(l *login.Login) { f.rows[l.MembershipID()] = clone(l) }

// Move re-keys the stored login of membership id to a new owner, as the adapter's join reads it
// after the membership moved to another person (tests of an email change).
func (f *FakeRepository) Move(id membership.ID, to login.Owner) {
	if l, ok := f.rows[id]; ok {
		f.rows[id] = login.UnmarshalFromDB(snapshot(l, to))
	}
}

func clone(l *login.Login) *login.Login { return login.UnmarshalFromDB(snapshot(l, l.Owner())) }

func snapshot(l *login.Login, owner login.Owner) login.Snapshot {
	return login.Snapshot{
		Owner: owner, PasswordHash: l.PasswordHash(), SecurityStamp: l.SecurityStamp(),
		MustChangePassword: l.MustChangePassword(), TemporaryPasswordExpiresAt: l.TemporaryPasswordExpiresAt(),
	}
}
