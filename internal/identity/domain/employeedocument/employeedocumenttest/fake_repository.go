// Package employeedocumenttest is the in-memory [employeedocument.Repository].
package employeedocumenttest

import (
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// FakeRepository keeps documents in insertion order. One test owns one instance.
type FakeRepository struct{ documents []employeedocument.State }

var _ employeedocument.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{} }

// Add refuses a file the company already attached.
func (f *FakeRepository) Add(_ context.Context, d *employeedocument.Document) error {
	s := d.State()
	if slices.ContainsFunc(f.documents, func(o employeedocument.State) bool { return o.TenantID == s.TenantID && o.FileID == s.FileID }) {
		return employeedocument.ErrFileAttached
	}
	f.documents = append(f.documents, s)
	return nil
}

// GetByID returns a copy.
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id employeedocument.ID) (*employeedocument.Document, error) {
	i := f.index(tenantID, id)
	if i < 0 {
		return nil, employeedocument.ErrNotFound
	}
	return employeedocument.UnmarshalFromDB(f.documents[i]), nil
}

// UpdateByID keeps the change when updateFn reports true.
func (f *FakeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id employeedocument.ID, updateFn func(*employeedocument.Document) (bool, error)) error {
	d, err := f.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	changed, err := updateFn(d)
	if err != nil || !changed {
		return err
	}
	f.documents[f.index(tenantID, id)] = d.State()
	return nil
}

// ListByMember answers newest first.
func (f *FakeRepository) ListByMember(_ context.Context, tenantID tenancy.ID, member memberid.ID, archived bool, limit int) ([]*employeedocument.Document, error) {
	var out []*employeedocument.Document
	for i := len(f.documents) - 1; i >= 0 && len(out) < limit; i-- {
		s := f.documents[i]
		if s.TenantID == tenantID && s.Member == member && s.ArchivedAt.IsZero() != archived {
			out = append(out, employeedocument.UnmarshalFromDB(s))
		}
	}
	return out, nil
}

// CountActive counts the member's active documents.
func (f *FakeRepository) CountActive(_ context.Context, tenantID tenancy.ID, member memberid.ID) (int, error) {
	n := 0
	for _, s := range f.documents {
		if s.TenantID == tenantID && s.Member == member && s.ArchivedAt.IsZero() {
			n++
		}
	}
	return n, nil
}

func (f *FakeRepository) index(tenantID tenancy.ID, id employeedocument.ID) int {
	return slices.IndexFunc(f.documents, func(s employeedocument.State) bool { return s.TenantID == tenantID && s.ID == id })
}
