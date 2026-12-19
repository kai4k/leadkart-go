// Package companylicencetest is the in-memory [companylicence.Repository].
package companylicencetest

import (
	"context"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository keeps licences in insertion order. One test owns one instance.
type FakeRepository struct{ licences []*companylicence.Licence }

var _ companylicence.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{} }

// Add refuses past the limit and a number the company already keeps.
func (f *FakeRepository) Add(_ context.Context, l *companylicence.Licence) error {
	own := f.of(l.TenantID())
	if len(own) >= companylicence.MaxPerCompany {
		return companylicence.ErrLimit
	}
	if numberTaken(own, l) {
		return companylicence.ErrDuplicate
	}
	clone := *l
	f.licences = append(f.licences, &clone)
	return nil
}

// UpdateByID applies updateFn to a copy and keeps it when it reports true.
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, id companylicence.ID, updateFn func(*companylicence.Licence) (bool, error)) error {
	i := f.index(tenantID, id)
	if i < 0 {
		return companylicence.ErrNotFound
	}
	clone := *f.licences[i]
	changed, err := updateFn(&clone)
	if err != nil || !changed {
		return err
	}
	if numberTaken(f.of(tenantID), &clone) {
		return companylicence.ErrDuplicate
	}
	f.licences[i] = &clone
	return nil
}

// GetByID returns a copy.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id companylicence.ID) (*companylicence.Licence, error) {
	i := f.index(tenantID, id)
	if i < 0 {
		return nil, companylicence.ErrNotFound
	}
	clone := *f.licences[i]
	return &clone, nil
}

// ListByTenant returns the company's licences, oldest first.
func (f *FakeRepository) ListByTenant(_ context.Context, tenantID tenant.ID) ([]*companylicence.Licence, error) {
	return f.of(tenantID), nil
}

func (f *FakeRepository) of(tenantID tenant.ID) []*companylicence.Licence {
	var out []*companylicence.Licence
	for _, l := range f.licences {
		if l.TenantID() == tenantID {
			clone := *l
			out = append(out, &clone)
		}
	}
	return out
}

func (f *FakeRepository) index(tenantID tenant.ID, id companylicence.ID) int {
	return slices.IndexFunc(f.licences, func(l *companylicence.Licence) bool { return l.TenantID() == tenantID && l.ID() == id })
}

func numberTaken(own []*companylicence.Licence, l *companylicence.Licence) bool {
	return slices.ContainsFunc(own, func(o *companylicence.Licence) bool { return o.ID() != l.ID() && o.Number().Equal(l.Number()) })
}

// LicensedCompanies answers which of the companies hold an active licence in force on day.
func (f *FakeRepository) LicensedCompanies(_ context.Context, tenantIDs []tenant.ID, day time.Time) (map[tenant.ID]bool, error) {
	out := make(map[tenant.ID]bool, len(tenantIDs))
	for _, l := range f.licences {
		if l.ValidOn(day) && slices.Contains(tenantIDs, l.TenantID()) {
			out[l.TenantID()] = true
		}
	}
	return out, nil
}
