// Package taskseriestest holds the in-memory [taskseries.Repository].
package taskseriestest

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
)

// FakeRepository keeps series in a map; events stay on the aggregate.
type FakeRepository struct {
	ByID map[taskseries.ID]*taskseries.Series
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{ByID: map[taskseries.ID]*taskseries.Series{}}
}

var _ taskseries.Repository = (*FakeRepository)(nil)

// Add persists a new series.
func (r *FakeRepository) Add(_ context.Context, s *taskseries.Series) error {
	if _, ok := r.ByID[s.ID()]; ok {
		return errors.New("fake: series id collision")
	}
	r.ByID[s.ID()] = s
	return nil
}

// GetByID returns the series of the company.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id taskseries.ID) (*taskseries.Series, error) {
	s, ok := r.ByID[id]
	if !ok || s.TenantID() != tenantID {
		return nil, taskseries.ErrNotFound
	}
	return s, nil
}

// UpdateByID applies updateFn to the stored series.
func (r *FakeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id taskseries.ID, updateFn func(*taskseries.Series) (bool, error)) error {
	s, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	next := *s // updateFn works on a copy, so an uncommitted change does not stick
	persist, err := updateFn(&next)
	if err != nil || !persist {
		return err
	}
	r.ByID[id] = &next
	return nil
}
