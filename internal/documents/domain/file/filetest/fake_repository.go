// Package filetest is the in-memory fake of the file repository.
package filetest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// FakeRepository keeps files in memory, per company.
type FakeRepository struct {
	files map[tenancy.ID]map[file.ID]*file.File
	// AddErr, when set, is what Add answers.
	AddErr error
}

var _ file.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{files: map[tenancy.ID]map[file.ID]*file.File{}}
}

// Add implements file.Repository.
func (r *FakeRepository) Add(_ context.Context, f *file.File) error {
	if r.AddErr != nil {
		return r.AddErr
	}
	if r.files[f.TenantID()] == nil {
		r.files[f.TenantID()] = map[file.ID]*file.File{}
	}
	r.files[f.TenantID()][f.ID()] = f
	return nil
}

// GetByID implements file.Repository.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id file.ID) (*file.File, error) {
	f, ok := r.files[tenantID][id]
	if !ok {
		return nil, file.ErrNotFound
	}
	return f, nil
}

// Count is how many files the company holds.
func (r *FakeRepository) Count(tenantID tenancy.ID) int {
	return len(r.files[tenantID])
}
