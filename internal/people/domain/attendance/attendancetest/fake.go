// Package attendancetest holds the in-memory attendance repository.
package attendancetest

import (
	"context"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// FakeRepository is an in-memory [attendance.Repository].
type FakeRepository struct {
	mu   sync.Mutex
	days map[attendance.ID]attendance.Snapshot
}

// NewFakeRepository is an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{days: map[attendance.ID]attendance.Snapshot{}}
}

var _ attendance.Repository = (*FakeRepository)(nil)

// Add satisfies [attendance.Repository].
func (f *FakeRepository) Add(_ context.Context, d *attendance.Day) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := d.Snapshot()
	if _, ok := f.find(s.TenantID, s.Member, s.BusinessDate); ok {
		return attendance.ErrAlreadyStarted
	}
	f.days[s.ID] = s
	return nil
}

// GetByID satisfies [attendance.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id attendance.ID) (*attendance.Day, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.days[id]
	if !ok || s.TenantID != tenantID {
		return nil, attendance.ErrNotFound
	}
	return attendance.UnmarshalFromDB(s), nil
}

// GetByMemberDate satisfies [attendance.Repository].
func (f *FakeRepository) GetByMemberDate(_ context.Context, tenantID tenancy.ID, member string, date time.Time) (*attendance.Day, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.find(tenantID, member, date)
	if !ok {
		return nil, attendance.ErrNotFound
	}
	return attendance.UnmarshalFromDB(s), nil
}

// UpdateByID satisfies [attendance.Repository].
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id attendance.ID, fn func(*attendance.Day) (bool, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.days[id]
	if !ok || s.TenantID != tenantID {
		return attendance.ErrNotFound
	}
	d := attendance.UnmarshalFromDB(s)
	persist, err := fn(d)
	if err != nil || !persist {
		return err
	}
	f.days[id] = d.Snapshot()
	return nil
}

func (f *FakeRepository) find(tenantID tenancy.ID, member string, date time.Time) (attendance.Snapshot, bool) {
	for _, s := range f.days {
		if s.TenantID == tenantID && s.Member == member && s.BusinessDate.Equal(date) {
			return s, true
		}
	}
	return attendance.Snapshot{}, false
}
