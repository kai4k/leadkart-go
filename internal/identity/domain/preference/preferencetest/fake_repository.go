// Package preferencetest provides an in-memory [preference.Repository] fake for app-layer
// handler tests without Postgres. No sync primitives (domain subtree is concurrency-free).
package preferencetest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
)

// FakeRepository is an in-memory [preference.Repository]. Use [NewFakeRepository].
type FakeRepository struct {
	Store map[preference.PersonID]*preference.Preferences
	// ForceAddError, when set, is returned once by the next Add (and cleared).
	ForceAddError error
	// AddCalls and UpdateCalls count the writes.
	AddCalls, UpdateCalls int
}

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[preference.PersonID]*preference.Preferences{}}
}

var _ preference.Repository = (*FakeRepository)(nil)

// Add stores p or returns [preference.ErrAlreadyExists].
func (r *FakeRepository) Add(_ context.Context, p *preference.Preferences) error {
	r.AddCalls++
	if r.ForceAddError != nil {
		err := r.ForceAddError
		r.ForceAddError = nil
		return err
	}
	if _, ok := r.Store[p.PersonID()]; ok {
		return preference.ErrAlreadyExists
	}
	r.Store[p.PersonID()] = p
	return nil
}

// GetByPersonID returns the row or [preference.ErrNotFound].
func (r *FakeRepository) GetByPersonID(_ context.Context, id preference.PersonID) (*preference.Preferences, error) {
	p, ok := r.Store[id]
	if !ok {
		return nil, preference.ErrNotFound
	}
	return p, nil
}

// UpdateByID runs mutator on the stored row or returns [preference.ErrNotFound].
func (r *FakeRepository) UpdateByID(_ context.Context, id preference.PersonID, mutator func(*preference.Preferences) (bool, error)) error {
	r.UpdateCalls++
	p, ok := r.Store[id]
	if !ok {
		return preference.ErrNotFound
	}
	// mutate a copy: a rolled-back or no-op update must leave the stored row untouched
	cp := *p
	persist, err := mutator(&cp)
	if err != nil {
		return err
	}
	if !persist {
		return nil
	}
	r.Store[id] = &cp
	return nil
}
