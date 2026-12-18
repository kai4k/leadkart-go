// Package donotcontacttest provides the in-memory FakeRepository implementing [donotcontact.Repository] for handler tests that
// need a working register without Postgres. A faithful fake, not a mock; single-test-owner, no sync primitives.
package donotcontacttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
)

// FakeRepository is the in-memory register. It records the events drained on a committed update, standing in for the outbox.
type FakeRepository struct {
	// Store holds the stored entries by mobile number.
	Store map[donotcontact.ID]donotcontact.Snapshot
	// DrainedEvents holds every event pulled off an entry at a committed update.
	DrainedEvents []donotcontact.Event
}

// NewFakeRepository returns an empty register.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: make(map[donotcontact.ID]donotcontact.Snapshot)}
}

var _ donotcontact.Repository = (*FakeRepository)(nil)

// GetByID implements [donotcontact.Repository].
func (r *FakeRepository) GetByID(_ context.Context, id donotcontact.ID) (*donotcontact.Number, error) {
	return r.load(id)
}

// UpdateByID implements [donotcontact.Repository].
func (r *FakeRepository) UpdateByID(_ context.Context, id donotcontact.ID, updateFn func(*donotcontact.Number) (bool, error)) error {
	n, err := r.load(id)
	if err != nil {
		return err
	}
	persist, err := updateFn(n)
	if err != nil || !persist {
		return err
	}
	r.Store[id] = donotcontact.Snapshot{ID: id, On: n.On(), Reason: n.Reason(), Version: n.Version(), By: n.By(), At: n.At()}
	r.DrainedEvents = append(r.DrainedEvents, n.PullEvents()...)
	return nil
}

func (r *FakeRepository) load(id donotcontact.ID) (*donotcontact.Number, error) {
	if s, ok := r.Store[id]; ok {
		return donotcontact.UnmarshalFromDB(s), nil
	}
	return donotcontact.New(id)
}

// Snapshot satisfies the platformtest.TransactionalFake contract: the returned closure restores the store and the drained
// events, modelling a ROLLBACK.
func (r *FakeRepository) Snapshot() func() {
	store := make(map[donotcontact.ID]donotcontact.Snapshot, len(r.Store))
	for k, v := range r.Store {
		store[k] = v
	}
	drained := make([]donotcontact.Event, len(r.DrainedEvents))
	copy(drained, r.DrainedEvents)
	return func() {
		r.Store = store
		r.DrainedEvents = drained
	}
}
