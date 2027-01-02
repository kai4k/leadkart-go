// Package webenquirytest holds an in-memory webenquiry.Repository for tests.
package webenquirytest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

var _ webenquiry.Repository = (*FakeRepository)(nil)

// FakeRepository keeps web enquiries in memory.
type FakeRepository struct{ Added []*webenquiry.Enquiry }

// Add satisfies the repository.
func (f *FakeRepository) Add(_ context.Context, e *webenquiry.Enquiry) error {
	f.Added = append(f.Added, e)
	return nil
}

// ListPage satisfies the repository.
func (f *FakeRepository) ListPage(context.Context, tenancy.ID, pagination.Cursor, int) (pagination.Page[*webenquiry.Enquiry], error) {
	return pagination.Page[*webenquiry.Enquiry]{Items: f.Added}, nil
}
