// Package contactuploadtest is the in-memory [contactupload.Repository] for handler tests. Single-test-owner: no sync.
package contactuploadtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
)

// FakeRepository is the in-memory repository. Construct it with [NewFakeRepository].
type FakeRepository struct {
	// Store holds the uploads by id.
	Store map[contactupload.ID]*contactupload.Upload
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{Store: map[contactupload.ID]*contactupload.Upload{}}
}

var _ contactupload.Repository = (*FakeRepository)(nil)

// Add stores a new upload.
func (r *FakeRepository) Add(_ context.Context, u *contactupload.Upload) error {
	r.Store[u.ID()] = u
	return nil
}

// UpdateByID applies updateFn to the stored upload.
func (r *FakeRepository) UpdateByID(_ context.Context, id contactupload.ID, updateFn func(*contactupload.Upload) (bool, error)) error {
	u, ok := r.Store[id]
	if !ok {
		return contactupload.ErrNotFound
	}
	persist, err := updateFn(u)
	if err != nil || !persist {
		return err
	}
	r.Store[id] = u
	return nil
}

// GetByID returns the stored upload.
func (r *FakeRepository) GetByID(_ context.Context, id contactupload.ID) (*contactupload.Upload, error) {
	u, ok := r.Store[id]
	if !ok {
		return nil, contactupload.ErrNotFound
	}
	return u, nil
}

// Snapshot satisfies the transactional fake contract: the returned closure restores the store on a rollback.
func (r *FakeRepository) Snapshot() func() {
	saved := make(map[contactupload.ID]*contactupload.Upload, len(r.Store))
	for k, u := range r.Store {
		saved[k] = contactupload.UnmarshalFromDB(contactupload.Snapshot{
			ID: u.ID(), FileName: u.FileName(), UploadedBy: u.UploadedBy(), UploadedAt: u.UploadedAt(), Rows: u.Rows(), Created: u.Created(), Approval: u.Approval(),
		})
	}
	return func() { r.Store = saved }
}
