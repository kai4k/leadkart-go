// Package employeedocumenttest is the in-memory [employeedocument.Repository].
package employeedocumenttest

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// FakeRepository keeps documents in insertion order. One test owns one instance.
type FakeRepository struct{ documents []employeedocument.State }

var _ employeedocument.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{} }

// Add refuses a file the company already attached, and a member's document past the limit.
func (f *FakeRepository) Add(_ context.Context, d *employeedocument.Document) error {
	s := d.State()
	if slices.ContainsFunc(f.documents, func(o employeedocument.State) bool { return o.TenantID == s.TenantID && o.FileID == s.FileID }) {
		return employeedocument.ErrFileAttached
	}
	held := 0
	for _, o := range f.documents {
		if o.TenantID == s.TenantID && o.Member == s.Member && o.ArchivedAt.IsZero() {
			held++
		}
	}
	if held >= employeedocument.MaxActive {
		return employeedocument.ErrTooMany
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

// ListByMember answers newest first, id breaking ties.
func (f *FakeRepository) ListByMember(_ context.Context, tenantID tenancy.ID, member memberid.ID, archived bool, beforeAt time.Time, afterID employeedocument.ID, limit int) ([]*employeedocument.Document, error) {
	newestFirst := func(a, b employeedocument.State) int {
		return cmp.Or(b.UploadedAt.Compare(a.UploadedAt), cmp.Compare(a.ID, b.ID))
	}
	var out []*employeedocument.Document
	for _, s := range slices.SortedFunc(slices.Values(f.documents), newestFirst) {
		after := beforeAt.IsZero() || newestFirst(employeedocument.State{UploadedAt: beforeAt, ID: afterID}, s) < 0
		if len(out) < limit && after && s.TenantID == tenantID && s.Member == member && s.ArchivedAt.IsZero() != archived {
			out = append(out, employeedocument.UnmarshalFromDB(s))
		}
	}
	return out, nil
}

func (f *FakeRepository) index(tenantID tenancy.ID, id employeedocument.ID) int {
	return slices.IndexFunc(f.documents, func(s employeedocument.State) bool { return s.TenantID == tenantID && s.ID == id })
}
